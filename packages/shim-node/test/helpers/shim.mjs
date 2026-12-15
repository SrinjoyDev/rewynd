// Runs a fixture app with the shim loaded the way `rewynd run` loads it (`node --import`), with
// an environment the developer's own OTel, rewynd and Node settings cannot leak into.

import { spawn } from 'node:child_process';
import { once } from 'node:events';
import http from 'node:http';
import { fileURLToPath } from 'node:url';

const REGISTER = new URL('../../src/register.mjs', import.meta.url).href;
const NOT_INHERITED = /^(OTEL_|REWYND_|NODE_OPTIONS$|NODE_ENV$|NODE_TEST_CONTEXT$)/i;

// This process's environment without the developer's OTel, rewynd and Node settings.
export const inheritedEnv = () =>
  Object.fromEntries(Object.entries(process.env).filter(([k]) => !NOT_INHERITED.test(k)));

export function runWithShim(fixture, { args = [], env = {} } = {}) {
  const script = fileURLToPath(new URL(`../fixtures/${fixture}`, import.meta.url));
  return spawnApp(process.execPath, ['--import', REGISTER, script, ...args], { env: { ...inheritedEnv(), ...env } });
}

// Spawns any command with its output captured; `env` is its whole environment. runWithShim and
// the end-to-end tests' `rewynd run` both start their apps through it.
export function spawnApp(command, args, { cwd, env }) {
  const child = spawn(command, args, { cwd, env, stdio: ['ignore', 'pipe', 'pipe'] });

  let stdout = '';
  let stderr = '';
  const waiters = new Set();
  child.stdout.setEncoding('utf8').on('data', (d) => {
    stdout += d;
    for (const w of waiters) w();
  });
  child.stderr.setEncoding('utf8').on('data', (d) => (stderr += d));
  // 'close' rather than 'exit', so stdout and stderr are complete when it resolves.
  const closed = once(child, 'close').then(([code, signal]) => ({ code, signal }));

  return {
    child,
    get stdout() {
      return stdout;
    },
    get stderr() {
      return stderr;
    },
    closed,
    // Resolves with the match once stdout matches `re`; rejects on timeout or if the app ends first.
    waitForOutput(re, timeoutMs = 15_000) {
      return new Promise((resolve, reject) => {
        const finish = (err, m) => {
          clearTimeout(timer);
          waiters.delete(check);
          err ? reject(err) : resolve(m);
        };
        const check = () => {
          const m = stdout.match(re);
          if (m) finish(null, m);
        };
        const timer = setTimeout(
          () => finish(new Error(`no ${re} on stdout within ${timeoutMs} ms\nstdout: ${stdout}\nstderr: ${stderr}`)),
          timeoutMs,
        );
        waiters.add(check);
        check();
        closed.then(() => {
          if (waiters.has(check)) finish(new Error(`app ended before printing ${re}\nstderr: ${stderr}`));
        });
      });
    },
    // Stops the app if a test failed before it ended.
    stop() {
      if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL');
      return closed;
    },
  };
}

// A request without keep-alive, so no socket outlives the test. Resolves with { status, body }.
export const request = (method, url) =>
  new Promise((resolve, reject) => {
    http
      .request(url, { method, agent: false }, (res) => {
        let body = '';
        res.setEncoding('utf8').on('data', (d) => (body += d));
        res.on('end', () => resolve({ status: res.statusCode, body }));
      })
      .on('error', reject)
      .end();
  });

export const get = (url) => request('GET', url);

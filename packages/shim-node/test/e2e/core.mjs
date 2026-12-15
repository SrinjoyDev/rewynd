// The end-to-end harness: a real rewynd core built from this branch, on free loopback ports, with
// its own temporary REWYND_HOME and REWYND_DB, so a test never touches a developer's recording
// and tests can run in parallel. startCore() returns the core's addresses and database, ls() and
// show(id) read the recording back through the CLI's --json output, run() starts a command under
// `rewynd run`, exporting to this core, and stop() ends them all and deletes the directory.

import { execFile, spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { mkdtemp, rm } from 'node:fs/promises';
import http from 'node:http';
import net from 'node:net';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { inheritedEnv, spawnApp } from '../helpers/shim.mjs';

const CORE_MODULE = fileURLToPath(new URL('../../../../core/', import.meta.url));
const exec = promisify(execFile);

// Go builds the core; without it the tests skip locally, and fail in CI, which must run them.
export const goMissing = () => spawnSync('go', ['version']).error !== undefined;

// Builds the core from this branch once per test process; every core the process starts reuses it.
let built;
export const buildCore = () => (built ??= build());

async function build() {
  const dir = mkdtempSync(path.join(tmpdir(), 'rewynd-e2e-bin-'));
  process.once('exit', () => {
    try {
      rmSync(dir, { recursive: true, force: true, maxRetries: 5 });
    } catch {} // a temporary directory left behind is harmless
  });
  const bin = path.join(dir, process.platform === 'win32' ? 'rewynd.exe' : 'rewynd');
  await exec('go', ['build', '-o', bin, './cmd/rewynd'], { cwd: CORE_MODULE });
  return bin;
}

export async function startCore() {
  const bin = await buildCore();
  const home = await mkdtemp(path.join(tmpdir(), 'rewynd-e2e-'));
  const db = path.join(home, 'rewynd.sqlite');
  const env = { ...inheritedEnv(), REWYND_HOME: home, REWYND_DB: db };

  // A port found free can be taken by another process before the core binds it; the core then
  // exits at once, and a fresh pair is tried.
  for (let attempt = 1; ; attempt++) {
    const [addr, grpcAddr] = await freeAddrs(2);
    const core = spawnApp(bin, ['serve', '--addr', addr, '--grpc-addr', grpcAddr], { env });
    if (await answers(addr, core)) {
      const cli = async (...args) => JSON.parse((await exec(bin, args, { env })).stdout);
      const apps = [];
      return {
        addr,
        grpcAddr,
        db,
        ls: async () => (await cli('ls', '--json')) ?? [],
        show: (id) => cli('show', id, '--json'),
        // Starts `rewynd run -- <args>` in `cwd` and resolves with the app once its output matches
        // `ready`. stop() ends it, before the core, so that what it flushes on exit still lands.
        run: async (args, { cwd, ready }) => {
          const runEnv = { ...env, OTEL_EXPORTER_OTLP_ENDPOINT: `http://${addr}` };
          const app = await rewyndRun(bin, args, { cwd, ready, env: runEnv });
          apps.push(app);
          return app;
        },
        stop: async () => {
          await Promise.all(apps.map((app) => app.stop()));
          await end(core);
          await rm(home, { recursive: true, force: true, maxRetries: 10 });
        },
      };
    }
    await end(core);
    if (attempt === 3) {
      await rm(home, { recursive: true, force: true, maxRetries: 10 });
      throw new Error(`the core did not start on a free port\nstderr: ${core.stderr}`);
    }
  }
}

// `rewynd run` starts a core of its own on 127.0.0.1:4318 unless something answers there:
// ensureDaemon dials that fixed address and does not read OTEL_EXPORTER_OTLP_ENDPOINT. So that it
// starts none, 4318 is kept answering until the app is up, by a developer's own core when one
// runs (it is only probed, never written to), else by a placeholder this process opens.
async function rewyndRun(bin, args, { cwd, ready, env }) {
  const release = await holdDefaultPort();
  const app = spawnApp(bin, ['run', '--', ...args], { cwd, env });
  app.stop = () => end(app, { tree: true });
  try {
    await app.waitForOutput(ready, 30_000);
  } catch (err) {
    await app.stop();
    throw err;
  } finally {
    release();
  }
  return app;
}

// One placeholder serves every test in this process. Another process's placeholder is waited out
// rather than relied on, because it may close before this `rewynd run` dials 4318. It answers 503,
// which OTLP exporters retry, so an app of the developer's that exports meanwhile loses nothing.
const PLACEHOLDER = 'x-rewynd-e2e-placeholder';
let placeholder; // a promise of this process's { server, users }, or of null when 4318 was taken

async function holdDefaultPort() {
  for (const deadline = Date.now() + 60_000; ; await sleep(50)) {
    const opening = (placeholder ??= openPlaceholder());
    const held = await opening;
    if (held && placeholder === opening) {
      held.users++;
      return () => {
        if (--held.users > 0) return;
        held.server.close();
        placeholder = undefined;
      };
    }
    if (placeholder === opening) placeholder = undefined;
    if (held === null && !(await isPlaceholder())) return () => {}; // a core already answers
    if (Date.now() > deadline) throw new Error('another test process held 127.0.0.1:4318 for 60 s');
  }
}

async function openPlaceholder() {
  const server = http.createServer((_req, res) =>
    res.writeHead(503, { [PLACEHOLDER]: '1', connection: 'close' }).end(),
  );
  const err = await new Promise((resolve) => server.once('error', resolve).listen(4318, '127.0.0.1', () => resolve()));
  if (!err) return { server, users: 0 };
  if (err.code === 'EADDRINUSE') return null;
  throw new Error(`cannot keep 127.0.0.1:4318 answering for rewynd run: ${err.message}`);
}

// Whether what answers on 127.0.0.1:4318 is another test process's placeholder. A refused
// connection counts as one, so the caller tries to take the port again; anything else that
// accepts the connection keeps `rewynd run` from starting a core, so it does not.
const isPlaceholder = () =>
  new Promise((resolve) => {
    const req = http.get('http://127.0.0.1:4318/', { agent: false, timeout: 1000 }, (res) => {
      res.resume();
      resolve(res.headers[PLACEHOLDER] === '1');
    });
    req.on('timeout', () => req.destroy()).on('error', (err) => resolve(err.code === 'ECONNREFUSED'));
  });

// Distinct free loopback addresses, held open together so the system cannot hand one out twice.
async function freeAddrs(n) {
  const servers = await Promise.all(
    Array.from({ length: n }, () => new Promise((resolve) => {
      const server = net.createServer().listen(0, '127.0.0.1', () => resolve(server));
    })),
  );
  const addrs = servers.map((s) => `127.0.0.1:${s.address().port}`);
  await Promise.all(servers.map((s) => new Promise((resolve) => s.close(resolve))));
  return addrs;
}

// Resolves true once `addr` accepts connections, false if the core exits or 15 s pass first.
async function answers(addr, core) {
  let exited = false;
  core.closed.then(() => (exited = true));
  const [host, port] = addr.split(':');
  for (const deadline = Date.now() + 15_000; !exited && Date.now() < deadline; await sleep(50)) {
    const ok = await new Promise((resolve) => {
      const socket = net.connect(Number(port), host);
      socket.once('error', () => resolve(false)).once('connect', () => {
        socket.destroy();
        resolve(true);
      });
    });
    if (ok) return true;
  }
  return false;
}

// Ends a process and waits for it to close. On POSIX, SIGTERM: the core shuts down cleanly, and
// `rewynd run` relays it to the app, which flushes and exits. Windows has no signal to relay, and
// ending `rewynd run` alone would leave its app running, so with `tree` the whole tree is ended.
async function end(proc, { tree = false } = {}) {
  const { child, closed } = proc;
  if (child.exitCode !== null || child.signalCode !== null) return closed;
  if (tree && process.platform === 'win32') spawnSync('taskkill', ['/pid', String(child.pid), '/t', '/f']);
  else child.kill('SIGTERM');
  const timer = setTimeout(() => child.kill('SIGKILL'), 10_000);
  try {
    return await closed;
  } finally {
    clearTimeout(timer);
  }
}

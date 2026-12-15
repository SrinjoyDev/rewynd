// REQ-143: an ES-module app and a CommonJS app record end to end under `rewynd run`. Each is an
// Express server that makes one outbound call and writes one pino log line; it runs against a
// real core built from this branch, and the recording is read back through `rewynd ls --json` and
// `rewynd show --json`. Every test has its own core on free ports with a temporary REWYND_DB, and
// the two run at the same time.

import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import http from 'node:http';
import { tmpdir } from 'node:os';
import { before, describe, test } from 'node:test';
import { setTimeout as sleep } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { request } from '../helpers/shim.mjs';
import { buildCore, goMissing, startCore } from './core.mjs';

const skip = goMissing() && !process.env.CI && 'needs Go to build the core from this branch';

// The payments service the apps call out to. It answers POST /charges with 201, anything else 404.
const startPayments = async (t) => {
  const server = http.createServer((req, res) => {
    const charge = req.method === 'POST' && req.url === '/charges';
    res.writeHead(charge ? 201 : 404, { 'content-type': 'application/json' }).end(charge ? '{"id":"ch_1"}' : '{}');
  });
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  t.after(() => new Promise((resolve) => server.close(resolve)));
  return `http://127.0.0.1:${server.address().port}`;
};

// Reads the core until the request to `path` is recorded with its outbound call and its log line.
// Spans and log records reach the core in separate batches, each up to 5 s after the request.
async function recording(core, path, timeoutMs = 30_000) {
  let last;
  for (const deadline = Date.now() + timeoutMs; Date.now() < deadline; await sleep(250)) {
    const match = (await core.ls()).find((r) => r.path === path);
    if (!match) continue;
    last = await core.show(match.id);
    if (last.outbound?.length && last.logs?.length) return last;
  }
  assert.fail(`no complete recording of ${path} within ${timeoutMs} ms; last read: ${JSON.stringify(last)}`);
}

const APPS = [
  { kind: 'ES-module', fixture: 'esm-app' },
  { kind: 'CommonJS', fixture: 'cjs-app' },
];

describe('an app run under rewynd run records end to end', { skip, concurrency: true }, () => {
  before(() => buildCore(), { timeout: 5 * 60_000 }); // a build with a cold Go cache takes minutes

  for (const { kind, fixture } of APPS) {
    const name = `the ${kind} app: method, route, status, outbound call and pino log line under one request id`;
    test(name, { timeout: 60_000 }, async (t) => {
      const core = await startCore();
      t.after(() => core.stop());
      const payments = await startPayments(t);
      const cwd = fileURLToPath(new URL(`../fixtures/${fixture}/`, import.meta.url));
      const app = await core.run(['node', 'server.js', payments], { cwd, ready: /listening (\d+)/ });
      const [, port] = await app.waitForOutput(/listening (\d+)/);

      const orderId = randomUUID();
      const path = `/api/orders/${orderId}/pay`;
      assert.equal((await request('POST', `http://127.0.0.1:${port}${path}`)).status, 202);

      const req = await recording(core, path);
      assert.deepEqual(
        { kind: req.kind, method: req.method, path: req.path, route: req.route, status: req.status_code },
        { kind: 'http', method: 'POST', path, route: '/api/orders/:id/pay', status: 202 },
      );

      assert.equal(req.outbound.length, 1, JSON.stringify(req.outbound));
      const [call] = req.outbound;
      assert.deepEqual(
        { method: call.method, url: call.url, status: call.status_code, request: call.request_id },
        { method: 'POST', url: `${payments}/charges`, status: 201, request: req.id },
      );

      assert.equal(req.logs.length, 1, JSON.stringify(req.logs));
      const [line] = req.logs;
      assert.deepEqual(
        { source: line.source, level: line.level, message: line.message, orderId: line.attributes?.orderId },
        { source: 'pino', level: 'info', message: 'payment submitted', orderId },
      );
      assert.deepEqual({ request: line.request_id, trace: line.trace_id }, { request: req.id, trace: req.trace_id });

      // This test's own core, on free ports and a temporary database, recorded this request and
      // nothing else: not the other app running beside it, and not into a developer's recording.
      assert.notEqual(core.addr, '127.0.0.1:4318');
      assert.notEqual(core.grpcAddr, '127.0.0.1:4317');
      assert.ok(core.db.startsWith(tmpdir()), core.db);
      assert.deepEqual((await core.ls()).map((r) => r.id), [req.id]);
    });
  }
});

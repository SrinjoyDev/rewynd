// The flush on exit in register.mjs: spans and log records reach the core when the event loop
// drains on its own (beforeExit) and when the app is stopped with SIGTERM or SIGINT. Every app
// here runs with 30 s span and log batch delays, so what arrives came from that flush.

import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import http from 'node:http';
import { afterEach, beforeEach, test } from 'node:test';
import { setTimeout as sleep } from 'node:timers/promises';
import { SpanKind, spanPath, spanUrl, startReceiver } from './helpers/receiver.mjs';
import { get, runWithShim } from './helpers/shim.mjs';

let receiver;
beforeEach(async () => (receiver = await startReceiver()));
afterEach(() => receiver.close());

const shimEnv = () => ({
  OTEL_EXPORTER_OTLP_ENDPOINT: receiver.url,
  OTEL_BSP_SCHEDULE_DELAY: '30000',
  OTEL_BLRP_SCHEDULE_DELAY: '30000',
});

// The service the short scripts call out to.
const startTarget = async (t) => {
  const server = http.createServer((req, res) => res.end('ok'));
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  t.after(() => new Promise((resolve) => server.close(resolve)));
  return `http://127.0.0.1:${server.address().port}`;
};

test('a script that makes one outbound call and ends on its own delivers its span before it exits', async (t) => {
  const url = `${await startTarget(t)}/outbound-${randomUUID()}`;
  const app = runWithShim('outbound.mjs', { args: [url], env: shimEnv() });
  t.after(() => app.stop());

  assert.deepEqual(await app.closed, { code: 0, signal: null });
  assert.match(app.stdout, /status 200/);
  // Read the moment the app has exited: the export must already be here.
  assert.equal(receiver.spans.filter((s) => s.kind === SpanKind.CLIENT && spanUrl(s) === url).length, 1);
});

test('a script that logs and ends on its own delivers its log record before it exits', async (t) => {
  const message = `log-${randomUUID()}`;
  const app = runWithShim('log.mjs', { args: [message], env: shimEnv() });
  t.after(() => app.stop());

  assert.deepEqual(await app.closed, { code: 0, signal: null });
  const records = receiver.logs.filter((l) => l.body?.message === message);
  assert.equal(records.length, 1);
  const [record] = records;
  assert.deepEqual(record.body, { message, count: 3, ratio: 0.5, ok: true, tags: ['a', 'b'], nested: { k: 'v' } });
  assert.deepEqual(record.attributes, { 'order.id': 42 });
  assert.equal(record.severityText, 'WARN');
  assert.equal(record.scope, 'rewynd-test');
});

for (const signal of ['SIGTERM', 'SIGINT']) {
  const skip = process.platform === 'win32' && 'no POSIX signals on Windows; Ctrl+C is a manual check in RELEASING.md';

  test(`a server sent ${signal} after one request delivers that request's span and exits 0`, { skip }, async (t) => {
    const app = runWithShim('server.mjs', { env: shimEnv() });
    t.after(() => app.stop());
    const [, port] = await app.waitForOutput(/listening (\d+)/);
    const path = `/${signal.toLowerCase()}-${randomUUID()}`;

    assert.equal((await get(`http://127.0.0.1:${port}${path}`)).status, 200);
    await app.waitForOutput(new RegExp(`served ${path}`)); // the request's span has ended
    app.child.kill(signal);

    assert.deepEqual(await app.closed, { code: 0, signal: null });
    assert.equal(receiver.spans.filter((s) => s.kind === SpanKind.SERVER && spanPath(s) === path).length, 1);
  });
}

// Known limit: process.exit() skips beforeExit and ends the process synchronously, so the
// exporter gets no chance to send. This records today's behaviour so that a change is noticed.
test('known limit: an app that calls process.exit() loses the spans still waiting to be sent', async (t) => {
  const url = `${await startTarget(t)}/exit-${randomUUID()}`;
  const app = runWithShim('outbound.mjs', { args: [url, 'exit'], env: shimEnv() });
  t.after(() => app.stop());

  assert.deepEqual(await app.closed, { code: 0, signal: null });
  assert.match(app.stdout, /status 200/);
  await sleep(500); // room for a late export to land, were one on its way
  assert.deepEqual(receiver.spans, []);
});

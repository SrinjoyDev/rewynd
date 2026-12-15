// The export delays in register.mjs: the shim's span and log batch processors send every 200 ms
// unless the user set OTEL_BSP_SCHEDULE_DELAY or OTEL_BLRP_SCHEDULE_DELAY, so a request reaches the
// core within a second of its response (REQ-106, D-104). Every app here keeps running while the
// test waits, so what arrives was sent by the batch timer, not by the flush on exit.

import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { performance } from 'node:perf_hooks';
import { afterEach, beforeEach, test } from 'node:test';
import { SpanKind, spanPath, startReceiver } from './helpers/receiver.mjs';
import { get, runWithShim } from './helpers/shim.mjs';

let receiver;
beforeEach(async () => (receiver = await startReceiver()));
afterEach(() => receiver.close());

// Milliseconds from a request's response to its server span reaching the receiver.
async function spanDelay(t, env = {}) {
  const app = runWithShim('server.mjs', { env: { OTEL_EXPORTER_OTLP_ENDPOINT: receiver.url, ...env } });
  t.after(() => app.stop());
  const [, port] = await app.waitForOutput(/listening (\d+)/);
  const path = `/delay-${randomUUID()}`;

  assert.equal((await get(`http://127.0.0.1:${port}${path}`)).status, 200);
  const responded = performance.now();
  await receiver.waitForSpan((s) => s.kind === SpanKind.SERVER && spanPath(s) === path, 10_000);
  const elapsed = performance.now() - responded;
  assert.equal(app.child.exitCode, null, 'the app must still be running, so the batch timer sent the span');
  return elapsed;
}

// Milliseconds from a log record being emitted to it reaching the receiver.
async function logDelay(t, env = {}) {
  const message = `log-${randomUUID()}`;
  const app = runWithShim('log.mjs', {
    args: [message, 'wait'],
    env: { OTEL_EXPORTER_OTLP_ENDPOINT: receiver.url, ...env },
  });
  t.after(() => app.stop());

  await app.waitForOutput(/logged/);
  const emitted = performance.now();
  await receiver.waitForLog((l) => l.body?.message === message, 10_000);
  const elapsed = performance.now() - emitted;
  assert.equal(app.child.exitCode, null, 'the app must still be running, so the batch timer sent the log');
  return elapsed;
}

// Within 1 s, and not sooner than a batch delay allows: export still goes through a batch.
const assertSentByA200msBatch = (elapsed, what) => {
  assert.ok(elapsed < 1000, `the ${what} reached the receiver after ${Math.round(elapsed)} ms, want under 1 s`);
  assert.ok(elapsed >= 100, `the ${what} arrived after ${Math.round(elapsed)} ms, too soon for a 200 ms batch`);
};

// Sent by the user's 1 s delay: neither rewynd's 200 ms nor the SDK's 5 s.
const assertSentByA1sBatch = (elapsed, what) => {
  assert.ok(elapsed >= 800, `the ${what} arrived after ${Math.round(elapsed)} ms, before the user's 1 s delay`);
  assert.ok(elapsed < 3000, `the ${what} arrived after ${Math.round(elapsed)} ms, long after the user's 1 s delay`);
};

test("with no delay set, a request's span reaches the receiver within 1 s of its response", async (t) => {
  assertSentByA200msBatch(await spanDelay(t), 'span');
});

test('with no delay set, a log record reaches the receiver within 1 s of being emitted', async (t) => {
  assertSentByA200msBatch(await logDelay(t), 'log record');
});

test("a user's OTEL_BSP_SCHEDULE_DELAY is the span batch delay", async (t) => {
  assertSentByA1sBatch(await spanDelay(t, { OTEL_BSP_SCHEDULE_DELAY: '1000' }), 'span');
});

test("a user's OTEL_BLRP_SCHEDULE_DELAY is the log batch delay", async (t) => {
  assertSentByA1sBatch(await logDelay(t, { OTEL_BLRP_SCHEDULE_DELAY: '1000' }), 'log record');
});

test('a delay that is blank or not a number falls back to 200 ms, as an unset one does', async (t) => {
  assertSentByA200msBatch(await spanDelay(t, { OTEL_BSP_SCHEDULE_DELAY: 'soon' }), 'span');
  assertSentByA200msBatch(await logDelay(t, { OTEL_BLRP_SCHEDULE_DELAY: ' ' }), 'log record');
});

// F-90: a malformed Jaeger trace header must not crash a recorded app. The shim leaves the
// OpenTelemetry propagator to OTEL_PROPAGATORS, and `rewynd run` passes a user-set value through
// unchanged (core/internal/cli/run.go never overrides it), so an app the developer already traces
// with Jaeger runs under the shim with OTEL_PROPAGATORS=jaeger. @opentelemetry/propagator-jaeger
// 2.7.1 decodes the incoming `uber-trace-id` header with decodeURIComponent, which throws an
// uncaught URIError on a malformed value such as "%". The throw happens inside the HTTP
// instrumentation's request handler, before the app's own code runs, and is never caught — so the
// whole process dies. Any client that can send one HTTP request to the recorded app takes it down.
// The safe behaviour: the malformed header is ignored, the request is served, the app keeps running.

import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import http from 'node:http';
import { afterEach, beforeEach, test } from 'node:test';
import { SpanKind, spanPath, startReceiver } from './helpers/receiver.mjs';
import { runWithShim } from './helpers/shim.mjs';

let receiver;
beforeEach(async () => (receiver = await startReceiver()));
afterEach(() => receiver.close());

// A GET carrying one caller-chosen header, without keep-alive, with a short timeout so a server
// that dies mid-request fails the request instead of hanging. Resolves with { status } on a
// response; rejects with the socket error (e.g. ECONNRESET) or a timeout when the server goes away.
const getWithHeaders = (url, headers) =>
  new Promise((resolve, reject) => {
    const req = http.request(url, { method: 'GET', agent: false, headers, timeout: 5000 }, (res) => {
      res.resume();
      res.on('end', () => resolve({ status: res.statusCode }));
    });
    req.on('timeout', () => req.destroy(new Error('request timed out')));
    req.on('error', reject).end();
  });

test('a malformed Jaeger uber-trace-id header does not crash the recorded app', async (t) => {
  // OTEL_PROPAGATORS=jaeger is the developer's own setting; the shim honours it as rewynd run does.
  const app = runWithShim('server.mjs', {
    env: { OTEL_PROPAGATORS: 'jaeger', OTEL_EXPORTER_OTLP_ENDPOINT: receiver.url, OTEL_BSP_SCHEDULE_DELAY: '50' },
  });
  t.after(() => app.stop());
  const [, port] = await app.waitForOutput(/listening (\d+)/);
  const base = `http://127.0.0.1:${port}`;

  // Baseline: with the Jaeger propagator active, the app serves an ordinary request.
  assert.equal((await getWithHeaders(`${base}/before`, {})).status, 200);

  // The attack: one request whose uber-trace-id is a malformed percent-encoding. A safe propagator
  // ignores the bad value and serves the request; the vulnerable one throws an uncaught URIError
  // from inside the HTTP instrumentation, killing the process before any response is sent.
  const attackPath = `/attack-${randomUUID()}`;
  let attack;
  try {
    attack = await getWithHeaders(`${base}${attackPath}`, { 'uber-trace-id': '%' });
  } catch (err) {
    assert.fail(`a malformed uber-trace-id header crashed the recorded app mid-request: ${err.code ?? err.message}`);
  }
  assert.equal(attack.status, 200, 'the request with a malformed uber-trace-id must still be served');

  // No denial of service: the process is still alive and still answers requests.
  assert.equal(app.child.exitCode, null, 'the app process must still be running after the malformed header');
  assert.equal((await getWithHeaders(`${base}/after`, {})).status, 200);

  // And the malformed request was recorded rather than silently dropped: its server span exports.
  await receiver.waitForSpan((s) => s.kind === SpanKind.SERVER && spanPath(s) === attackPath, 5000);
});

test('a malformed Jaeger uberctx-* baggage header does not crash the recorded app', async (t) => {
  // The same propagator decodes every uberctx-<key> header as baggage, through the same unguarded
  // decodeURIComponent in 2.7.1, so a malformed baggage value is a second way to the same crash.
  const app = runWithShim('server.mjs', {
    env: { OTEL_PROPAGATORS: 'jaeger', OTEL_EXPORTER_OTLP_ENDPOINT: receiver.url, OTEL_BSP_SCHEDULE_DELAY: '50' },
  });
  t.after(() => app.stop());
  const [, port] = await app.waitForOutput(/listening (\d+)/);
  const base = `http://127.0.0.1:${port}`;

  const attackPath = `/attack-${randomUUID()}`;
  let attack;
  try {
    attack = await getWithHeaders(`${base}${attackPath}`, { 'uberctx-user': '%' });
  } catch (err) {
    assert.fail(`a malformed uberctx-* header crashed the recorded app mid-request: ${err.code ?? err.message}`);
  }
  assert.equal(attack.status, 200, 'the request with a malformed uberctx-* header must still be served');
  assert.equal(app.child.exitCode, null, 'the app process must still be running after the malformed header');
  assert.equal((await getWithHeaders(`${base}/after`, {})).status, 200);
  await receiver.waitForSpan((s) => s.kind === SpanKind.SERVER && spanPath(s) === attackPath, 5000);
});

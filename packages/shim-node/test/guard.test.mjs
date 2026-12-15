// The production guard in register.mjs: under NODE_ENV=production the shim refuses to record
// unless REWYND_FORCE=1, and the app itself still runs.

import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { afterEach, beforeEach, test } from 'node:test';
import { setTimeout as sleep } from 'node:timers/promises';
import { SpanKind, spanPath, startReceiver } from './helpers/receiver.mjs';
import { get, runWithShim } from './helpers/shim.mjs';

const REFUSAL = '[rewynd] refusing to start under NODE_ENV=production (set REWYND_FORCE=1 to override)\n';

let receiver;
beforeEach(async () => (receiver = await startReceiver()));
afterEach(() => receiver.close());

// A 50 ms batch delay, so a shim that did start would export well inside the 2 s window.
const startApp = (t, env) => {
  const app = runWithShim('server.mjs', {
    env: { NODE_ENV: 'production', OTEL_EXPORTER_OTLP_ENDPOINT: receiver.url, OTEL_BSP_SCHEDULE_DELAY: '50', ...env },
  });
  t.after(() => app.stop());
  return app;
};

test('under NODE_ENV=production the app serves, the refusal prints once and nothing is exported', async (t) => {
  const app = startApp(t);
  const [, port] = await app.waitForOutput(/listening (\d+)/);

  assert.deepEqual(await get(`http://127.0.0.1:${port}/guard-${randomUUID()}`), { status: 200, body: 'ok' });
  await sleep(2000);

  assert.deepEqual(receiver.exports, []);
  assert.equal(app.stderr.split(REFUSAL).length - 1, 1, `stderr: ${app.stderr}`);
});

test('with REWYND_FORCE=1 the request reaches the receiver under NODE_ENV=production', async (t) => {
  const app = startApp(t, { REWYND_FORCE: '1' });
  const [, port] = await app.waitForOutput(/listening (\d+)/);
  const path = `/forced-${randomUUID()}`;

  assert.equal((await get(`http://127.0.0.1:${port}${path}`)).status, 200);

  await receiver.waitForSpan((s) => s.kind === SpanKind.SERVER && spanPath(s) === path);
  assert.doesNotMatch(app.stderr, /refusing/);
});

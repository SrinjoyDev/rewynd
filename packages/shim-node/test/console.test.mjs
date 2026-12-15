// Console capture (REQ-045, TD-11): console.log, info, warn, error, debug, trace and dir also become
// log records of the request they run in. The first tests wrap a private Console with a logger that
// keeps its records, to hold each record against what Node printed. The rest run an Express app
// (fixtures/esm-app/console.js) with the shim against a real core built from this branch, each with
// its own core on free ports, and read the recording back through `rewynd show --json`.

import assert from 'node:assert/strict';
import { Console } from 'node:console';
import { Writable } from 'node:stream';
import { before, describe, test } from 'node:test';
import { setTimeout as sleep } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { format, inspect } from 'node:util';
import { SeverityNumber } from '@opentelemetry/api-logs';
import { captureConsole } from '../src/console.mjs';
import { buildCore, goMissing, startCore } from './e2e/core.mjs';
import { get, runWithShim } from './helpers/shim.mjs';

// A Console that prints into a string, wrapped by captureConsole with a logger that keeps each
// record and what had been printed when it was emitted. `onEmit(console)` runs inside every emit.
function capturedConsole(onEmit = () => {}) {
  let printed = '';
  const stream = new Writable({
    write(chunk, _encoding, done) {
      printed += chunk;
      done();
    },
  });
  const target = new Console({ stdout: stream, stderr: stream });
  const records = [];
  captureConsole(target, {
    emit(record) {
      records.push({ ...record, printedBefore: printed });
      onEmit(target);
    },
  });
  return { target, records, printed: () => printed };
}

const USER = { id: 7, roles: ['admin'], profile: { address: { city: { name: 'Pune' } } } };

test('AC-2: the record body is the line Node prints, for a format string, several arguments and an object', () => {
  const { target, records, printed } = capturedConsole();
  for (const args of [['%s=%d', 'n', 3], ['multiple', 'arguments', 42, true, null], ['user', USER]]) {
    const from = printed().length;
    target.log(...args);
    assert.equal(`${records.at(-1).body}\n`, printed().slice(from));
    assert.equal(records.at(-1).body, format(...args));
  }
  assert.deepEqual(records.map((r) => r.body).slice(0, 2), ['n=3', 'multiple arguments 42 true null']);
});

test('AC-2: console.dir records util.inspect of its object with its options, as Node prints it', () => {
  const { target, records, printed } = capturedConsole();
  const custom = { id: 1, [inspect.custom]: () => 'its own inspect, which console.dir ignores' };
  for (const args of [[USER, { depth: 0 }], [custom]]) {
    const from = printed().length;
    target.dir(...args);
    assert.equal(`${records.at(-1).body}\n`, printed().slice(from));
  }
  assert.equal(records[0].body, inspect(USER, { depth: 0 }));
  assert.doesNotMatch(records[1].body, /its own inspect/);
});

const SEVERITIES = [
  ['trace', SeverityNumber.TRACE, 'trace'],
  ['debug', SeverityNumber.DEBUG, 'debug'],
  ['log', SeverityNumber.INFO, 'info'],
  ['info', SeverityNumber.INFO, 'info'],
  ['dir', SeverityNumber.INFO, 'info'],
  ['warn', SeverityNumber.WARN, 'warn'],
  ['error', SeverityNumber.ERROR, 'error'],
];

for (const [method, number, text] of SEVERITIES) {
  test(`AC-2: console.${method} makes one record with severity ${text} (${number})`, () => {
    const { target, records } = capturedConsole();
    target[method]('a message');
    assert.deepEqual(
      records.map((r) => ({ severityNumber: r.severityNumber, severityText: r.severityText })),
      [{ severityNumber: number, severityText: text }],
    );
  });
}

test('the call prints first, and its record is emitted after', () => {
  const { target, records } = capturedConsole();
  target.warn('printed before the record');
  assert.equal(records[0].printedBefore, 'printed before the record\n');
});

test('AC-4: a console call made while a record is emitted prints but is dropped, so capture never recurses', () => {
  const { target, records, printed } = capturedConsole((c) => c.log('logged while emitting'));
  target.log('first');
  target.error('second');
  assert.deepEqual(records.map((r) => r.body), ['first', 'second']);
  assert.equal(printed(), 'first\nlogged while emitting\nsecond\nlogged while emitting\n');
});

test('AC-4: console.trace makes one trace record, not a second one for the stack it prints through console.error', () => {
  const { target, records, printed } = capturedConsole();
  target.trace('traced');
  assert.match(printed(), /^Trace: traced\n {4}at /);
  assert.deepEqual(records.map((r) => [r.severityText, r.body]), [['trace', 'traced']]);
});

test('a record that cannot be emitted never breaks the console call', () => {
  const { target, printed } = capturedConsole(() => {
    throw new Error('the logs SDK failed');
  });
  assert.equal(target.log('still printed'), undefined);
  assert.equal(printed(), 'still printed\n');
});

// --- end to end: an Express app with the shim, recorded by a real core ---

const skip = goMissing() && !process.env.CI && 'needs Go to build the core from this branch';
const APP = fileURLToPath(new URL('./fixtures/esm-app/', import.meta.url));

// Reads the core until the request to `path` is recorded with the log line `last`: the pino line
// each route of the app writes after its console calls, so every record before it has arrived.
async function recorded(core, path, last, timeoutMs = 30_000) {
  let seen;
  for (const deadline = Date.now() + timeoutMs; Date.now() < deadline; await sleep(250)) {
    const match = (await core.ls()).find((r) => r.path === path);
    if (!match) continue;
    seen = await core.show(match.id);
    if (seen.logs?.some((l) => l.message === last)) return seen;
  }
  assert.fail(`no recording of ${path} with its log line "${last}" within ${timeoutMs} ms; ` +
    `last read: ${JSON.stringify(seen)}`);
}

// No CLI command shows a log that belongs to no request (requirements §2.2), so these read the
// core's own database, read-only.
async function queryLogs(db, sql, ...params) {
  const { DatabaseSync } = await import('node:sqlite');
  const conn = new DatabaseSync(db, { readOnly: true });
  try {
    return conn.prepare(sql).all(...params).map((row) => ({ ...row }));
  } finally {
    conn.close();
  }
}

// node:sqlite is in Node 22.13 and later (22.5 behind a flag), and Node 20 has none. Without it the
// checks that read the core's database are left out, every other check still runs, and only then is
// the test marked skipped with the reason this resolves to: on Node 22 a test that fails after
// t.skip() still passes, so the skip comes last.
const sqliteMissing = () =>
  import('node:sqlite').then(
    () => undefined,
    () => `reads the core's database with node:sqlite, which Node ${process.version} does not have`,
  );

async function storedLog(db, message, timeoutMs = 30_000) {
  for (const deadline = Date.now() + timeoutMs; Date.now() < deadline; await sleep(250)) {
    const sql = 'SELECT request_id, trace_id, span_id, level, source FROM logs WHERE message = ?';
    const [row] = await queryLogs(db, sql, message);
    if (row) return row;
  }
  assert.fail(`the core stored no log "${message}" within ${timeoutMs} ms`);
}

// Level and message of a request's console logs, in a stable order: records made in the same
// millisecond share a timestamp, so the core's time order does not settle theirs.
const consoleLogs = (req) =>
  req.logs
    .filter((l) => l.source === 'console')
    .map((l) => ({ level: l.level, message: l.message }))
    .sort((a, b) => a.message.localeCompare(b.message));
const sorted = (logs) => [...logs].sort((a, b) => a.message.localeCompare(b.message));

describe('console capture recorded by a real core', { skip, concurrency: true }, () => {
  before(() => buildCore(), { timeout: 5 * 60_000 }); // a build with a cold Go cache takes minutes
  const e2e = { timeout: 60_000 };

  // A core of its own, and the app under `rewynd run` exporting to it.
  async function start(t) {
    const core = await startCore();
    t.after(() => core.stop());
    const app = await core.run(['node', 'console.js'], { cwd: APP, ready: /listening (\d+)/ });
    const [, port] = await app.waitForOutput(/listening (\d+)/);
    return { core, app, url: `http://127.0.0.1:${port}` };
  }

  test("AC-1: console.log, warn and error in a handler are that request's logs, at their level, with its trace and span ids", e2e, async (t) => {
    const { core, url } = await start(t);
    assert.equal((await get(`${url}/api/users`)).status, 200);

    const req = await recorded(core, '/api/users', 'users listed');
    assert.deepEqual(consoleLogs(req), sorted([
      { level: 'info', message: 'listing users' },
      { level: 'warn', message: 'users query took 120 ms' },
      { level: 'error', message: 'x' },
    ]));
    const spanIds = req.spans.map((s) => s.span_id);
    for (const log of req.logs.filter((l) => l.source === 'console')) {
      assert.deepEqual({ request: log.request_id, trace: log.trace_id }, { request: req.id, trace: req.trace_id });
      assert.ok(spanIds.includes(log.span_id), `span ${log.span_id} of "${log.message}" is not one of ${spanIds}`);
    }
    assert.deepEqual(
      req.logs.filter((l) => l.source === 'pino').map((l) => l.message),
      ['users listed'],
      'the pino line is still recorded beside the console logs',
    );
  });

  test('AC-2: every captured method reaches the request at its level, its message formatted as Node formats it', e2e, async (t) => {
    const { core, url } = await start(t);
    assert.equal((await get(`${url}/api/formats`)).status, 200);

    const req = await recorded(core, '/api/formats', 'formats done');
    assert.deepEqual(consoleLogs(req), sorted([
      { level: 'trace', message: 'trace here' },
      { level: 'debug', message: 'debug line' },
      { level: 'info', message: 'n=3' },
      { level: 'info', message: 'multiple arguments 42 true null' },
      { level: 'info', message: format('user', USER) },
      { level: 'info', message: inspect(USER, { depth: 0 }) },
      { level: 'warn', message: 'warn line' },
      { level: 'error', message: 'error line' },
    ]));
  });

  test('AC-3: a console.log at startup, outside any request, is recorded with no request id', e2e, async (t) => {
    const { core } = await start(t);

    const noSqlite = await sqliteMissing();
    if (!noSqlite) {
      const row = await storedLog(core.db, 'console app starting');
      assert.deepEqual(row, { request_id: '', trace_id: '', span_id: '', level: 'info', source: 'console' });
    }
    assert.deepEqual(await core.ls(), [], 'the startup line is attributed to no request');
    if (noSqlite) t.skip(noSqlite);
  });

  test('AC-4: process.stderr and process.stdout writes are never captured, and console calls made while emitting are dropped', e2e, async (t) => {
    const { core, app, url } = await start(t);
    assert.equal((await get(`${url}/api/quiet`)).status, 200);

    const req = await recorded(core, '/api/quiet', 'quiet done');
    assert.deepEqual(consoleLogs(req), [
      { level: 'info', message: 'loud' },
      { level: 'trace', message: 'traced' },
    ]);
    assert.match(app.stderr, /\[rewynd\] a message the shim writes to stderr/);
    assert.match(app.stdout, /a line written to stdout/);
    assert.match(app.stdout, /inspecting loud/, 'the console call made while emitting still printed');
  });

  // The harness's run() passes no environment of its own, so this app is started with the shim the
  // way `rewynd run` starts it (node --import), exporting to the same kind of core.
  test('AC-4: with REWYND_CAPTURE_CONSOLE=0 no console log is sent, and pino capture is unaffected', e2e, async (t) => {
    const core = await startCore();
    t.after(() => core.stop());
    const app = runWithShim('esm-app/console.js', {
      env: { OTEL_EXPORTER_OTLP_ENDPOINT: `http://${core.addr}`, REWYND_CAPTURE_CONSOLE: '0' },
    });
    t.after(() => app.stop());
    const [, port] = await app.waitForOutput(/listening (\d+)/);
    assert.equal((await get(`http://127.0.0.1:${port}/api/users`)).status, 200);

    const req = await recorded(core, '/api/users', 'users listed');
    assert.deepEqual(
      req.logs.map((l) => ({ source: l.source, level: l.level, message: l.message })),
      [{ source: 'pino', level: 'info', message: 'users listed' }],
    );
    // Not the startup line either, which would have reached the core long before the request.
    const noSqlite = await sqliteMissing();
    if (!noSqlite) {
      assert.deepEqual(await queryLogs(core.db, "SELECT message FROM logs WHERE source = 'console'"), []);
    }
    assert.match(app.stdout, /console app starting/, 'the console still prints');
    if (noSqlite) t.skip(noSqlite);
  });
});

// Query parameters (REQ-042): the shim turns on instrumentation-pg's enhancedDatabaseReporting, so
// a pg query's bound values reach the core as db.postgresql.values and are recorded as that query's
// params, redacted by the core (REQ-041). REWYND_CAPTURE_PARAMS=0 sends the statement only, and the
// production guard sends nothing at all. The app is fixtures/esm-app/params.js on a real Postgres,
// the example's embedded Postgres, started once for this file. mysql2 is checked through the pinned
// instrumentation with a stand-in driver, because no MySQL server runs here.

import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { existsSync, readFileSync } from 'node:fs';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import http from 'node:http';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { after, before, describe, test } from 'node:test';
import { setTimeout as sleep } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { buildCore, goMissing, startCore } from './e2e/core.mjs';
import { startPostgres } from './fixtures/esm-app/postgres.js';
import { SpanKind, startReceiver } from './helpers/receiver.mjs';
import { get, inheritedEnv, runWithShim, spawnApp } from './helpers/shim.mjs';

const APP = fileURLToPath(new URL('./fixtures/esm-app/', import.meta.url));
const REGISTER = new URL('../src/register.mjs', import.meta.url).href;
const POSTS_SQL = 'SELECT id, title FROM posts WHERE user_id = $1';
const LOGIN_SQL = 'SELECT id FROM users WHERE email = $1 AND password = $2';
const EMAIL = 'ada@example.com';
const REFUSAL = '[rewynd] refusing to start under NODE_ENV=production (set REWYND_FORCE=1 to override)\n';

// A JSON POST without keep-alive, so no socket outlives the test. Resolves with { status, body }.
const postJson = (url, json) =>
  new Promise((resolve, reject) => {
    const data = JSON.stringify(json);
    const headers = { 'content-type': 'application/json', 'content-length': Buffer.byteLength(data) };
    http
      .request(url, { method: 'POST', agent: false, headers }, (res) => {
        let body = '';
        res.setEncoding('utf8').on('data', (d) => (body += d));
        res.on('end', () => resolve({ status: res.statusCode, body }));
      })
      .on('error', reject)
      .end(data);
  });

// The statement of a database span, under the old or the stable semantic conventions.
const statementOf = (span) => span.attributes['db.statement'] ?? span.attributes['db.query.text'];

// Every attribute a driver or the core carries bound values in.
const PARAM_ATTRIBUTE = /^(rewynd\.db\.params|db\.postgresql\.values|db\.statement\.parameters|db\.query\.parameter\.)/;

// Reads the core until the request to `path` is recorded with the query `sql`, and returns both.
async function recordedQuery(core, path, sql, timeoutMs = 30_000) {
  let seen;
  for (const deadline = Date.now() + timeoutMs; Date.now() < deadline; await sleep(250)) {
    const match = (await core.ls()).find((r) => r.path === path);
    if (!match) continue;
    seen = await core.show(match.id);
    const query = seen.queries?.find((q) => q.statement === sql);
    if (query) return { req: seen, query };
  }
  assert.fail(`no recording of ${path} with the query "${sql}" within ${timeoutMs} ms; last read: ${JSON.stringify(seen)}`);
}

// The recording as stored: the core's database file and its write-ahead log, byte for byte.
const storage = (db) =>
  Buffer.concat([db, `${db}-wal`].filter(existsSync).map((file) => readFileSync(file))).toString('latin1');

let postgres;

// Postgres refuses to start under a Windows account with administrative rights ("Execution of
// PostgreSQL by a user with administrative permissions is not permitted"), and GitHub's Windows
// runners run elevated, so there the tests that need it are skipped. `net session` succeeds only
// when elevated.
const elevatedWindows =
  process.platform === 'win32' &&
  spawnSync('net', ['session'], { stdio: 'ignore' }).status === 0 &&
  "Postgres refuses to start under an elevated Windows account, as on GitHub's Windows runners";

describe('pg query parameters', { concurrency: true, skip: elevatedWindows }, () => {
  before(async () => (postgres = await startPostgres()), { timeout: 60_000 });
  after(() => postgres?.stop());

  const skip = goMissing() && !process.env.CI && 'needs Go to build the core from this branch';

  describe('recorded by a real core built from this branch', { skip, concurrency: true }, () => {
    before(() => buildCore(), { timeout: 5 * 60_000 }); // a build with a cold Go cache takes minutes
    const e2e = { timeout: 60_000 };

    test("AC-1: under rewynd run, a request's parameterised pg queries show their values in rewynd show --json, and a password = $2 value is stored only as [redacted]", e2e, async (t) => {
      const core = await startCore();
      t.after(() => core.stop());
      const app = await core.run(['node', 'params.js', postgres.url], { cwd: APP, ready: /listening (\d+)/ });
      const [, port] = await app.waitForOutput(/listening (\d+)/);
      const url = `http://127.0.0.1:${port}`;
      const password = `pw-${randomUUID()}`;

      assert.equal((await get(`${url}/api/users/1/posts`)).status, 200);
      assert.equal((await postJson(`${url}/api/login`, { email: EMAIL, password })).status, 401);

      const posts = await recordedQuery(core, '/api/users/1/posts', POSTS_SQL);
      assert.deepEqual(posts.query.params, [{ key: '0', value: '1' }]);
      const login = await recordedQuery(core, '/api/login', LOGIN_SQL);
      assert.deepEqual(login.query.params, [{ key: '0', value: EMAIL }, { key: '1', value: '[redacted]' }]);

      // The password never reached the database file or its WAL, in the query or anywhere else.
      const stored = storage(core.db);
      assert.ok(stored.includes(LOGIN_SQL), 'the scan reads what the core stored');
      assert.ok(!stored.includes(password), 'the password is stored nowhere');
    });

    // The harness's run() passes no environment of its own, so this app is started with the shim
    // the way `rewynd run` starts it (node --import), exporting to the same kind of core.
    test('AC-2: with REWYND_CAPTURE_PARAMS=0 the statements are recorded and no query has a parameter', e2e, async (t) => {
      const core = await startCore();
      t.after(() => core.stop());
      const app = runWithShim('esm-app/params.js', {
        args: [postgres.url],
        env: { OTEL_EXPORTER_OTLP_ENDPOINT: `http://${core.addr}`, REWYND_CAPTURE_PARAMS: '0' },
      });
      t.after(() => app.stop());
      const [, port] = await app.waitForOutput(/listening (\d+)/);
      const url = `http://127.0.0.1:${port}`;
      const password = `pw-${randomUUID()}`;

      assert.equal((await get(`${url}/api/users/1/posts`)).status, 200);
      assert.equal((await postJson(`${url}/api/login`, { email: EMAIL, password })).status, 401);

      for (const [path, sql] of [['/api/users/1/posts', POSTS_SQL], ['/api/login', LOGIN_SQL]]) {
        const { req, query } = await recordedQuery(core, path, sql);
        assert.equal(query.params, undefined, `${path}: ${JSON.stringify(query)}`);
        for (const span of req.spans.filter((s) => s.type === 'db_query')) {
          const keys = Object.keys(span.attributes ?? {}).filter((k) => PARAM_ATTRIBUTE.test(k));
          assert.deepEqual(keys, [], `${path}: span "${span.name}" carries parameters`);
        }
      }
      assert.ok(!storage(core.db).includes(password), 'the password is stored nowhere');
    });
  });

  // Against an in-process receiver: what the shim sends, before any core sees it. A 50 ms batch
  // delay, so a span the shim records reaches the receiver well inside the waits below.
  async function startApp(t, env) {
    const receiver = await startReceiver();
    t.after(() => receiver.close());
    const app = runWithShim('esm-app/params.js', {
      args: [postgres.url],
      env: { OTEL_EXPORTER_OTLP_ENDPOINT: receiver.url, OTEL_BSP_SCHEDULE_DELAY: '50', ...env },
    });
    t.after(() => app.stop());
    const [, port] = await app.waitForOutput(/listening (\d+)/);
    return { receiver, app, url: `http://127.0.0.1:${port}` };
  }
  const querySpan = (receiver, sql) => receiver.waitForSpan((s) => s.kind === SpanKind.CLIENT && statementOf(s) === sql);

  test('AC-3: under NODE_ENV=production without REWYND_FORCE the app serves its queries and nothing at all is sent', async (t) => {
    const { receiver, app, url } = await startApp(t, { NODE_ENV: 'production' });

    assert.equal((await postJson(`${url}/api/login`, { email: EMAIL, password: 'correct horse' })).status, 200);
    await sleep(2000);

    assert.deepEqual(receiver.exports, []);
    assert.equal(app.stderr.split(REFUSAL).length - 1, 1, `stderr: ${app.stderr}`);
  });

  test('AC-3: with REWYND_FORCE=1 under NODE_ENV=production the query and its values are sent', async (t) => {
    const { receiver, app, url } = await startApp(t, { NODE_ENV: 'production', REWYND_FORCE: '1' });

    assert.equal((await postJson(`${url}/api/login`, { email: EMAIL, password: 'correct horse' })).status, 200);

    const span = await querySpan(receiver, LOGIN_SQL);
    assert.deepEqual(span.attributes['db.postgresql.values'], [EMAIL, 'correct horse']);
    assert.doesNotMatch(app.stderr, /refusing/);
  });

  // The REWYND_CAPTURE_PARAMS contract: '0' turns capture off; unset or any other value leaves it on.
  for (const [value, sent] of [[undefined, true], ['1', true], ['false', true], ['0', false]]) {
    const setting = value === undefined ? 'REWYND_CAPTURE_PARAMS unset' : `REWYND_CAPTURE_PARAMS=${value}`;
    test(`AC-2: with ${setting} the pg span ${sent ? 'carries' : 'does not carry'} the bound values`, async (t) => {
      const { receiver, url } = await startApp(t, value === undefined ? {} : { REWYND_CAPTURE_PARAMS: value });

      assert.equal((await get(`${url}/api/users/1/posts`)).status, 200);

      const span = await querySpan(receiver, POSTS_SQL);
      assert.deepEqual(span.attributes['db.postgresql.values'], sent ? ['1'] : undefined);
      if (!sent) assert.deepEqual(Object.keys(span.attributes).filter((k) => PARAM_ATTRIBUTE.test(k)), []);
    });
  }
});

// mysql2 (decided with Theo on 2026-10-28): instrumentation-mysql2 0.64.0 has no way to send bound
// values apart from the statement, only to inline them into its text, where the core cannot tie them
// to columns to redact them. The shim keeps the statement as the app wrote it.

// A stand-in for mysql2 with only the shape the pinned instrumentation patches. It loads
// lib/connection.js on first use, after the instrumentation has read format() from the main module,
// which is the case in which instrumentation-mysql2 0.64.0 inlines bound values into db.statement.
const MYSQL2 = {
  'node_modules/mysql2/package.json': JSON.stringify({ name: 'mysql2', version: '3.24.6', main: 'index.js' }),
  'node_modules/mysql2/index.js': `'use strict';
exports.format = (sql, values) => {
  let i = 0;
  return sql.replace(/\\?/g, () => {
    const v = values[i++];
    return typeof v === 'number' ? String(v) : "'" + String(v).replace(/'/g, "''") + "'";
  });
};
exports.createConnection = (config) => new (require('./lib/connection.js'))(config);
`,
  'node_modules/mysql2/lib/connection.js': `'use strict';
module.exports = class Connection {
  constructor(config) { this.config = config; }
  query(sql, values, callback) { setImmediate(callback, null, [], []); }
  execute(sql, values, callback) { setImmediate(callback, null, [], []); }
};
`,
  'app.cjs': `'use strict';
const [email, password] = process.argv.slice(2);
const conn = require('mysql2').createConnection({ host: '127.0.0.1', port: 3306, user: 'app', database: 'app' });
conn.query('SELECT id FROM users WHERE email = ? AND password = ?', [email, password], () => {
  conn.execute('UPDATE users SET token = ? WHERE id = ?', [password, 7], () => {});
});
`,
};

test('mysql2: a statement is sent as the SQL the app wrote, with its ? placeholders and no bound value inlined', async (t) => {
  const dir = await mkdtemp(path.join(tmpdir(), 'rewynd-mysql2-'));
  t.after(() => rm(dir, { recursive: true, force: true, maxRetries: 10 }));
  for (const [file, source] of Object.entries(MYSQL2)) {
    await mkdir(path.dirname(path.join(dir, file)), { recursive: true });
    await writeFile(path.join(dir, file), source);
  }
  const receiver = await startReceiver();
  t.after(() => receiver.close());
  const password = `pw-${randomUUID()}`;

  // The app exits once its queries are done; the shim's flush on exit sends their spans.
  const app = spawnApp(process.execPath, ['--import', REGISTER, path.join(dir, 'app.cjs'), EMAIL, password], {
    env: { ...inheritedEnv(), OTEL_EXPORTER_OTLP_ENDPOINT: receiver.url, OTEL_BSP_SCHEDULE_DELAY: '30000' },
  });
  t.after(() => app.stop());
  assert.equal((await app.closed).code, 0, `stderr: ${app.stderr}`);

  const queries = receiver.spans.filter((s) => s.kind === SpanKind.CLIENT);
  assert.deepEqual(queries.map(statementOf).sort(), [
    'SELECT id FROM users WHERE email = ? AND password = ?',
    'UPDATE users SET token = ? WHERE id = ?',
  ]);
  for (const span of queries) {
    const sent = JSON.stringify(span.attributes);
    assert.ok(!sent.includes(password) && !sent.includes(EMAIL), `bound values sent: ${sent}`);
  }
});

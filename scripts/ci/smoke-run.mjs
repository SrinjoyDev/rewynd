#!/usr/bin/env node
// The `rewynd run` smoke test CI runs on Linux, macOS and Windows (REQ-145, REQ-148):
//
//   node scripts/ci/smoke-run.mjs --example express-postgres --requests 20 [--measure-latency]
//
// It builds the core from this branch and starts it on free loopback ports with a REWYND_HOME of
// its own, so it can never touch a developer's recording or another job's. It then runs an app
// under `rewynd run`, sends it requests, and fails unless each request is recorded with its query,
// its outbound call and its log line, all correlated to that request, as `rewynd ls --json` and
// `rewynd show --json` report them. With --measure-latency it also measures how long each request
// takes to appear in `rewynd ls` after its response, and fails if the p95 exceeds 1 s (REQ-106).
//
// The app is examples/express-postgres's own stack: its express, pg and pino, resolved from that
// example and started from its directory, so `rewynd run` finds the shim exactly as it does for the
// example. The example itself makes no outbound call, so the app is this script run with --serve:
// POST /api/checkout/:id runs one query, calls an upstream this script hosts, and writes one pino
// line. Its database is a Postgres responder in this script: the pg driver and its instrumentation
// are the real ones, and a real Postgres refuses to start on Windows runners, which run jobs as an
// administrator. --omit query|outbound|log leaves one signal out, the negative control that shows
// the checks fail without it. Exits 0 when every check passes, 1 when one fails, 2 on bad usage.

import { createRequire } from 'node:module';
import http from 'node:http';
import net from 'node:net';
import path from 'node:path';
import { performance } from 'node:perf_hooks';
import { setTimeout as sleep } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { parseArgs } from 'node:util';

const EXAMPLE = fileURLToPath(new URL('../../examples/express-postgres/', import.meta.url));
const SIGNALS = ['query', 'outbound', 'log'];
const STATEMENT = 'SELECT 1 AS ok';
const LOG_LINE = 'checkout recorded';
const ROUTE = '/api/checkout/:id';
const LATENCY_BUDGET_MS = 1000; // REQ-106 criterion 2: response to `rewynd ls`, p95
const SETTLE_MS = 15_000; // rewynd run exports every 200 ms; a signal not recorded by then is missing
const LISTED_WITHIN_MS = 10_000; // how long a request is timed for; one not listed by then counts as slower
const USAGE =
  'usage: node scripts/ci/smoke-run.mjs --example express-postgres [--requests N] [--measure-latency] ' +
  '[--omit query|outbound|log]';

let args;
try {
  args = parseArgs({
    options: {
      example: { type: 'string', default: 'express-postgres' },
      requests: { type: 'string', default: '20' },
      'measure-latency': { type: 'boolean', default: false },
      omit: { type: 'string' },
      serve: { type: 'boolean', default: false }, // internal: run as the app, under `rewynd run`
    },
    allowPositionals: true,
  });
} catch (err) {
  usage(err.message);
}
const { values: opts, positionals } = args;
const requests = Number(opts.requests);
if (opts.example !== 'express-postgres') usage(`unknown example "${opts.example}": only express-postgres is supported`);
if (!Number.isInteger(requests) || requests < 1 || requests > 1000) usage('--requests must be a whole number from 1 to 1000');
if (opts.omit !== undefined && !SIGNALS.includes(opts.omit)) usage(`--omit must be one of ${SIGNALS.join(', ')}`);
if (positionals.length !== (opts.serve ? 2 : 0)) usage(`unexpected arguments: ${positionals.join(' ')}`);

if (opts.serve) serve(positionals, opts.omit);
else process.exitCode = await smoke({ requests, measureLatency: opts['measure-latency'], omit: opts.omit });

function usage(problem) {
  process.stderr.write(`smoke: ${problem}\n${USAGE}\n`);
  process.exit(2);
}

// --- the app, run under `rewynd run` ---

// `--serve <postgres url> <upstream url>`: prints `listening <port>` once ready on a free port.
function serve([database, upstream], omit) {
  const fromExample = createRequire(path.join(EXAMPLE, 'package.json'));
  const express = fromExample('express');
  const pg = fromExample('pg');
  const pino = fromExample('pino');

  const log = pino();
  const pool = new pg.Pool({ connectionString: database, max: 1 });
  const app = express();
  app.post('/api/checkout/:id', async (req, res, next) => {
    try {
      if (omit !== 'query') await pool.query(STATEMENT);
      if (omit !== 'outbound') {
        const charge = await fetch(`${upstream}/charges`, { method: 'POST' });
        await charge.arrayBuffer(); // the outbound span ends once its body is read
      }
      if (omit !== 'log') log.info({ orderId: req.params.id }, LOG_LINE);
      res.json({ orderId: req.params.id });
    } catch (err) {
      next(err);
    }
  });
  const server = app.listen(0, '127.0.0.1', () => process.stdout.write(`listening ${server.address().port}\n`));
}

// --- the smoke test ---

async function smoke({ requests, measureLatency, omit }) {
  // REWYND-044's end-to-end harness: the core built from this branch, on free loopback ports with
  // a temporary REWYND_HOME and REWYND_DB, and `rewynd run` kept from starting a second core on
  // 127.0.0.1:4318 (its ensureDaemon dials only that address).
  const { startCore } = await import('../../packages/shim-node/test/e2e/core.mjs');
  const { request } = await import('../../packages/shim-node/test/helpers/shim.mjs');

  const servers = [];
  let core;
  try {
    const began = performance.now();
    say('building the core from this branch');
    core = await startCore();
    say(`core on ${core.addr} (gRPC ${core.grpcAddr}), REWYND_HOME ${path.dirname(core.db)}, ` +
      `ready after ${seconds(performance.now() - began)}`);

    const postgres = await listen(postgresResponder(), servers);
    const upstream = await listen(http.createServer((req, res) => {
      const charge = req.method === 'POST' && req.url === '/charges';
      res.writeHead(charge ? 201 : 404, { 'content-type': 'application/json' }).end(charge ? '{"id":"ch_1"}' : '{}');
    }), servers);
    const upstreamUrl = `http://127.0.0.1:${upstream}`;

    const serveArgs = [fileURLToPath(import.meta.url), '--serve', `postgresql://smoke@127.0.0.1:${postgres}/smoke`, upstreamUrl];
    if (omit) serveArgs.push('--omit', omit);
    const app = await core.run([process.execPath, ...serveArgs], { cwd: EXAMPLE, ready: /listening (\d+)/ });
    const [, port] = await app.waitForOutput(/listening (\d+)/);
    say(`app running under rewynd run from ${EXAMPLE}${omit ? `, leaving out its ${omit}` : ''}`);

    const run = `${process.pid.toString(36)}${Date.now().toString(36)}`;
    const sent = [];
    for (let i = 1; i <= requests; i++) {
      const id = `${run}-${i}`;
      const path = `/api/checkout/${id}`;
      const res = await request('POST', `http://127.0.0.1:${port}${path}`);
      const answered = performance.now();
      if (res.status !== 200) throw new Error(`POST ${path} answered ${res.status}: ${res.body}\napp stderr: ${app.stderr}`);
      sent.push({ id, path, latencyMs: measureLatency ? await untilListed(core, path, answered) : undefined });
    }

    const failures = [];
    const deadline = Date.now() + SETTLE_MS;
    for (const [i, s] of sent.entries()) {
      const { req, problems } = await recording(core, s, upstreamUrl, deadline);
      const label = `${i + 1}/${requests} POST ${s.path}`;
      const latency = s.latencyMs === undefined ? ''
        : Number.isFinite(s.latencyMs) ? `; in rewynd ls ${ms(s.latencyMs)} after its response`
        : `; not in rewynd ls within ${LISTED_WITHIN_MS / 1000} s of its response`;
      if (problems.length) failures.push(`${label}: ${problems.join('; ')}`);
      else say(`${label} -> ${req.status_code}: query, outbound call and log line under request ${req.id.slice(0, 8)}${latency}`);
    }

    const listed = await core.ls();
    if (listed.length !== requests) failures.push(`rewynd ls lists ${listed.length} requests, not the ${requests} sent`);

    if (measureLatency) {
      const sorted = sent.map((s) => s.latencyMs).sort((a, b) => a - b);
      const p95 = sorted[Math.ceil(0.95 * sorted.length) - 1]; // nearest rank
      const p50 = sorted[Math.ceil(0.5 * sorted.length) - 1];
      say(`response -> rewynd ls over ${requests} requests: p50 ${ms(p50)}, p95 ${ms(p95)}, max ${ms(sorted.at(-1))} ` +
        `(budget: p95 <= ${LATENCY_BUDGET_MS} ms)`);
      if (p95 > LATENCY_BUDGET_MS) failures.push(`p95 ${ms(p95)} exceeds ${LATENCY_BUDGET_MS} ms`);
    }

    for (const f of failures) process.stderr.write(`smoke: FAIL ${f}\n`);
    say(failures.length ? `failed after ${seconds(performance.now() - began)}` : `passed in ${seconds(performance.now() - began)}`);
    return failures.length ? 1 : 0;
  } catch (err) {
    process.stderr.write(`smoke: FAIL ${err.stack ?? err}\n`);
    return 1;
  } finally {
    await core?.stop();
    await Promise.all(servers.map((s) => new Promise((resolve) => s.close(resolve))));
  }
}

// Milliseconds from `answered` until `rewynd ls --json` lists the request, read back to back, or
// Infinity when it is not listed within LISTED_WITHIN_MS: slower than any timed request in the p95.
async function untilListed(core, path, answered) {
  for (const deadline = Date.now() + LISTED_WITHIN_MS; Date.now() < deadline; ) {
    if ((await core.ls()).some((r) => r.path === path)) return performance.now() - answered;
  }
  return Infinity;
}

// Reads the request back until it is recorded with every signal, or the deadline passes, and says
// what is missing or not correlated to it.
async function recording(core, sent, upstream, deadline) {
  let req;
  let problems;
  do {
    const listed = (await core.ls()).find((r) => r.path === sent.path);
    if (!listed) problems = ['not listed by rewynd ls'];
    else problems = check((req = await core.show(listed.id)), sent, upstream);
    if (!problems.length) break;
    await sleep(200);
  } while (Date.now() < deadline);
  return { req, problems };
}

function check(req, sent, upstream) {
  const problems = [];
  const got = { kind: req.kind, method: req.method, path: req.path, route: req.route, status: req.status_code };
  const want = { kind: 'http', method: 'POST', path: sent.path, route: ROUTE, status: 200 };
  if (JSON.stringify(got) !== JSON.stringify(want)) problems.push(`recorded as ${JSON.stringify(got)}`);

  // Correlated: carried by this request, and on a span of its trace.
  const spans = new Set((req.spans ?? []).map((s) => s.span_id));
  const ours = (item) => item.request_id === req.id && spans.has(item.span_id);
  const one = (signal, items, matches) => {
    if (!items.length) return problems.push(`no ${signal}`);
    if (items.length > 1) return problems.push(`${items.length} ${signal}s, not 1: ${JSON.stringify(items)}`);
    if (!matches(items[0])) return problems.push(`unexpected ${signal}: ${JSON.stringify(items[0])}`);
    if (!ours(items[0])) problems.push(`the ${signal} is not correlated to request ${req.id}: ${JSON.stringify(items[0])}`);
  };
  one('query', req.queries ?? [], (q) => q.statement === STATEMENT && q.db_system === 'postgresql');
  one('outbound call', req.outbound ?? [], (o) => o.method === 'POST' && o.url === `${upstream}/charges` && o.status_code === 201);
  one('log line', (req.logs ?? []).filter((l) => l.source === 'pino'), (l) =>
    l.message === LOG_LINE && l.attributes?.orderId === sent.id && l.trace_id === req.trace_id);
  return problems;
}

// A Postgres server just real enough for the pg driver: it accepts any user without a password,
// answers every simple query with one row, and refuses anything else with an error.
function postgresResponder() {
  const message = (type, ...parts) => {
    const body = Buffer.concat(parts);
    const head = Buffer.alloc(5);
    head.write(type);
    head.writeInt32BE(body.length + 4, 1);
    return Buffer.concat([head, body]);
  };
  const int16 = (n) => Buffer.from([(n >> 8) & 0xff, n & 0xff]);
  const int32 = (n) => {
    const b = Buffer.alloc(4);
    b.writeInt32BE(n);
    return b;
  };
  const text = (s) => Buffer.from(`${s}\0`);
  const ready = message('Z', Buffer.from('I'));
  const started = Buffer.concat([message('R', int32(0)), message('K', int32(1), int32(0)), ready]);
  const row = Buffer.concat([
    // one text column, "ok" (type oid 25), holding "1"
    message('T', int16(1), text('ok'), int32(0), int16(0), int32(25), int16(-1), int32(-1), int16(0)),
    message('D', int16(1), int32(1), Buffer.from('1')),
    message('C', text('SELECT 1')),
    ready,
  ]);
  const refuse = (type) =>
    Buffer.concat([message('E', text('SERROR'), text('C0A000'), text(`Msmoke Postgres answers simple queries only, not '${type}'`), Buffer.from([0])), ready]);

  return net.createServer((socket) => {
    let pending = Buffer.alloc(0);
    let startup = true;
    socket.on('error', () => {});
    socket.on('data', (chunk) => {
      pending = Buffer.concat([pending, chunk]);
      for (;;) {
        if (startup) {
          // An untyped message: its length, then a protocol version or request code.
          if (pending.length < 8 || pending.length < pending.readInt32BE(0)) return;
          const code = pending.readInt32BE(4);
          pending = pending.subarray(pending.readInt32BE(0));
          if (code === 80877103 || code === 80877104) {
            socket.write('N'); // SSL or GSS encryption: not offered
          } else {
            startup = false;
            socket.write(started);
          }
          continue;
        }
        if (pending.length < 5 || pending.length < 1 + pending.readInt32BE(1)) return;
        const type = String.fromCharCode(pending[0]);
        pending = pending.subarray(1 + pending.readInt32BE(1));
        if (type === 'X') return void socket.end();
        socket.write(type === 'Q' ? row : refuse(type));
      }
    });
  });
}

// Starts `server` on a free loopback port, adds it to `servers` to close, and resolves with the port.
function listen(server, servers) {
  servers.push(server);
  return new Promise((resolve, reject) => {
    server.once('error', reject).listen(0, '127.0.0.1', () => resolve(server.address().port));
  });
}

function say(line) {
  process.stdout.write(`smoke: ${line}\n`);
}

function seconds(millis) {
  return `${(millis / 1000).toFixed(1)} s`;
}

function ms(latency) {
  return Number.isFinite(latency) ? `${Math.round(latency)} ms` : `over ${LISTED_WITHIN_MS / 1000} s`;
}

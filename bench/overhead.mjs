// Measure the rewynd shim's added request latency and fail if it exceeds budget (§9A).
// Runs the same trivial server with and without the shim, fires keep-alive requests, and
// compares p50/p99. The shim exports asynchronously, so this captures real hot-path cost.
// Each variant is one route of server.mjs, held to the same budget: a bare endpoint, one that
// writes a console.log per request, which the shim also records as a log (REQ-045), and one that
// runs a parameterised pg query per request with parameter capture on (REQ-042), on an embedded
// Postgres started for the run.
import { spawn } from 'node:child_process';
import { mkdtemp } from 'node:fs/promises';
import http from 'node:http';
import net from 'node:net';
import { tmpdir } from 'node:os';
import path from 'node:path';
import EmbeddedPostgres from 'embedded-postgres';

const ROOT = path.resolve(import.meta.dirname, '..');
const SHIM = `file://${ROOT}/packages/shim-node/src/register.mjs`;
const PORT = Number(process.env.PORT || 4555);
const N = Number(process.env.BENCH_N || 4000);
const WARMUP = 500;

const VARIANTS = [
  { name: 'bare endpoint', path: '/ping' },
  { name: 'one console.log per request', path: '/log' },
  {
    name: 'one parameterised pg query per request, parameter capture on',
    path: '/query',
    env: { REWYND_CAPTURE_PARAMS: '1' },
  },
];

const agent = new http.Agent({ keepAlive: true, maxSockets: 1 });

function startServer(withShim, variantEnv) {
  const env = { ...process.env, ...variantEnv, PORT: String(PORT) };
  if (withShim) env.NODE_OPTIONS = `--import ${SHIM}`;
  const child = spawn(process.execPath, [path.join(ROOT, 'bench', 'server.mjs')], { env });
  return new Promise((resolve, reject) => {
    child.stdout.on('data', (d) => d.toString().includes('READY') && resolve(child));
    child.on('error', reject);
    setTimeout(() => reject(new Error('server did not start')), 15000);
  });
}

function once(path) {
  return new Promise((resolve, reject) => {
    const t = process.hrtime.bigint();
    http
      .get({ host: '127.0.0.1', port: PORT, path, agent }, (res) => {
        res.resume();
        // A failed request (say the query variant losing its database) would time as a fast one.
        if (res.statusCode !== 200) return reject(new Error(`GET ${path} answered ${res.statusCode}`));
        res.on('end', () => resolve(Number(process.hrtime.bigint() - t) / 1e6));
      })
      .on('error', reject);
  });
}

async function measure(withShim, path, env) {
  const child = await startServer(withShim, env);
  try {
    for (let i = 0; i < WARMUP; i++) await once(path);
    const lat = [];
    for (let i = 0; i < N; i++) lat.push(await once(path));
    lat.sort((a, b) => a - b);
    return { p50: lat[Math.floor(N * 0.5)], p99: lat[Math.floor(N * 0.99)] };
  } finally {
    child.kill('SIGKILL');
  }
}

// The query variant's database, on a free loopback port in a temporary directory, over TCP only.
async function startPostgres() {
  const port = await new Promise((resolve) => {
    const server = net.createServer().listen(0, '127.0.0.1', () => {
      const { port } = server.address();
      server.close(() => resolve(port));
    });
  });
  const postgres = new EmbeddedPostgres({
    databaseDir: await mkdtemp(path.join(tmpdir(), 'rewynd-bench-pg-')),
    port,
    user: 'rewynd',
    password: 'rewynd',
    persistent: false,
    postgresFlags: ['-c', 'unix_socket_directories='],
    onLog: () => {},
  });
  await postgres.initialise();
  await postgres.start();
  return { url: `postgresql://rewynd:rewynd@127.0.0.1:${port}/postgres`, stop: () => postgres.stop() };
}

const BUDGET_P50 = Number(process.env.BUDGET_P50 || 3);
const BUDGET_P99 = Number(process.env.BUDGET_P99 || 15);
let overBudget = false;

const postgres = await startPostgres();
try {
  for (const { name, path, env } of VARIANTS) {
    const variantEnv = { ...env, DATABASE_URL: postgres.url };
    const base = await measure(false, path, variantEnv);
    const shim = await measure(true, path, variantEnv);
    const dP50 = shim.p50 - base.p50;
    const dP99 = shim.p99 - base.p99;

    console.log(`${name} (GET ${path})`);
    console.log(`  baseline   p50=${base.p50.toFixed(3)}ms  p99=${base.p99.toFixed(3)}ms`);
    console.log(`  with shim  p50=${shim.p50.toFixed(3)}ms  p99=${shim.p99.toFixed(3)}ms`);
    console.log(`  overhead   p50=+${dP50.toFixed(3)}ms  p99=+${dP99.toFixed(3)}ms`);
    if (dP50 > BUDGET_P50 || dP99 > BUDGET_P99) overBudget = true;
  }
} finally {
  await postgres.stop();
}

if (overBudget) {
  console.error(`FAIL: shim overhead exceeds budget (p50 ≤ ${BUDGET_P50}ms, p99 ≤ ${BUDGET_P99}ms)`);
  process.exit(1);
}
console.log('OK: within budget');

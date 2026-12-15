// NFR-011, the dashboard never slows recording (REWYND-031 AC-4, Technical Design §10.1): the same
// OTLP load runs against a fresh core with no dashboard tab open, and with one tab open on the live
// list, and the run records, for each phase:
//   - ingest throughput: `eval-seed -fixtures perf -requests 50000`, D-14's request over OTLP/gRPC as
//     fast as the core takes it, in requests a second as eval-seed times it, and the core's CPU;
//   - OTLP/HTTP export latency: one request an export (otlp.ts's mixed stories) at 50 a second for
//     60 s, each export timed from its send to the core's 200, and the core's CPU;
//   - idle at the raised buffer: then no traffic for 60 s, the core's CPU averaged over the minute.
// A second set of phases measures idle at the default buffer: a fresh core holding 1,000 of D-14's
// requests (`eval-seed -fixtures perf -requests 1000`), no traffic for 60 s, with and without a tab.
// Phases run in ABBA order over PERF_ROUNDS rounds (2): without then with a tab in even rounds, the
// other way round in odd ones, so drift in the machine's speed falls on both alike (team lesson
// perf-interleave-on-shared-machine). The budgets, each figure the mean of its phases:
//   - with a tab, throughput at most 10 % below the throughput without one, and the export p95 at
//     most 20 ms above it;
//   - an idle tab costs the core at most 1 % of one CPU (idle with the tab minus idle without), at
//     both buffers;
//   - at the default buffer, the idle core with a tab open uses at most 1 % of one CPU in all.
// That absolute 1 % is asserted at the default buffer only (Theo, REWYND-031 call): at about 53,000
// requests the idle core uses about 2.2 % of a CPU with no tab at all on the builder's i7-10610U,
// spent in the prune loop's reads every 15 s, and that is recorded, not asserted. Results go to
// PERF_OUT/ingest-cost.json with the machine and the browser (perfRecord.ts). Linux only: the core's
// CPU time is read from /proc/<pid>/stat.
//
//   PERF=1 [PERF_ROUNDS=2] [PERF_OUT=<dir>] [PERF_MACHINE=<label>] pnpm --filter @rewynd/dashboard e2e ingest-cost

import { expect, test, type Browser, type BrowserContext } from "@playwright/test";
import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { evalSeed, startCore, type Core } from "./core.ts";
import { mixed, ms, seed, send } from "./otlp.ts";
import { recordPerf } from "./perfRecord.ts";

const ROUNDS = Number(process.env.PERF_ROUNDS ?? 2);
const LOAD = 50_000; // requests of the throughput load
const RATE = 50; // exports a second in the latency stream
const STREAM_S = 60;
const IDLE_S = 60;
const TICKS = Number(spawnSync("getconf", ["CLK_TCK"], { encoding: "utf8" }).stdout?.trim() || 100);

test.skip(!process.env.PERF, "PERF=1 runs the ingest-cost measurement");
test.skip(process.platform !== "linux", "the core's CPU time is read from /proc");

/** cpuSeconds is the core's user and system CPU time so far: fields 14 and 15 of /proc/<pid>/stat. */
function cpuSeconds(core: Core): number {
  const stat = readFileSync(`/proc/${core.pid()}/stat`, "utf8");
  const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" "); // from field 3 on, after the command name
  return (Number(fields[11]) + Number(fields[12])) / TICKS;
}

const sleep = (msec: number) => new Promise((r) => setTimeout(r, msec));
const pct = (xs: number[], p: number) => {
  const s = [...xs].sort((a, b) => a - b);
  return s[Math.max(0, Math.ceil((p / 100) * s.length) - 1)]!;
};
const mean = (xs: number[]) => xs.reduce((a, b) => a + b, 0) / xs.length;
const round = (n: number, d = 1) => Math.round(n * 10 ** d) / 10 ** d;

/** stream sends one request an export at RATE a second for STREAM_S seconds and returns each export's latency. */
async function stream(core: Core): Promise<{ latencies: number[]; failed: number }> {
  const latencies: number[] = [];
  let failed = 0;
  const inflight: Promise<void>[] = [];
  const t0 = Date.now();
  for (let i = 0; i < RATE * STREAM_S; i++) {
    const due = t0 + (i * 1000) / RATE;
    if (due > Date.now()) await sleep(due - Date.now());
    const story = mixed(i, BigInt(Date.now()) * 1_000_000n - ms(50));
    const sent = performance.now();
    inflight.push(
      send(core.otlp, [story]).then(
        () => void latencies.push(performance.now() - sent),
        () => void failed++,
      ),
    );
  }
  await Promise.all(inflight);
  return { latencies, failed };
}

type Phase = {
  round: number;
  tab: boolean;
  throughput_rps: number;
  load_s: number;
  load_core_cpu_s: number;
  exports: number;
  failed_exports: number;
  export_p50_ms: number;
  export_p95_ms: number;
  stream_core_cpu_pct: number;
  idle_core_cpu_pct: number;
  eval_seed: string;
};

/** phase runs the load on a fresh core, with a dashboard tab open on the live list when tab is set. */
async function phase(browser: Browser, roundNo: number, tab: boolean): Promise<Phase> {
  // Room for the whole load and the stream, so no prune deletes anything during the phase.
  const core = await startCore({ maxRequests: LOAD + 10_000 });
  let context: BrowserContext | null = null;
  try {
    await seed(core.otlp, 200); // the list has its rows when the tab opens
    if (tab) {
      context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
      const page = await context.newPage();
      await page.goto(core.url);
      await expect(page.getByRole("grid", { name: "Recorded requests, newest first" })).toHaveAttribute("aria-rowcount", "200");
    }
    await sleep(3000);

    const c0 = cpuSeconds(core);
    const out = evalSeed(core, "perf", LOAD);
    const m = /seeded (\d+) perf requests .*? in ([\d.]+) s, (\d+) requests\/s/.exec(out);
    if (!m || Number(m[1]) !== LOAD) throw new Error(`eval-seed printed no rate: ${out}`);
    const c1 = cpuSeconds(core);

    const { latencies, failed } = await stream(core);
    const c2 = cpuSeconds(core);

    await sleep(5000); // the last exports' work is done
    const c3 = cpuSeconds(core);
    await sleep(IDLE_S * 1000);
    const c4 = cpuSeconds(core);

    return {
      round: roundNo,
      tab,
      throughput_rps: Number(m[3]),
      load_s: Number(m[2]),
      load_core_cpu_s: round(c1 - c0, 2),
      exports: latencies.length,
      failed_exports: failed,
      export_p50_ms: round(pct(latencies, 50), 2),
      export_p95_ms: round(pct(latencies, 95), 2),
      stream_core_cpu_pct: round(((c2 - c1) / STREAM_S) * 100, 2),
      idle_core_cpu_pct: round(((c4 - c3) / IDLE_S) * 100, 2),
      eval_seed: out.trim(),
    };
  } finally {
    await context?.close();
    await core.stop();
  }
}

type IdlePhase = { round: number; tab: boolean; idle_core_cpu_pct: number };

/** idlePhase measures a fresh core holding 1,000 of D-14's requests, the default buffer, idle for a minute, with a tab open on the list when tab is set. */
async function idlePhase(browser: Browser, roundNo: number, tab: boolean): Promise<IdlePhase> {
  const core = await startCore();
  let context: BrowserContext | null = null;
  try {
    evalSeed(core, "perf", 1000);
    if (tab) {
      context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
      const page = await context.newPage();
      await page.goto(core.url);
      await expect(page.getByRole("grid", { name: "Recorded requests, newest first" })).toHaveAttribute("aria-rowcount", "200");
    }
    await sleep(5000);
    const c0 = cpuSeconds(core);
    await sleep(IDLE_S * 1000);
    return { round: roundNo, tab, idle_core_cpu_pct: round(((cpuSeconds(core) - c0) / IDLE_S) * 100, 2) };
  } finally {
    await context?.close();
    await core.stop();
  }
}

test(`NFR-011: with a tab open, ingest throughput drops ≤ 10 %, the OTLP/HTTP export p95 rises ≤ 20 ms, an idle tab costs ≤ 1 % of a CPU, and the idle core at the default buffer uses ≤ 1 %`, async ({ browser }) => {
  test.setTimeout((ROUNDS * 2 * 7 + 10) * 60_000);
  const phases: Phase[] = [];
  const idlePhases: IdlePhase[] = [];
  for (let r = 0; r < ROUNDS; r++) {
    for (const tab of r % 2 === 0 ? [false, true] : [true, false]) {
      const p = await phase(browser, r, tab);
      console.log(`round ${r} ${tab ? "tab" : "no tab"}: ${p.throughput_rps} requests/s, export p95 ${p.export_p95_ms} ms, idle core at the raised buffer ${p.idle_core_cpu_pct} % of a CPU`);
      phases.push(p);
    }
    for (const tab of r % 2 === 0 ? [false, true] : [true, false]) {
      const p = await idlePhase(browser, r, tab);
      console.log(`round ${r} ${tab ? "tab" : "no tab"}: idle core at the default buffer ${p.idle_core_cpu_pct} % of a CPU`);
      idlePhases.push(p);
    }
  }
  const of = <T extends { tab: boolean }>(ps: T[], tab: boolean) => ps.filter((p) => p.tab === tab);
  const meanOf = <T extends { tab: boolean }>(ps: T[], tab: boolean, f: (p: T) => number, d = 1) => round(mean(of(ps, tab).map(f)), d);
  const throughput = { no_tab: meanOf(phases, false, (p) => p.throughput_rps), tab: meanOf(phases, true, (p) => p.throughput_rps) };
  const p95 = { no_tab: meanOf(phases, false, (p) => p.export_p95_ms, 2), tab: meanOf(phases, true, (p) => p.export_p95_ms, 2) };
  const idleRaised = { no_tab: meanOf(phases, false, (p) => p.idle_core_cpu_pct, 2), tab: meanOf(phases, true, (p) => p.idle_core_cpu_pct, 2) };
  const idleDefault = { no_tab: meanOf(idlePhases, false, (p) => p.idle_core_cpu_pct, 2), tab: meanOf(idlePhases, true, (p) => p.idle_core_cpu_pct, 2) };
  const result = {
    rounds: ROUNDS,
    load_requests: LOAD,
    stream: { rate_per_s: RATE, seconds: STREAM_S },
    idle_seconds: IDLE_S,
    throughput_rps: { ...throughput, drop_pct: round((1 - throughput.tab / throughput.no_tab) * 100, 2), budget_drop_pct: 10 },
    export_p95_ms: { ...p95, rise_ms: round(p95.tab - p95.no_tab, 2), budget_rise_ms: 20 },
    idle_core_cpu_pct: {
      raised_buffer: { requests: LOAD + 200 + RATE * STREAM_S, ...idleRaised, tab_cost: round(idleRaised.tab - idleRaised.no_tab, 2), budget_tab_cost: 1 },
      default_buffer: { requests: 1000, ...idleDefault, tab_cost: round(idleDefault.tab - idleDefault.no_tab, 2), budget_tab_cost: 1, budget_tab: 1 },
    },
    phases,
    idle_phases: idlePhases,
  };
  recordPerf("ingest-cost", browser, result);
  const idle = result.idle_core_cpu_pct;
  test.info().annotations.push({
    type: "measurement",
    description: `throughput ${throughput.no_tab} → ${throughput.tab} requests/s (${result.throughput_rps.drop_pct} % drop), export p95 ${p95.no_tab} → ${p95.tab} ms, idle tab cost ${idle.raised_buffer.tab_cost} % (raised buffer) and ${idle.default_buffer.tab_cost} % (default), idle core with a tab at the default buffer ${idleDefault.tab} %`,
  });

  expect(phases.reduce((n, p) => n + p.failed_exports, 0), "every export was answered").toBe(0);
  expect(result.throughput_rps.drop_pct, "throughput drop with a tab open, %").toBeLessThanOrEqual(10);
  expect(result.export_p95_ms.rise_ms, "OTLP/HTTP export p95 rise with a tab open, ms").toBeLessThanOrEqual(20);
  expect(idle.raised_buffer.tab_cost, "what an idle tab costs the core at the raised buffer, % of one CPU over 60 s").toBeLessThanOrEqual(1);
  expect(idle.default_buffer.tab_cost, "what an idle tab costs the core at the default buffer, % of one CPU over 60 s").toBeLessThanOrEqual(1);
  expect(idleDefault.tab, "the idle core with a tab open at the default buffer, % of one CPU over 60 s").toBeLessThanOrEqual(1);
});

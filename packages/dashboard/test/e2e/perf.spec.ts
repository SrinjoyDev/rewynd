// The list under a stream (NFR-010, NFR-207, AC-1, AC-8): a core with a full buffer takes 50
// requests a second through OTLP for PERF_MINUTES (10) while the list is open at its top, and the
// run records
//   - commit to visible: from the core's 200 for a request's export to the request being painted
//     at the top of the list (two animation frames after its row, or its tape tick, enters the
//     DOM), p95 within 1 s, and no committed request missing. The grid renders only the rows in
//     view plus its overscan, so when one head tick brings more rows than that, the oldest of the
//     batch go in below the rendered window; the tape draws the newest 220 flows from the same
//     render, so it sees those too. The grid-only figures are reported beside them;
//   - interaction to next paint: the longest event of each interaction (keys g, j, k, ? and Escape,
//     and the theme control) as PerformanceEventTiming reports it, p75 within 200 ms;
//   - keyboard moves while the stream lands (NFR-207): g, j, k and g again, each from its keydown to
//     the row it selected painted in view (perfRecord.ts timeKey), p95 within 100 ms;
//   - the tab's JS heap through the run and at its end, within 150 MB (1,000-request buffer) or
//     400 MB (50,000).
// axe then checks the list as the run left it. Results go to PERF_OUT/live-<buffer>.json, with the
// machine (PERF_MACHINE), the browser and the commit (perfRecord.ts).
//
//   PERF=1 [PERF_BUFFER=50000] [PERF_MINUTES=10] [PERF_OUT=<dir>] [PERF_MACHINE=<label>] pnpm --filter @rewynd/dashboard e2e test/e2e/perf.spec.ts

import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { startCore, type Core } from "./core.ts";
import { http, job, ms, seed, send, type Story } from "./otlp.ts";
import { figure, recordPerf, timeKey } from "./perfRecord.ts";

const MINUTES = Number(process.env.PERF_MINUTES ?? 10);
const BUFFER = Number(process.env.PERF_BUFFER ?? 1000);
const RATE = 50; // requests a second
const HEAP_BUDGET_MB = BUFFER > 1000 ? 400 : 150;
const KEY_BUDGET_MS = 100;

test.skip(!process.env.PERF, "PERF=1 runs the live-ingest measurement");
test.setTimeout((MINUTES * 60 + 600) * 1000);

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

const pct = (xs: number[], p: number) => {
  if (xs.length === 0) return NaN;
  const s = [...xs].sort((a, b) => a - b);
  return s[Math.min(s.length - 1, Math.ceil((p / 100) * s.length) - 1)]!;
};

/** A request like the ones a backend under test sends: mostly fine, some errors, N+1s, slow ones and jobs. */
function live(i: number): Story {
  const start = BigInt(Date.now()) * 1_000_000n - ms(30);
  if (i % 17 === 0) return job({ queue: "email.send", durMs: 25, failed: i % 34 === 0, start });
  if (i % 11 === 0) return http({ method: "GET", path: "/api/users", route: "/api/users", queries: 10, sameQuery: true, durMs: 30, start });
  if (i % 13 === 0) return http({ method: "POST", path: "/api/orders", route: "/api/orders", status: 500, durMs: 30, queries: 2, exception: { type: "TypeError", message: "x" }, start });
  return http({ method: "GET", path: `/api/items/${i % 500}`, route: "/api/items/:id", status: i % 19 === 0 ? 404 : 200, queries: 3, durMs: 30, start });
}

test(`AC-1, AC-8, NFR-207: ${RATE} requests a second for ${MINUTES} min into a ${BUFFER}-request buffer: commit-to-visible p95 ≤ 1 s, INP p75 ≤ 200 ms, keyboard move p95 ≤ ${KEY_BUDGET_MS} ms, heap ≤ ${HEAP_BUDGET_MB} MB`, async ({ page, browser }) => {
  core = await startCore({ maxRequests: BUFFER });
  await seed(core.otlp, BUFFER, 30 * 60_000);

  await page.addInitScript(() => {
    const w = window as unknown as { __seen: [string, number][]; __ticks: [string, number][]; __events: [number, number][] };
    w.__seen = [];
    w.__ticks = [];
    w.__events = [];
    new PerformanceObserver((list) => {
      // interactionId is newer than TypeScript 5.9's DOM types.
      for (const e of list.getEntries() as (PerformanceEventTiming & { interactionId?: number })[]) if (e.interactionId) w.__events.push([e.interactionId, e.duration]);
    }).observe({ type: "event", buffered: true, durationThreshold: 16 } as PerformanceObserverInit);
  });
  await page.goto(core.url);
  const grid = page.getByRole("grid", { name: "Recorded requests, newest first" });
  await expect(grid).toHaveAttribute("aria-rowcount", "200");
  await page.evaluate(() => {
    const w = window as unknown as Record<"__seen" | "__ticks", [string, number][]>;
    // Each id once per element kind, stamped two frames after it enters the DOM (painted).
    const watch = (el: Element, into: "__seen" | "__ticks") => {
      const known = new Set<string>();
      new MutationObserver((muts) => {
        const ids: string[] = [];
        for (const m of muts) for (const n of m.addedNodes) if (n instanceof HTMLElement && n.dataset.id && !known.has(n.dataset.id)) ids.push(n.dataset.id);
        if (ids.length === 0) return;
        for (const id of ids) known.add(id);
        requestAnimationFrame(() => requestAnimationFrame(() => {
          const at = Date.now();
          for (const id of ids) w[into].push([id, at]);
        }));
      }).observe(el, { childList: true });
    };
    watch(document.querySelector('[role="grid"]')!, "__seen");
    watch(document.querySelector('[data-testid="tape"]')!, "__ticks");
  });

  const committed = new Map<string, number>();
  const seen = new Map<string, number>(); // its row painted in the grid
  const ticked = new Map<string, number>(); // its tick painted on the tape
  const interactions = new Map<number, number>();
  const heap: { minute: number; usedMB: number }[] = [];
  const cdp = await page.context().newCDPSession(page);
  const usedMB = async () => ((await cdp.send("Runtime.getHeapUsage")) as { usedSize: number }).usedSize / 1048576;
  const drain = async () => {
    const got = await page.evaluate(() => {
      const w = window as unknown as { __seen: [string, number][]; __ticks: [string, number][]; __events: [number, number][] };
      const out = { seen: w.__seen, ticks: w.__ticks, events: w.__events };
      w.__seen = [];
      w.__ticks = [];
      w.__events = [];
      return out;
    });
    for (const [id, at] of got.seen) if (!seen.has(id)) seen.set(id, at);
    for (const [id, at] of got.ticks) if (!ticked.has(id)) ticked.set(id, at);
    for (const [id, d] of got.events) interactions.set(id, Math.max(interactions.get(id) ?? 0, d));
  };

  // The stream: one export per request, every 20 ms, timed against the clock so it does not drift.
  const t0 = Date.now();
  const end = t0 + MINUTES * 60_000;
  let sent = 0;
  let failed = 0;
  const inflight = new Set<Promise<void>>();
  const stream = (async () => {
    for (let i = 0; Date.now() < end; i++) {
      const due = t0 + (i * 1000) / RATE;
      if (due > Date.now()) await new Promise((r) => setTimeout(r, due - Date.now()));
      const story = live(i);
      const p = send(core.otlp, [story]).then(
        () => void committed.set(story.traceId, Date.now()),
        () => void failed++,
      );
      sent++;
      inflight.add(p);
      void p.finally(() => inflight.delete(p));
    }
    await Promise.all(inflight);
  })();

  // Interactions every 3 s, none of which scrolls the list away from its top.
  const keyboard: number[] = [];
  const moves = async () => {
    for (const key of ["g", "j", "k", "g"]) keyboard.push((await timeKey(page, key)).ms);
  };
  const actions = [
    () => page.keyboard.press("g"),
    moves,
    async () => {
      await page.keyboard.press("?");
      await page.keyboard.press("Escape");
    },
    moves,
    () => page.getByTestId("theme-btn").click(),
    moves,
  ];
  let step = 0;
  let nextHeap = t0;
  while (Date.now() < end) {
    await actions[step++ % actions.length]!();
    if (Date.now() >= nextHeap) {
      heap.push({ minute: Math.round((Date.now() - t0) / 6000) / 10, usedMB: Math.round((await usedMB()) * 10) / 10 });
      nextHeap += 30_000;
    }
    await drain();
    await page.waitForTimeout(Math.max(0, Math.min(3000, end - Date.now())));
  }
  await stream;
  await page.waitForTimeout(2000);
  await drain();

  const endUsedMB = await usedMB();
  await cdp.send("HeapProfiler.collectGarbage");
  const afterGcMB = await usedMB();

  const latencies: number[] = []; // the request painted at the top of the list: row or tick, whichever came first
  const gridLatencies: number[] = []; // its row painted in the grid
  let missing = 0;
  let belowWindow = 0;
  for (const [id, at] of committed) {
    const row = seen.get(id);
    const tick = ticked.get(id);
    if (row !== undefined) gridLatencies.push(Math.max(0, row - at));
    else if (tick !== undefined) belowWindow++;
    const shown = row === undefined ? tick : tick === undefined ? row : Math.min(row, tick);
    if (shown === undefined) missing++;
    else latencies.push(Math.max(0, shown - at));
  }
  const inp = [...interactions.values()];
  const axe = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  const serious = axe.violations.filter((v) => v.impact === "serious" || v.impact === "critical").map((v) => v.id);

  const result = {
    buffer: BUFFER,
    minutes: MINUTES,
    rate_per_s: RATE,
    sent,
    committed: committed.size,
    failed_exports: failed,
    requests_shown: latencies.length,
    requests_missing: missing,
    commit_to_visible_ms: { p50: pct(latencies, 50), p95: pct(latencies, 95), p99: pct(latencies, 99), max: Math.max(...latencies) },
    grid_rows_painted: gridLatencies.length,
    grid_rows_below_rendered_window: belowWindow,
    grid_commit_to_painted_ms: { p50: pct(gridLatencies, 50), p95: pct(gridLatencies, 95), p99: pct(gridLatencies, 99), max: Math.max(...gridLatencies) },
    inp_ms: { interactions: inp.length, p75: pct(inp, 75), p98: pct(inp, 98), max: Math.max(0, ...inp) },
    keyboard_ms: figure(keyboard, KEY_BUDGET_MS),
    heap_mb: { samples: heap, end_used: Math.round(endUsedMB * 10) / 10, end_after_gc: Math.round(afterGcMB * 10) / 10, budget: HEAP_BUDGET_MB },
    rows_held: Number(await grid.getAttribute("aria-rowcount")),
    axe_serious_or_critical: serious,
  };
  recordPerf(`live-${BUFFER}`, browser, result);
  test.info().annotations.push({ type: "perf", description: JSON.stringify(result) });

  expect(failed, "every export was committed").toBe(0);
  expect(missing, "every committed request appeared at the top of the list").toBe(0);
  expect(result.commit_to_visible_ms.p95, "commit to visible, p95").toBeLessThanOrEqual(1000);
  expect(result.grid_commit_to_painted_ms.p95, "commit to the row painted in the grid, p95").toBeLessThanOrEqual(1000);
  expect(result.inp_ms.p75, "interaction to next paint, p75").toBeLessThanOrEqual(200);
  expect(result.keyboard_ms.n, "keyboard moves timed").toBeGreaterThanOrEqual(20);
  expect(result.keyboard_ms.p95, "keyboard move while the stream lands, p95").toBeLessThanOrEqual(KEY_BUDGET_MS);
  expect(endUsedMB, "the tab's JS heap after the run").toBeLessThanOrEqual(HEAP_BUDGET_MB);
  expect(result.rows_held, "the page holds at most 5,000 rows").toBeLessThanOrEqual(5000);
  expect(serious).toEqual([]);
});

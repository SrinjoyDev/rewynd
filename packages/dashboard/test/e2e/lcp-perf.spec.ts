// NFR-010 "Open the dashboard" (REWYND-031 AC-3, Technical Design §10.1): Largest Contentful Paint
// with the list rendered and interactive, p95 of 20 cold loads, within 1.5 s at 1,000 buffered
// requests and 2.5 s at 50,000. The core holds PERF_BUFFER of D-14's requests, recorded by
// `eval-seed -fixtures perf`, the set the server check measures. Each load is cold: a new browser
// context, with nothing cached. A load counts from navigation to the later of the page's last LCP
// entry and the frame that paints the grid's first page of 200 rows: the list is rendered, and with
// it its handlers, which Preact attaches as it renders. Results go to PERF_OUT/lcp-<buffer>.json,
// with the machine and the browser (perfRecord.ts), and eval-seed's database size.
//
//   PERF=1 [PERF_BUFFER=50000] [PERF_OUT=<dir>] [PERF_MACHINE=<label>] pnpm --filter @rewynd/dashboard e2e lcp-perf

import { expect, test } from "@playwright/test";
import { evalSeed, startCore, type Core } from "./core.ts";
import { recordPerf } from "./perfRecord.ts";

const BUFFER = Number(process.env.PERF_BUFFER ?? 1000);
const LOADS = 20;
const BUDGET_MS = BUFFER > 1000 ? 2500 : 1500;

test.skip(!process.env.PERF, "PERF=1 runs the first-load measurement");

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

const pct = (xs: number[], p: number) => {
  const s = [...xs].sort((a, b) => a - b);
  return s[Math.max(0, Math.ceil((p / 100) * s.length) - 1)]!;
};
const round = (n: number) => Math.round(n * 10) / 10;

test(`NFR-010: the dashboard opens on its list within ${BUDGET_MS} ms p95 of ${LOADS} cold loads at ${BUFFER.toLocaleString("en")} requests`, async ({ browser }) => {
  test.setTimeout(30 * 60_000);
  core = await startCore({ maxRequests: BUFFER });
  const seeded = evalSeed(core, "perf", BUFFER).trim();

  const loads: { lcp_ms: number; list_ms: number; load_ms: number }[] = [];
  for (let i = 0; i < LOADS; i++) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
    const page = await context.newPage();
    await page.addInitScript(() => {
      const w = window as unknown as { __lcp: number; __list: number };
      w.__lcp = 0;
      w.__list = 0;
      new PerformanceObserver((list) => {
        for (const e of list.getEntries()) w.__lcp = Math.max(w.__lcp, e.startTime);
      }).observe({ type: "largest-contentful-paint", buffered: true });
      const seen = new MutationObserver(() => {
        const grid = document.querySelector('[role="grid"]');
        if (grid?.getAttribute("aria-rowcount") !== "200" || !grid.querySelector('[aria-rowindex="1"]')) return;
        seen.disconnect();
        requestAnimationFrame(() => (w.__list = performance.now()));
      });
      seen.observe(document, { childList: true, subtree: true, attributes: true, attributeFilter: ["aria-rowcount"] });
    });
    await page.goto(core.url);
    await page.waitForFunction(() => (window as unknown as { __list: number }).__list > 0, undefined, { timeout: 30_000 });
    if (i === 0) await expect(page.getByTestId("list-count")).toHaveText(`${BUFFER} recorded`);
    await page.waitForTimeout(500); // any later, larger paint is reported as a new LCP entry
    const t = await page.evaluate(() => {
      const w = window as unknown as { __lcp: number; __list: number };
      return { lcp: w.__lcp, list: w.__list };
    });
    loads.push({ lcp_ms: round(t.lcp), list_ms: round(t.list), load_ms: round(Math.max(t.lcp, t.list)) });
    await context.close();
  }

  const figures = loads.map((l) => l.load_ms);
  const result = {
    buffer: BUFFER,
    budget_ms: BUDGET_MS,
    cold_loads: LOADS,
    p50_ms: pct(figures, 50),
    p95_ms: pct(figures, 95),
    max_ms: Math.max(...figures),
    lcp_p95_ms: pct(loads.map((l) => l.lcp_ms), 95),
    list_p95_ms: pct(loads.map((l) => l.list_ms), 95),
    loads,
    eval_seed: seeded,
  };
  recordPerf(`lcp-${BUFFER}`, browser, result);
  test.info().annotations.push({ type: "measurement", description: `p50 ${result.p50_ms} ms, p95 ${result.p95_ms} ms over ${LOADS} cold loads` });
  expect(result.p95_ms, `p95 of ${LOADS} cold loads at ${BUFFER} requests`).toBeLessThanOrEqual(BUDGET_MS);
});

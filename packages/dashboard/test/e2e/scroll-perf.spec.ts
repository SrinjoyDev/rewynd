// NFR-203 "Scrolling and loading older rows never show a blank list" (REQ-222; technical design
// §14). Load older: from scrolling the list's foot into view to the first animation frame in which
// the next 200 older rows are in the grid and the first of them is rendered, p95 within 300 ms;
// the list is filled to 5,000 rows (MAX_ROWS) that way, 24 pages at 50,000, and at the default
// buffer the four pages after the first, five times over from a fresh load. Scroll steps: with the
// rows held, a scripted scroll from the first row to the last in steps of one viewport of rows,
// from setting the scroller's position to the first frame in which every row slot in view holds
// its row in place, p95 within 100 ms, and the Long Tasks API reports no task over 50 ms through
// the whole scroll. The core is seeded through OTLP with the prototype's mixed stories. Results go
// to PERF_OUT/scroll-<buffer>.json with the machine, the browser and the commit (perfRecord.ts).
//
//   PERF=1 [PERF_BUFFER=50000] [PERF_OUT=<dir>] [PERF_MACHINE=<label>] pnpm --filter @rewynd/dashboard e2e test/e2e/scroll-perf.spec.ts

import { expect, test } from "@playwright/test";
import { MAX_ROWS, PAGE_ROWS } from "../../src/logic/listMerge.ts";
import { startCore, type Core } from "./core.ts";
import { seed } from "./otlp.ts";
import { figure, recordPerf, timeOlder, timeStep } from "./perfRecord.ts";

const BUFFER = Number(process.env.PERF_BUFFER ?? 1000);
const STEP_BUDGET_MS = 100;
const OLDER_BUDGET_MS = 300;
const LONG_TASK_MS = 50;
const SAMPLES = 20;

test.skip(!process.env.PERF, "PERF=1 runs the scrolling measurement");

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

test(`NFR-203: loading older rows within ${OLDER_BUDGET_MS} ms p95, and scrolling through ${Math.min(BUFFER, MAX_ROWS).toLocaleString("en")} held rows paints every slot within ${STEP_BUDGET_MS} ms p95 with no long task, at ${BUFFER.toLocaleString("en")} requests`, async ({ page, browser }) => {
  test.setTimeout(30 * 60_000);
  core = await startCore({ maxRequests: BUFFER });
  await seed(core.otlp, BUFFER, 30 * 60_000);
  const held = Math.min(BUFFER, MAX_ROWS);
  const grid = page.getByRole("grid");

  const older: number[] = [];
  let passes = 0;
  while (older.length < SAMPLES) {
    passes++;
    await page.goto(core.url);
    await expect(grid).toHaveAttribute("aria-rowcount", String(PAGE_ROWS), { timeout: 30_000 });
    if (passes === 1) await expect(page.getByTestId("list-count")).toHaveText(`${BUFFER} recorded`);
    for (let n = PAGE_ROWS; n < held; n += PAGE_ROWS) older.push((await timeOlder(page, n + PAGE_ROWS)).ms);
  }
  await expect(grid).toHaveAttribute("aria-rowcount", String(held));

  await page.getByTestId("list-main").evaluate((el) => (el.scrollTop = 0));
  await page.evaluate(() => {
    const w = window as unknown as { __longTasks: number[] };
    w.__longTasks = [];
    new PerformanceObserver((list) => {
      for (const e of list.getEntries()) w.__longTasks.push(Math.round(e.duration * 10) / 10);
    }).observe({ type: "longtask" });
  });
  const steps: number[] = [];
  for (let t = await timeStep(page); t !== null; t = await timeStep(page)) steps.push(t.ms);
  await page.waitForTimeout(200);
  const longTasks = await page.evaluate(() => (window as unknown as { __longTasks: number[] }).__longTasks);
  await expect(page.locator(`[role="grid"] [aria-rowindex="${held}"]`)).toBeInViewport();

  const result = {
    buffer: BUFFER,
    rows_held: held,
    steps: figure(steps, STEP_BUDGET_MS),
    long_tasks_ms: longTasks,
    longest_task_ms: Math.max(0, ...longTasks),
    budget_long_task_ms: LONG_TASK_MS,
    load_older: { ...figure(older, OLDER_BUDGET_MS), passes },
  };
  recordPerf(`scroll-${BUFFER}`, browser, result);
  test.info().annotations.push({
    type: "measurement",
    description: `scroll step p95 ${result.steps.p95} ms over ${steps.length} steps, longest task ${result.longest_task_ms} ms; load older p95 ${result.load_older.p95} ms over ${older.length}`,
  });
  expect(steps.length).toBeGreaterThanOrEqual(SAMPLES);
  expect(result.steps.p95, `p95 of ${steps.length} scroll steps through ${held} rows at ${BUFFER} requests`).toBeLessThanOrEqual(STEP_BUDGET_MS);
  expect(longTasks.filter((d) => d > LONG_TASK_MS), `no task over ${LONG_TASK_MS} ms while scrolling`).toEqual([]);
  expect(result.load_older.p95, `p95 of ${older.length} older pages at ${BUFFER} requests`).toBeLessThanOrEqual(OLDER_BUDGET_MS);
});

// NFR-204 "Filters answer within 200 ms" and NFR-205 "Search answers within 350 ms of the last
// keystroke" (REQ-222; technical design §14), at 1,000 and at 50,000 buffered requests. The core is
// seeded through OTLP with the prototype's mixed stories. Each change is made in the page (a radio,
// a checkbox, or the search box's input event, which waits out its 150 ms debounce) and timed from
// that moment to two frames: the first in which the clicked control shows its new state (control
// state, 100 ms p95), and the first in which the grid holds the new first page, its first row and
// its row count read from the API for the same query beforehand, or the empty state when the query
// matches nothing (filter rows, 200 ms p95, one change of each round matching nothing; search,
// 350 ms p95). Consecutive states always differ in the first row or the count, so no change can be
// taken for done before it is. NFR-010's figure over every change, filters and search together,
// keeps its budget (300 ms at 1,000, 1 s at 50,000; NFR-209). The figures are written to
// PERF_OUT/filters-<size>.json (else E2E_OUT, else the temp directory), with the machine, the
// browser and the commit (perfRecord.ts).

import { expect, test } from "@playwright/test";
import { startCore, type Core } from "./core.ts";
import { seed } from "./otlp.ts";
import { figure, firstPage, recordPerf, timeChange, type FilterAct } from "./perfRecord.ts";

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

/** A change: what the page does, and the query of the state it leads to. */
type Step = { label: string; act: FilterAct; query: string };

// Fourteen changes that end where they started, so the cycle repeats; jobs have no 4xx, so that
// one matches nothing.
const steps: Step[] = [
  { label: "status 5xx", act: { click: 'input[name="f-status"][value="5xx"]', checked: true }, query: "status=5xx&" },
  { label: "status 4xx", act: { click: 'input[name="f-status"][value="4xx"]', checked: true }, query: "status=4xx&" },
  { label: "status 2xx", act: { click: 'input[name="f-status"][value="2xx"]', checked: true }, query: "status=2xx&" },
  { label: "status all", act: { click: 'input[name="f-status"][value="all"]', checked: true }, query: "" },
  { label: "kind jobs", act: { click: 'input[name="f-kind"][value="job"]', checked: true }, query: "kind=job&" },
  { label: "jobs, status 4xx (none)", act: { click: 'input[name="f-status"][value="4xx"]', checked: true }, query: "kind=job&status=4xx&" },
  { label: "jobs, status all", act: { click: 'input[name="f-status"][value="all"]', checked: true }, query: "kind=job&" },
  { label: "kind all", act: { click: 'input[name="f-kind"][value="all"]', checked: true }, query: "" },
  { label: "errors on", act: { click: "#f-errors", checked: true }, query: "error=1&" },
  { label: "errors off", act: { click: "#f-errors", checked: false }, query: "" },
  { label: "search users", act: { search: "users" }, query: "q=users&" },
  { label: "search cleared", act: { search: "" }, query: "" },
  { label: "slow ≥ 500 on", act: { click: "#f-slow", checked: true }, query: "slow=500&" },
  { label: "slow off", act: { click: "#f-slow", checked: false }, query: "" },
];
// Enough rounds for 20 searches.
const ROUNDS = 10;
const BUDGET = { control: 100, rows: 200, search: 350 };

for (const [size, budget] of [
  [1000, 300],
  [50000, 1000],
] as const) {
  test(`NFR-204, NFR-205: a filter click paints its control within ${BUDGET.control} ms and its rows within ${BUDGET.rows} ms, a search its rows within ${BUDGET.search} ms, and every change within NFR-010's ${budget} ms, p95 at ${size.toLocaleString("en")} requests`, async ({ page, browser }) => {
    test.setTimeout(15 * 60_000);
    core = await startCore({ maxRequests: size });
    await seed(core.otlp, size, 30 * 60_000);
    await page.goto(core.url);
    await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "200", { timeout: 30_000 });
    await expect(page.getByTestId("list-count")).toHaveText(`${size} recorded`);

    const wants = await Promise.all(steps.map((s) => firstPage(core.url, s.query)));
    const unfiltered = await firstPage(core.url, "");
    for (const [i, w] of wants.entries()) {
      const prev = i === 0 ? unfiltered : wants[i - 1]!;
      expect(w.first !== prev.first || w.count !== prev.count, `${steps[i]!.label} must change the first row or the count`).toBe(true);
    }

    const samples: { step: string; search: boolean; empty: boolean; control: number | null; ms: number }[] = [];
    for (let round = 0; round < ROUNDS; round++) {
      for (const [i, step] of steps.entries()) {
        const t = await timeChange(page, step.act, wants[i]!);
        samples.push({ step: step.label, search: "search" in step.act, empty: wants[i]!.count === 0, control: t.control, ms: t.ms });
      }
    }
    const all = figure(samples.map((s) => s.ms), budget);
    const clicks = samples.filter((s) => !s.search);
    const result = {
      requests: size,
      budget_ms: budget,
      samples: all.n,
      p50_ms: all.p50,
      p95_ms: all.p95,
      max_ms: all.max,
      control_ms: figure(clicks.map((s) => s.control!), BUDGET.control),
      filter_rows_ms: { ...figure(clicks.map((s) => s.ms), BUDGET.rows), empty_result: clicks.filter((s) => s.empty).length },
      search_ms: figure(samples.filter((s) => s.search).map((s) => s.ms), BUDGET.search),
      by_change: Object.fromEntries(steps.map((s) => [s.label, figure(samples.filter((x) => x.step === s.label).map((x) => x.ms), "search" in s.act ? BUDGET.search : BUDGET.rows)])),
    };
    recordPerf(`filters-${size}`, browser, result);
    const line = `control p95 ${result.control_ms.p95} ms, filter rows p95 ${result.filter_rows_ms.p95} ms, search p95 ${result.search_ms.p95} ms, every change p95 ${result.p95_ms} ms over ${all.n} changes`;
    test.info().annotations.push({ type: "measurement", description: line });
    console.log(`filters at ${size}: ${line}`);
    expect(result.search_ms.n).toBeGreaterThanOrEqual(20);
    expect(result.control_ms.p95, `p95 of ${clicks.length} filter clicks to their control painted at ${size} requests`).toBeLessThanOrEqual(BUDGET.control);
    expect(result.filter_rows_ms.p95, `p95 of ${clicks.length} filter clicks to their rows painted at ${size} requests`).toBeLessThanOrEqual(BUDGET.rows);
    expect(result.search_ms.p95, `p95 of ${result.search_ms.n} searches to their rows painted at ${size} requests`).toBeLessThanOrEqual(BUDGET.search);
    expect(result.p95_ms, `p95 of all ${all.n} changes at ${size} requests (NFR-010)`).toBeLessThanOrEqual(budget);
  });
}

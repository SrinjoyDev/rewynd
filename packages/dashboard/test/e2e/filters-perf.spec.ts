// REWYND-019 AC-8 (NFR-010 "Change a filter or search", Technical Design §10.1): input to updated
// list, p95, within 300 ms at 1,000 buffered requests and 1 s at 50,000. The core is seeded through
// OTLP with the prototype's mixed stories. Each change is made in the page (a radio, a checkbox, or
// the search box's input event, which waits out its 150 ms debounce) and timed from that moment to
// the frame whose grid holds the new first page: its first row and its row count, read from the API
// for the same query beforehand. Consecutive states always differ in one or the other, so no change
// can be taken for done before it is. The figures are written to PERF_OUT/filters-<size>.json (else
// E2E_OUT, else the temp directory), with the machine and the browser (perfRecord.ts).

import { expect, test, type Page } from "@playwright/test";
import { startCore, type Core } from "./core.ts";
import { seed } from "./otlp.ts";
import { recordPerf } from "./perfRecord.ts";

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

/** A change: what the page does, and the query of the state it leads to. */
type Step = { label: string; act: { click: string } | { search: string }; query: string };

// Twelve changes that end where they started, so the cycle repeats.
const steps: Step[] = [
  { label: "status 5xx", act: { click: 'input[name="f-status"][value="5xx"]' }, query: "status=5xx&" },
  { label: "status 4xx", act: { click: 'input[name="f-status"][value="4xx"]' }, query: "status=4xx&" },
  { label: "status 2xx", act: { click: 'input[name="f-status"][value="2xx"]' }, query: "status=2xx&" },
  { label: "status all", act: { click: 'input[name="f-status"][value="all"]' }, query: "" },
  { label: "kind jobs", act: { click: 'input[name="f-kind"][value="job"]' }, query: "kind=job&" },
  { label: "kind all", act: { click: 'input[name="f-kind"][value="all"]' }, query: "" },
  { label: "errors on", act: { click: "#f-errors" }, query: "error=1&" },
  { label: "errors off", act: { click: "#f-errors" }, query: "" },
  { label: "search users", act: { search: "users" }, query: "q=users&" },
  { label: "search cleared", act: { search: "" }, query: "" },
  { label: "slow ≥ 500 on", act: { click: "#f-slow" }, query: "slow=500&" },
  { label: "slow off", act: { click: "#f-slow" }, query: "" },
];
const ROUNDS = 3;

type Expected = { first: string | null; count: number };

async function expected(query: string): Promise<Expected> {
  const res = await fetch(new URL(`api/v1/requests?${query}limit=200`, core.url));
  expect(res.status, query).toBe(200);
  const page = (await res.json()) as { items: { request: { id: string } }[] };
  return { first: page.items[0]?.request.id ?? null, count: page.items.length };
}

/** timeChange makes one change in the page and resolves with the milliseconds until the grid shows its result. */
function timeChange(page: Page, step: Step, want: Expected): Promise<number> {
  return page.evaluate(
    ({ act, want }) =>
      new Promise<number>((resolve, reject) => {
        const shown = () => {
          if (want.count === 0) return document.querySelector('[data-testid="filtered-empty"]') !== null;
          const grid = document.querySelector('[role="grid"]');
          const first = grid?.querySelector<HTMLElement>('[aria-rowindex="1"]');
          return grid?.getAttribute("aria-rowcount") === String(want.count) && first?.dataset.id === want.first;
        };
        const start = performance.now();
        if ("click" in act) {
          document.querySelector<HTMLInputElement>(act.click)!.click();
        } else {
          const box = document.querySelector<HTMLInputElement>("#f-search")!;
          box.value = act.search;
          box.dispatchEvent(new Event("input", { bubbles: true }));
        }
        const deadline = start + 10_000;
        const check = () => {
          if (shown()) resolve(performance.now() - start);
          else if (performance.now() > deadline) reject(new Error("the list did not update within 10 s"));
          else requestAnimationFrame(check);
        };
        requestAnimationFrame(check);
      }),
    { act: step.act, want },
  );
}

const percentile = (sorted: number[], p: number) => sorted[Math.max(0, Math.ceil((p / 100) * sorted.length) - 1)]!;

for (const [size, budget] of [
  [1000, 300],
  [50000, 1000],
] as const) {
  test(`AC-8: changing a filter or the search updates the list within ${budget} ms p95 at ${size.toLocaleString("en")} requests`, async ({ page, browser }) => {
    test.setTimeout(15 * 60_000);
    core = await startCore({ maxRequests: size });
    await seed(core.otlp, size, 30 * 60_000);
    await page.goto(core.url);
    await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "200", { timeout: 30_000 });
    await expect(page.getByTestId("list-count")).toHaveText(`${size} recorded`);

    const wants = await Promise.all(steps.map((s) => expected(s.query)));
    const unfiltered = await expected("");
    for (const [i, w] of wants.entries()) {
      const prev = i === 0 ? unfiltered : wants[i - 1]!;
      expect(w.first !== prev.first || w.count !== prev.count, `${steps[i]!.label} must change the first row or the count`).toBe(true);
    }

    const samples: { step: string; ms: number }[] = [];
    for (let round = 0; round < ROUNDS; round++) {
      for (const [i, step] of steps.entries()) {
        samples.push({ step: step.label, ms: Math.round((await timeChange(page, step, wants[i]!)) * 10) / 10 });
      }
    }
    const sorted = samples.map((s) => s.ms).sort((a, b) => a - b);
    const result = {
      requests: size,
      budget_ms: budget,
      samples: samples.length,
      p50_ms: percentile(sorted, 50),
      p95_ms: percentile(sorted, 95),
      max_ms: sorted.at(-1),
      by_change: Object.fromEntries(steps.map((s) => [s.label, samples.filter((x) => x.step === s.label).map((x) => x.ms)])),
    };
    recordPerf(`filters-${size}`, browser, result);
    test.info().annotations.push({ type: "measurement", description: `p50 ${result.p50_ms} ms, p95 ${result.p95_ms} ms, max ${result.max_ms} ms over ${samples.length} changes` });
    console.log(`filters at ${size}: ${JSON.stringify({ p50: result.p50_ms, p95: result.p95_ms, max: result.max_ms })}`);
    expect(result.p95_ms, `p95 of ${samples.length} filter changes at ${size} requests`).toBeLessThanOrEqual(budget);
  });
}

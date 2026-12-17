// NFR-206 "Opening a request is instant for a typical request" (REQ-222; technical design §14;
// REWYND-021 AC-8 and AC-10 before it): how long a detail takes, measured in the page against a
// real core. A request of 20 spans (D-14's, the harness's typical request), one of 500 and one of
// 5,000 are each opened three ways: by a click on the list row, by Enter on the selected row, and
// by j or k in the detail of its neighbour in the list. Each open is timed from the input event's
// timeStamp to the first animation frame showing that request's first waterfall row (fetched,
// decoded, laid out and rendered), p95 of at least 20 opens each, budgets 100 ms, 200 ms and
// 1.0 s. Find in the 5,000-span trace: from the keystroke to the filtered rows painted, the 120 ms
// debounce included, p95 of 20 finds (budget 300 ms). The buffer holds PERF_BUFFER (1,000, or
// 50,000; the budgets are the same at both) of D-14's requests, recorded by `eval-seed -fixtures
// perf`, then the 500- and the 5,000-span requests, so the list starts 5,000, 500, then D-14's
// newest. Results go to PERF_OUT/detail-<buffer>.json, with the machine, the browser and the commit
// (perfRecord.ts); without PERF_OUT the spec is skipped. Run it alone on a quiet machine.
//
//   PERF_OUT=<dir> [PERF_BUFFER=50000] [PERF_MACHINE=<label>] pnpm --filter @rewynd/dashboard e2e test/e2e/detail-perf.spec.ts

import { expect, test, type Page } from "@playwright/test";
import { evalSeed, startCore, type Core } from "./core.ts";
import { bigTrace, ms, send } from "./otlp.ts";
import { backToList, figure, recordPerf, timeOpen } from "./perfRecord.ts";

test.skip(!process.env.PERF_OUT, "set PERF_OUT to measure");
const BUFFER = Number(process.env.PERF_BUFFER ?? 1000);

const SAMPLES = 20;
const BUDGET = { 20: 100, 500: 200, 5000: 1000, find: 300 } as const;
let core: Core;
test.afterAll(async () => {
  await core?.stop();
});

type Spans = 20 | 500 | 5000;

/** timeFind types a term into Find in trace and measures, in the page, until the rows it leaves are painted. */
async function timeFind(page: Page, term: string): Promise<number> {
  await page.evaluate(() => {
    const w = window as unknown as { __find?: Promise<number> };
    const input = document.querySelector<HTMLInputElement>('[data-testid="det-find"]')!;
    const box = document.querySelector<HTMLElement>(".wf-rows")!;
    w.__find = new Promise((resolve) => {
      input.addEventListener(
        "input",
        () => {
          const t0 = performance.now();
          const before = box.style.height;
          const mo = new MutationObserver(() => {
            if (box.style.height === before) return;
            mo.disconnect();
            requestAnimationFrame(() => resolve(performance.now() - t0));
          });
          mo.observe(box, { attributes: true, attributeFilter: ["style"] });
        },
        { capture: true, once: true },
      );
    });
  });
  await page.getByTestId("det-find").fill(term);
  return page.evaluate(() => (window as unknown as { __find: Promise<number> }).__find);
}

test(`NFR-206: open a 20-, a 500- and a 5,000-span request by click, Enter and j/k in a detail within ${BUDGET[20]}, ${BUDGET[500]} and ${BUDGET[5000]} ms p95, and find in the 5,000-span one within ${BUDGET.find} ms, in a ${BUFFER.toLocaleString("en")}-request buffer`, async ({ page, browser }) => {
  test.setTimeout(1_800_000);
  core = await startCore({ maxRequests: BUFFER });
  evalSeed(core, "perf", BUFFER);
  const start = BigInt(Date.now()) * 1_000_000n;
  await send(core.otlp, [bigTrace(500, start - ms(2000))]);
  await send(core.otlp, [bigTrace(5000, start - ms(1000))]);
  const res = await fetch(new URL("api/v1/requests?limit=3", core.url));
  const items = ((await res.json()) as { items: { request: { id: string; trace_id: string; path: string } }[] }).items.map((i) => i.request);
  expect(items.map((r) => r.path).slice(0, 2)).toEqual(["/api/big/5000", "/api/big/500"]);
  const d14 = (await (await fetch(new URL(`api/v1/requests/${items[2]!.id}`, core.url))).json()) as { request: { spans: unknown[] } };
  expect(d14.request.spans, "the newest of D-14's requests").toHaveLength(20);
  const req: Record<Spans, { id: string; trace: string; row: number }> = {
    5000: { id: items[0]!.id, trace: items[0]!.trace_id, row: 1 },
    500: { id: items[1]!.id, trace: items[1]!.trace_id, row: 2 },
    20: { id: items[2]!.id, trace: items[2]!.trace_id, row: 3 },
  };
  const sizes = [20, 500, 5000] as const;

  await page.setViewportSize({ width: 1600, height: 1000 });
  await page.goto(core.url);
  await expect(page.locator(`[role="grid"] [data-id="${req[20].id}"]`)).toBeVisible();

  const click: Record<Spans, number[]> = { 20: [], 500: [], 5000: [] };
  const enter: Record<Spans, number[]> = { 20: [], 500: [], 5000: [] };
  const step: Record<Spans, number[]> = { 20: [], 500: [], 5000: [] };
  for (let i = 0; i < SAMPLES; i++) {
    for (const n of sizes) {
      click[n].push((await timeOpen(page, req[n].trace, "click", () => page.locator(`[role="grid"] [data-id="${req[n].id}"] .req`).click())).ms);
      await backToList(page, req[n].id);
    }
  }
  for (const n of sizes) {
    await page.keyboard.press("g");
    for (let r = 1; r < req[n].row; r++) await page.keyboard.press("j");
    await expect(page.locator(`[role="grid"] [data-id="${req[n].id}"]`)).toHaveAttribute("aria-selected", "true");
    for (let i = 0; i < SAMPLES; i++) {
      enter[n].push((await timeOpen(page, req[n].trace, "keydown", () => page.keyboard.press("Enter"))).ms);
      await backToList(page, req[n].id);
    }
  }
  // In the 500-span detail, k to 5,000, j back to 500, j on to D-14's, k back to 500.
  await page.locator(`[role="grid"] [data-id="${req[500].id}"] .req`).click();
  await expect(page.getByTestId("wf-row").first()).toBeVisible();
  for (let i = 0; i < SAMPLES; i++) {
    for (const [key, n] of [["k", 5000], ["j", 500], ["j", 20], ["k", 500]] as const) {
      step[n].push((await timeOpen(page, req[n].trace, "keydown", () => page.keyboard.press(key))).ms);
    }
  }
  await backToList(page, req[500].id);

  await page.locator(`[role="grid"] [data-id="${req[5000].id}"] .req`).click();
  await expect(page.getByTestId("wf-row").first()).toBeVisible();
  await expect(page.getByTestId("det-waterfall").getByRole("heading")).toHaveText("Spans 5000");
  const find5000: number[] = [];
  const terms = ["orders_3", "step 77", "orders_1", "id = $1", "orders_7", "step 9"];
  for (let i = 0; i < SAMPLES; i++) {
    find5000.push(await timeFind(page, terms[i % terms.length]!));
    await page.getByTestId("det-find").fill("");
    await page.waitForTimeout(200);
  }

  const result = {
    buffer: BUFFER,
    requests: Object.fromEntries(sizes.map((n) => [n, req[n].id])),
    open_20_spans_ms: figure(click[20], BUDGET[20]),
    open_500_spans_ms: figure(click[500], BUDGET[500]),
    open_5000_spans_ms: figure(click[5000], BUDGET[5000]),
    enter_20_spans_ms: figure(enter[20], BUDGET[20]),
    enter_500_spans_ms: figure(enter[500], BUDGET[500]),
    enter_5000_spans_ms: figure(enter[5000], BUDGET[5000]),
    step_20_spans_ms: figure(step[20], BUDGET[20]),
    step_500_spans_ms: figure(step[500], BUDGET[500]),
    step_5000_spans_ms: figure(step[5000], BUDGET[5000]),
    find_5000_spans_ms: figure(find5000, BUDGET.find),
  };
  recordPerf(`detail-${BUFFER}`, browser, result);
  test.info().annotations.push({
    type: "measurement",
    description: sizes.map((n) => `${n} spans p95: click ${result[`open_${n}_spans_ms`].p95} ms, Enter ${result[`enter_${n}_spans_ms`].p95} ms, j/k ${result[`step_${n}_spans_ms`].p95} ms`).join("; ") + `; find p95 ${result.find_5000_spans_ms.p95} ms`,
  });
  for (const n of sizes) {
    for (const how of ["open", "enter", "step"] as const) {
      const f = result[`${how}_${n}_spans_ms`];
      expect(f.n, `${how} ${n} spans: samples`).toBeGreaterThanOrEqual(SAMPLES);
      expect(f.p95, `${how} ${n} spans: p95 at ${BUFFER} requests`).toBeLessThanOrEqual(BUDGET[n]);
    }
  }
  expect(result.find_5000_spans_ms.p95, `find in 5,000 spans: p95 at ${BUFFER} requests`).toBeLessThanOrEqual(BUDGET.find);
});

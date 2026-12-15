// REWYND-021 AC-8 and AC-10 (NFR-010): how long a detail takes, measured in the page against a real
// core. Opening a detail of 500 and of 5,000 spans from the list: from the click to the first
// waterfall row painted (the request fetched, decoded, laid out and rendered), p95 of 20 opens each
// (budgets 300 ms and 1.5 s). Find in a 5,000-span trace: from the keystroke to the filtered rows
// painted, the 120 ms debounce included, p95 of 20 finds (budget 300 ms). The two traces sit in a
// buffer of PERF_BUFFER requests (1,000, or 50,000; the budgets are the same at both). Results go to
// PERF_OUT/detail-<buffer>.json, with the machine and the browser (perfRecord.ts); without PERF_OUT the
// spec is skipped. Run it alone on a quiet machine.
//
//   PERF_OUT=<dir> [PERF_BUFFER=50000] [PERF_MACHINE=<label>] pnpm --filter @rewynd/dashboard e2e detail-perf

import { expect, test, type Page } from "@playwright/test";
import { startCore, type Core } from "./core.ts";
import { bigTrace, ms, seed, send } from "./otlp.ts";
import { recordPerf } from "./perfRecord.ts";

test.skip(!process.env.PERF_OUT, "set PERF_OUT to measure");
const BUFFER = Number(process.env.PERF_BUFFER ?? 1000);

const SAMPLES = 20;
let core: Core;
test.afterAll(async () => {
  await core?.stop();
});

const p = (xs: number[], q: number) => {
  const s = [...xs].sort((a, b) => a - b);
  return s[Math.min(s.length - 1, Math.ceil(q * s.length) - 1)]!;
};
const summary = (xs: number[]) => ({ samples: xs.map((x) => Math.round(x * 10) / 10), p50: p(xs, 0.5), p95: p(xs, 0.95), max: Math.max(...xs) });

/** timeOpen clicks a list row and measures, in the page, until the first waterfall row is painted. */
async function timeOpen(page: Page, id: string): Promise<number> {
  await page.evaluate(() => {
    const w = window as unknown as { __open?: Promise<number> };
    w.__open = new Promise((resolve) => {
      let t0 = 0;
      document.addEventListener("click", () => (t0 = performance.now()), { capture: true, once: true });
      const mo = new MutationObserver(() => {
        if (t0 > 0 && document.querySelector('[data-testid="wf-row"]')) {
          mo.disconnect();
          requestAnimationFrame(() => resolve(performance.now() - t0));
        }
      });
      mo.observe(document.body, { childList: true, subtree: true });
    });
  });
  await page.locator(`[role="grid"] [data-id="${id}"] .req`).click();
  const took = await page.evaluate(() => (window as unknown as { __open: Promise<number> }).__open);
  await expect(page.getByTestId("det-header")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByTestId("list-main")).toBeVisible();
  return took;
}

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

test(`AC-10 and AC-8: open a 500-span and a 5,000-span detail, and find in the 5,000-span one, in a ${BUFFER.toLocaleString("en")}-request buffer`, async ({ page, browser }) => {
  test.setTimeout(1_200_000);
  core = await startCore({ maxRequests: BUFFER });
  await seed(core.otlp, BUFFER - 2, 30 * 60_000);
  const start = BigInt(Date.now()) * 1_000_000n;
  const t500 = bigTrace(500, start - ms(2000));
  const t5000 = bigTrace(5000, start - ms(1000));
  await send(core.otlp, [t500]);
  await send(core.otlp, [t5000]);
  await page.setViewportSize({ width: 1600, height: 1000 });
  await page.goto(core.url);
  await expect(page.locator(`[role="grid"] [data-id="${t5000.traceId}"]`)).toBeVisible();

  const open500: number[] = [];
  const open5000: number[] = [];
  for (let i = 0; i < SAMPLES; i++) {
    open500.push(await timeOpen(page, t500.traceId));
    open5000.push(await timeOpen(page, t5000.traceId));
  }

  await page.locator(`[role="grid"] [data-id="${t5000.traceId}"] .req`).click();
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
    open_500_spans_ms: { ...summary(open500), budget: 300 },
    open_5000_spans_ms: { ...summary(open5000), budget: 1500 },
    find_5000_spans_ms: { ...summary(find5000), budget: 300 },
  };
  recordPerf(`detail-${BUFFER}`, browser, result);
  expect(result.open_500_spans_ms.p95).toBeLessThanOrEqual(300);
  expect(result.open_5000_spans_ms.p95).toBeLessThanOrEqual(1500);
  expect(result.find_5000_spans_ms.p95).toBeLessThanOrEqual(300);
});

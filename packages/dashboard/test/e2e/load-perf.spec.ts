// REWYND-024 AC-6 (NFR-010 "Load view: open or rescope to figures shown", Technical Design §10.1):
// p95 within 500 ms at 1,000 buffered requests and 3 s at 50,000. The core is seeded through OTLP
// with the prototype's mixed stories. Before every sample one more request is recorded, so the
// figures are never the stats cache's: each open and each rescope is timed with the server's whole
// computation. An open is the Load control clicked in the list, timed to the frame whose tiles show
// the new figures (the view drops its figures when it closes, so tiles mean the new ones); a rescope
// is a Last N entered or a service chosen, timed to the frame whose scope summary names the new
// scope. The figures are written to PERF_OUT/load-<size>.json (else E2E_OUT, else the temp directory),
// with the machine and the browser (perfRecord.ts).

import { expect, test, type Page } from "@playwright/test";
import { startCore, type Core } from "./core.ts";
import { http, seed, send } from "./otlp.ts";
import { recordPerf } from "./perfRecord.ts";

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

const ROUNDS = 5;

/** A rescope: what the page does, and the summary it leads to. */
type Step = { label: string; act: { last: string } | { service: string }; summary: RegExp };

const steps: Step[] = [
  { label: "last 500", act: { last: "500" }, summary: /^last 500 flows · all services · 500 flows$/ },
  { label: "whole buffer", act: { last: "" }, summary: /^Whole buffer · all services · \d+ flows$/ },
  { label: "service gateway", act: { service: "gateway" }, summary: /^Whole buffer · gateway · \d+ flows$/ },
  { label: "all services", act: { service: "gateway" }, summary: /^Whole buffer · all services · \d+ flows$/ },
];

/** another records one more request, so the next figures are computed afresh. */
const another = () => send(core.otlp, [http({ path: "/api/feed", route: "/api/feed", durMs: 42 })]);

/** timeOpen clicks Load in the list and resolves with the milliseconds until the tiles show figures. */
function timeOpen(page: Page): Promise<number> {
  return page.evaluate(
    () =>
      new Promise<number>((resolve, reject) => {
        const start = performance.now();
        document.querySelector<HTMLButtonElement>('[data-testid="req-nav-load"]')!.click();
        const check = () => {
          if (document.querySelector('[data-testid="tile-flows-v"]')) resolve(performance.now() - start);
          else if (performance.now() - start > 20_000) reject(new Error("no figures within 20 s"));
          else requestAnimationFrame(check);
        };
        requestAnimationFrame(check);
      }),
  );
}

/** timeRescope makes one scope change and resolves with the milliseconds until the summary names it. */
function timeRescope(page: Page, step: Step): Promise<number> {
  return page.evaluate(
    ({ act, summary }) =>
      new Promise<number>((resolve, reject) => {
        const want = new RegExp(summary);
        const start = performance.now();
        if ("last" in act) {
          const box = document.querySelector<HTMLInputElement>("#load-last")!;
          box.value = act.last;
          box.dispatchEvent(new Event("input", { bubbles: true }));
          box.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
        } else {
          document.querySelector<HTMLInputElement>(`#load-svc input[value="${act.service}"]`)!.click();
        }
        const check = () => {
          if (want.test(document.querySelector('[data-testid="scope-sum"]')?.textContent ?? "")) resolve(performance.now() - start);
          else if (performance.now() - start > 20_000) reject(new Error("the figures did not change within 20 s"));
          else requestAnimationFrame(check);
        };
        requestAnimationFrame(check);
      }),
    { act: step.act, summary: step.summary.source },
  );
}

const percentile = (sorted: number[], p: number) => sorted[Math.max(0, Math.ceil((p / 100) * sorted.length) - 1)]!;
const round = (ms: number) => Math.round(ms * 10) / 10;

function summarise(samples: number[]) {
  const sorted = [...samples].sort((a, b) => a - b);
  return { samples: samples.length, p50_ms: percentile(sorted, 50), p95_ms: percentile(sorted, 95), max_ms: sorted.at(-1)! };
}

for (const [size, budget] of [
  [1000, 500],
  [50000, 3000],
] as const) {
  test(`AC-6: opening or rescoping the load view shows figures within ${budget} ms p95 at ${size.toLocaleString("en")} requests`, async ({ page, browser }) => {
    test.setTimeout(20 * 60_000);
    core = await startCore({ maxRequests: size });
    await seed(core.otlp, size, 30 * 60_000);
    await page.goto(core.url);
    await expect(page.getByTestId("list-count")).toHaveText(`${size} recorded`, { timeout: 60_000 });
    // The services the scope offers are read once, as the popover does when it first opens.
    await page.goto(new URL("/load", core.url).href);
    await page.getByTestId("load-scope-service").click();
    await expect(page.locator('#load-svc input[value="gateway"]')).toBeVisible();
    await page.getByTestId("load-scope-service").click();
    await expect(page.getByTestId("tile-flows-v")).toHaveText(String(size), { timeout: 60_000 });

    const opens: number[] = [];
    const rescopes: { step: string; ms: number }[] = [];
    const computeMs: number[] = [];
    page.on("response", async (r) => {
      if (new URL(r.url()).pathname !== "/api/v1/stats" || !r.ok()) return;
      computeMs.push(((await r.json()) as { compute_ms: number }).compute_ms);
    });
    for (let i = 0; i < ROUNDS; i++) {
      for (const step of steps) {
        await another();
        rescopes.push({ step: step.label, ms: round(await timeRescope(page, step)) });
      }
      for (let k = 0; k < steps.length; k++) {
        await page.getByTestId("load-nav-requests").click();
        await expect(page.getByTestId("listbar")).toBeVisible();
        await another();
        opens.push(round(await timeOpen(page)));
      }
    }
    const all = [...opens, ...rescopes.map((r) => r.ms)];
    const result = {
      requests: size,
      budget_ms: budget,
      fresh_computation_each_sample: true,
      all: summarise(all),
      open: summarise(opens),
      rescope: summarise(rescopes.map((r) => r.ms)),
      server_compute_ms: summarise(computeMs),
      opens,
      rescopes,
    };
    recordPerf(`load-${size}`, browser, result);
    test.info().annotations.push({
      type: "measurement",
      description: `open p95 ${result.open.p95_ms} ms, rescope p95 ${result.rescope.p95_ms} ms, all p95 ${result.all.p95_ms} ms over ${all.length} samples`,
    });
    console.log(`load view at ${size}: ${JSON.stringify({ open: result.open, rescope: result.rescope, compute: result.server_compute_ms })}`);
    expect(result.open.p95_ms, `p95 of ${opens.length} opens at ${size} requests`).toBeLessThanOrEqual(budget);
    expect(result.rescope.p95_ms, `p95 of ${rescopes.length} rescopes at ${size} requests`).toBeLessThanOrEqual(budget);
  });
}

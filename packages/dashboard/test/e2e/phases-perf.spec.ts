// Where each dashboard journey's time goes (REQ-221; technical design §3.1): every journey of
// requirements §6.3 split into its phases, with no budget, so tracing never counts against one. The
// core is seeded through OTLP with the prototype's mixed stories, PERF_BUFFER (1,000 or 50,000) in
// all with one request each of 20, 500 and 5,000 spans the newest, and is then started again on
// that recording. Each journey is timed by its budget spec's end event (perfRecord.ts) while
// Chrome's trace is recorded through the DevTools protocol, and a performance.mark at each sample's
// start and end places the sample in the trace. A sample's phases, in ms:
//   core         the /api/ fetches started in it (Resource Timing), requestStart to responseStart
//   transfer     the same fetches, responseStart to responseEnd (each phase a union of intervals)
//   decode       JSON.parse in the page's Response.json, timed by a wrapper, plus the trace's
//                TextResourceDecoder and ResponseBodyLoader
//   script       FunctionCall, RunMicrotasks, EventDispatch, TimerFire, FireAnimationFrame,
//                FireIdleCallback, EvaluateScript, v8.*, V8.* and GC, less the JSON.parse time
//   styleLayout  UpdateLayoutTree, Layout, HitTest, PrePaint, Document::recalcStyle,
//                Document::rebuildLayoutTree, LocalFrameView::*, InlineNode::*, Blink.PrePaint.*
//                and Blink.CompositingInputs.*
//   paint        Paint, PaintArtifactCompositor::Update, Layerize, Commit, UpdateLayerTree and
//                UpdateLayer
//   otherMain    every other main-thread event
//   waiting      the sample less all main-thread work (core and transfer are seen from the page
//                within it)
// Main-thread time is self time: a sweep of the renderer main thread's nested events gives each
// microsecond to the innermost event. longestTask is the longest outermost event within the sample.
// PERF_OUT/phases-<buffer>.json holds, with the machine, the browser and the commit
// (perfRecord.ts), { buffer, rows_held, journeys: [{ journey, n, total, phases: { <phase>:
// { p50, p95 } }, longestTask, largest (the phase with the largest mean), samples }] }, nearest-rank
// percentiles in ms.
//
//   PERF=1 [PERF_BUFFER=50000] [PERF_OUT=<dir>] [PERF_MACHINE=<label>] pnpm --filter @rewynd/dashboard e2e test/e2e/phases-perf.spec.ts

import { expect, test, type Browser, type CDPSession, type Page } from "@playwright/test";
import { MAX_ROWS, PAGE_ROWS } from "../../src/logic/listMerge.ts";
import { startCore, type Core } from "./core.ts";
import { bigTrace, ms, seed, send } from "./otlp.ts";
import { backToList, firstPage, nearestRank, recordPerf, timeChange, timeKey, timeOlder, timeOpen, timeStep, watchFirstPage, type FilterAct, type Rows, type Timed } from "./perfRecord.ts";

const BUFFER = Number(process.env.PERF_BUFFER ?? 1000);
const SAMPLES = 20;
const MOVES = 40;
const CATEGORIES = ["devtools.timeline", "disabled-by-default-devtools.timeline", "blink.user_timing", "v8.execute", "toplevel"];
const PHASES = ["core", "transfer", "decode", "script", "styleLayout", "paint", "otherMain", "waiting"] as const;
type Phase = (typeof PHASES)[number];
type Sample = Record<Phase | "total" | "longestTask", number>;

test.skip(!process.env.PERF, "PERF=1 runs the phase measurement");

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

/** instrument runs in the page before it loads: Resource Timing kept, and the time of each JSON.parse that Response.json does. */
function instrument(): void {
  const w = window as unknown as { __parse: [number, number][] };
  w.__parse = [];
  performance.setResourceTimingBufferSize(100_000);
  Response.prototype.json = async function (this: Response) {
    const body = await this.text();
    const start = performance.now();
    const value: unknown = JSON.parse(body);
    w.__parse.push([start, performance.now()]);
    return value;
  };
}

type PageSide = { core: number; transfer: number; parse: number };

/** pageSide marks a sample's start and end for the trace and reads its core, transfer and JSON.parse time in the page. */
function pageSide(page: Page, mark: string, t: Timed): Promise<PageSide> {
  return page.evaluate(
    ({ mark, t0, t1 }) => {
      performance.mark(`${mark}:start`, { startTime: t0 });
      performance.mark(`${mark}:end`, { startTime: t1 });
      const union = (xs: [number, number][]) => {
        let sum = 0;
        let end = t0;
        for (const [a, b] of xs.map(([a, b]) => [Math.max(a, t0), Math.min(b, t1)]).sort((x, y) => x[0]! - y[0]!)) {
          if (b! > end) {
            sum += b! - Math.max(a!, end);
            end = b!;
          }
        }
        return sum;
      };
      const api = (performance.getEntriesByType("resource") as PerformanceResourceTiming[]).filter((e) => new URL(e.name).pathname.startsWith("/api/") && e.startTime >= t0 && e.startTime <= t1);
      return {
        core: union(api.map((e) => [e.requestStart, e.responseStart])),
        transfer: union(api.map((e) => [e.responseStart, e.responseEnd])),
        parse: union((window as unknown as { __parse: [number, number][] }).__parse),
      };
    },
    { mark, t0: t.t0, t1: t.t0 + t.ms },
  );
}

type TraceEvent = { name: string; ph: string; ts: number; dur?: number; pid: number; tid: number };
type Slice = { name: string; ts: number; end: number };

const SCRIPT = new Set(["FunctionCall", "RunMicrotasks", "EventDispatch", "TimerFire", "FireAnimationFrame", "FireIdleCallback", "EvaluateScript"]);
const STYLE_LAYOUT = new Set(["UpdateLayoutTree", "Layout", "HitTest", "PrePaint"]);
const PAINT = new Set(["Paint", "PaintArtifactCompositor::Update", "Layerize", "Commit", "UpdateLayerTree", "UpdateLayer"]);

function phaseOf(name: string): "decode" | "script" | "styleLayout" | "paint" | "otherMain" {
  if (name.startsWith("TextResourceDecoder") || name.startsWith("ResponseBodyLoader")) return "decode";
  if (SCRIPT.has(name) || /^(v8\.|V8\.|MajorGC|MinorGC|BlinkGC|CppGC)/.test(name)) return "script";
  if (STYLE_LAYOUT.has(name) || /^(Document::recalcStyle|Document::rebuildLayoutTree|LocalFrameView::|InlineNode::|Blink\.PrePaint|Blink\.CompositingInputs)/.test(name)) return "styleLayout";
  if (PAINT.has(name)) return "paint";
  return "otherMain";
}

/** slices are one thread's complete events and begin/end pairs, outer before inner. */
function slices(events: TraceEvent[], pid: number, tid: number): Slice[] {
  const out: Slice[] = [];
  const open: TraceEvent[] = [];
  for (const e of events.filter((e) => e.pid === pid && e.tid === tid).sort((a, b) => a.ts - b.ts)) {
    if (e.ph === "X" && e.dur !== undefined) out.push({ name: e.name, ts: e.ts, end: e.ts + e.dur });
    else if (e.ph === "B") open.push(e);
    else if (e.ph === "E" && open.length > 0) {
      const b = open.pop()!;
      out.push({ name: b.name, ts: b.ts, end: e.ts });
    }
  }
  return out.sort((a, b) => a.ts - b.ts || b.end - a.end);
}

/** sweep gives each microsecond of [from, to] on a thread to its innermost event, by phase, in ms, with the longest outermost event. */
function sweep(thread: Slice[], from: number, to: number) {
  const self = { decode: 0, script: 0, styleLayout: 0, paint: 0, otherMain: 0 };
  let longestTask = 0;
  const add = (name: string, a: number, b: number) => {
    const d = Math.min(b, to) - Math.max(a, from);
    if (d > 0) self[phaseOf(name)] += d / 1000;
  };
  const stack: Slice[] = [];
  let at = from;
  const pop = () => {
    const top = stack.pop()!;
    add(top.name, at, top.end);
    at = top.end;
  };
  for (const s of thread) {
    if (s.end <= from) continue;
    if (s.ts >= to) break;
    while (stack.length > 0 && stack.at(-1)!.end <= s.ts) pop();
    const parent = stack.at(-1);
    if (parent) add(parent.name, at, s.ts);
    else longestTask = Math.max(longestTask, (Math.min(s.end, to) - Math.max(s.ts, from)) / 1000);
    at = s.ts;
    stack.push(parent ? { ...s, end: Math.min(s.end, parent.end) } : s);
  }
  while (stack.length > 0) pop();
  return { ...self, longestTask };
}

type Taken = { journey: string; mark: string; ms: number; side: PageSide };

/** traced runs take while Chrome records a trace, and adds each sample take took, split into its phases, to its journey. */
async function traced(cdp: CDPSession, byJourney: Map<string, Sample[]>, take: (sample: (journey: string, page: Page, t: Timed) => Promise<void>) => Promise<void>): Promise<void> {
  const events: TraceEvent[] = [];
  const collect = ({ value }: { value: object[] }) => {
    for (const e of value as TraceEvent[]) if ("XBEIR".includes(e.ph)) events.push({ name: e.name, ph: e.ph, ts: e.ts, dur: e.dur, pid: e.pid, tid: e.tid });
  };
  cdp.on("Tracing.dataCollected", collect);
  const complete = new Promise<{ dataLossOccurred: boolean }>((ok) => cdp.once("Tracing.tracingComplete", ok));
  await cdp.send("Tracing.start", { transferMode: "ReportEvents", traceConfig: { recordMode: "recordAsMuchAsPossible", includedCategories: CATEGORIES } });
  const taken: Taken[] = [];
  try {
    await take(async (journey, page, t) => {
      const mark = `phases ${journey} ${taken.length}`;
      taken.push({ journey, mark, ms: t.ms, side: await pageSide(page, mark, t) });
    });
  } finally {
    await cdp.send("Tracing.end");
  }
  const { dataLossOccurred } = await complete;
  cdp.off("Tracing.dataCollected", collect);
  expect(dataLossOccurred, "the trace lost data").toBe(false);

  const marks = new Map(events.filter((e) => e.ph === "I" || e.ph === "R").map((e) => [e.name, e]));
  const threads = new Map<string, Slice[]>();
  for (const t of taken) {
    const start = marks.get(`${t.mark}:start`);
    const end = marks.get(`${t.mark}:end`);
    if (!start || !end) throw new Error(`${t.mark}: its marks are not in the trace`);
    const key = `${end.pid}:${end.tid}`;
    if (!threads.has(key)) threads.set(key, slices(events, end.pid, end.tid));
    const self = sweep(threads.get(key)!, start.ts, end.ts);
    const busy = self.decode + self.script + self.styleLayout + self.paint + self.otherMain;
    const sample: Sample = {
      total: t.ms,
      core: t.side.core,
      transfer: t.side.transfer,
      decode: self.decode + t.side.parse,
      script: Math.max(0, self.script - t.side.parse),
      styleLayout: self.styleLayout,
      paint: self.paint,
      otherMain: self.otherMain,
      waiting: Math.max(0, t.ms - busy),
      longestTask: self.longestTask,
    };
    byJourney.set(t.journey, [...(byJourney.get(t.journey) ?? []), sample]);
  }
}

const round = (n: number) => Math.round(n * 10) / 10;

function summary(journey: string, samples: Sample[]) {
  const pct = (key: keyof Sample) => {
    const xs = samples.map((s) => s[key]);
    return { p50: round(nearestRank(xs, 50)), p95: round(nearestRank(xs, 95)) };
  };
  const mean = (p: Phase) => samples.reduce((sum, s) => sum + s[p], 0) / samples.length;
  return {
    journey,
    n: samples.length,
    total: pct("total"),
    phases: Object.fromEntries(PHASES.map((p) => [p, pct(p)])),
    longestTask: pct("longestTask"),
    largest: PHASES.reduce((a, b) => (mean(b) > mean(a) ? b : a)),
    samples: samples.map((s) => Object.fromEntries(Object.entries(s).map(([k, v]) => [k, round(v)]))),
  };
}

async function newPage(browser: Browser, viewport: { width: number; height: number }): Promise<Page> {
  const context = await browser.newContext({ viewport });
  await context.addInitScript(instrument);
  await context.addInitScript(watchFirstPage);
  return context.newPage();
}

test(`the phases of every dashboard journey at ${BUFFER.toLocaleString("en")} requests`, async ({ browser }) => {
  test.setTimeout(60 * 60_000);
  core = await startCore({ maxRequests: BUFFER });
  await seed(core.otlp, BUFFER - 3, 30 * 60_000);
  const now = BigInt(Date.now()) * 1_000_000n;
  for (const [n, ago] of [[20, 3], [500, 2], [5000, 1]] as const) await send(core.otlp, [bigTrace(n, now - ms(ago))]);
  await core.kill();
  await core.start();

  const res = await fetch(new URL("api/v1/requests?limit=3", core.url));
  const items = ((await res.json()) as { items: { request: { id: string; trace_id: string; path: string } }[] }).items.map((i) => i.request);
  expect(items.map((r) => r.path)).toEqual(["/api/big/5000", "/api/big/500", "/api/big/20"]);
  const sizes = [20, 500, 5000] as const;
  const req = { 5000: { ...items[0]!, row: 1 }, 500: { ...items[1]!, row: 2 }, 20: { ...items[2]!, row: 3 } };
  const held = Math.min(BUFFER, MAX_ROWS);
  const cdp = await browser.newBrowserCDPSession();
  const byJourney = new Map<string, Sample[]>();

  for (let i = 0; i < SAMPLES; i++) {
    const page = await newPage(browser, { width: 1280, height: 800 });
    await traced(cdp, byJourney, async (sample) => {
      await page.goto(core.url);
      await page.waitForFunction(() => (window as unknown as { __list: number }).__list > 0, undefined, { timeout: 30_000 });
      await sample("first load", page, { t0: 0, ms: await page.evaluate(() => (window as unknown as { __list: number }).__list) });
    });
    if (i === 0) await expect(page.getByTestId("list-count")).toHaveText(`${BUFFER} recorded`);
    await page.context().close();
  }

  const page = await newPage(browser, { width: 1280, height: 800 });
  const grid = page.getByRole("grid");
  await traced(cdp, byJourney, async (sample) => {
    for (let taken = 0; taken < SAMPLES; ) {
      await page.goto(core.url);
      await expect(grid).toHaveAttribute("aria-rowcount", String(PAGE_ROWS), { timeout: 30_000 });
      for (let n = PAGE_ROWS; n < held; n += PAGE_ROWS, taken++) await sample("load older", page, await timeOlder(page, n + PAGE_ROWS));
    }
  });
  await expect(grid).toHaveAttribute("aria-rowcount", String(held));

  await page.getByTestId("list-main").evaluate((el) => (el.scrollTop = 0));
  await page.keyboard.press("g");
  await traced(cdp, byJourney, async (sample) => {
    for (let i = 0; i < MOVES; i++) await sample("key j near the top", page, await timeKey(page, "j"));
  });
  await page.keyboard.press("G");
  await traced(cdp, byJourney, async (sample) => {
    for (let i = 0; i < MOVES; i++) await sample("key k at the end", page, await timeKey(page, "k"));
  });
  await page.getByTestId("list-main").evaluate((el) => (el.scrollTop = 0));
  await traced(cdp, byJourney, async (sample) => {
    for (let i = 0, t = await timeStep(page); t !== null && i < MOVES; i++, t = await timeStep(page)) await sample("scroll step", page, t);
  });

  await page.keyboard.press("g");
  const cycle = async (journey: string, changes: [FilterAct, string][]) => {
    const wants: Rows[] = await Promise.all(changes.map(([, query]) => firstPage(core.url, query)));
    await traced(cdp, byJourney, async (sample) => {
      for (let i = 0; i < SAMPLES / changes.length; i++) {
        for (const [k, [act]] of changes.entries()) await sample(journey, page, await timeChange(page, act, wants[k]!));
      }
    });
  };
  await cycle("filter", [
    [{ click: 'input[name="f-status"][value="5xx"]', checked: true }, "status=5xx&"],
    [{ click: 'input[name="f-status"][value="all"]', checked: true }, ""],
  ]);
  await cycle("search", [
    [{ search: "users" }, "q=users&"],
    [{ search: "" }, ""],
  ]);

  await page.setViewportSize({ width: 1600, height: 1000 });
  const row = (n: (typeof sizes)[number]) => page.locator(`[role="grid"] [data-id="${req[n].id}"] .req`);
  for (const n of sizes) {
    await traced(cdp, byJourney, async (sample) => {
      for (let i = 0; i < SAMPLES; i++) {
        await sample(`open by click, ${n} spans`, page, await timeOpen(page, req[n].trace_id, "click", () => row(n).click()));
        await backToList(page, req[n].id);
      }
    });
  }
  for (const n of sizes) {
    await page.keyboard.press("g");
    for (let r = 1; r < req[n].row; r++) await page.keyboard.press("j");
    await expect(page.locator(`[role="grid"] [data-id="${req[n].id}"]`)).toHaveAttribute("aria-selected", "true");
    await traced(cdp, byJourney, async (sample) => {
      for (let i = 0; i < SAMPLES; i++) {
        await sample(`open by Enter, ${n} spans`, page, await timeOpen(page, req[n].trace_id, "keydown", () => page.keyboard.press("Enter")));
        await backToList(page, req[n].id);
      }
    });
  }
  await row(500).click();
  await expect(page.getByTestId("wf-row").first()).toBeVisible();
  await traced(cdp, byJourney, async (sample) => {
    for (let i = 0; i < SAMPLES; i++) {
      for (const [key, n] of [["k", 5000], ["j", 500], ["j", 20], ["k", 500]] as const) {
        await sample(`j or k in a detail, ${n} spans`, page, await timeOpen(page, req[n].trace_id, "keydown", () => page.keyboard.press(key)));
      }
    }
  });
  await page.context().close();
  await cdp.detach();

  const journeys = [...byJourney].map(([journey, samples]) => summary(journey, samples));
  recordPerf(`phases-${BUFFER}`, browser, { buffer: BUFFER, rows_held: held, journeys });
  test.info().annotations.push({
    type: "measurement",
    description: journeys.map((j) => `${j.journey}: p95 ${j.total.p95} ms over ${j.n}, largest ${j.largest}`).join("; "),
  });
  for (const j of journeys) expect(j.n, `${j.journey}: samples`).toBeGreaterThanOrEqual(SAMPLES);
});

// NFR-202 "Moving the selection is instant" (REQ-222; technical design §3.8, §14): from the keydown
// of j, k, ↓, ↑, g or G to the first animation frame that paints the newly selected row, selected
// and in view, p95 within 100 ms over more than 100 moves, with the list holding 5,000 rows
// (MAX_ROWS; at the default buffer, all 1,000), near the top, the middle and the end of the held
// rows (timeKey, perfRecord.ts). Every move must land on the row its key names. Then key repeat:
// Playwright's keyboard.down does not repeat, so j is sent as a held key sends it, a keydown marked
// repeat every 33 ms for 3 s and one keyup; every row it selects must be painted selected in turn,
// and the Long Tasks API must report no task over 50 ms. The core is seeded through OTLP with the
// prototype's mixed stories. Results go to PERF_OUT/keyboard-<buffer>.json with the machine, the
// browser and the commit (perfRecord.ts).
//
//   PERF=1 [PERF_BUFFER=50000] [PERF_OUT=<dir>] [PERF_MACHINE=<label>] pnpm --filter @rewynd/dashboard e2e test/e2e/keyboard-perf.spec.ts

import { expect, test, type Page } from "@playwright/test";
import { MAX_ROWS } from "../../src/logic/listMerge.ts";
import { startCore, type Core } from "./core.ts";
import { seed } from "./otlp.ts";
import { figure, recordPerf, timeKey } from "./perfRecord.ts";

const BUFFER = Number(process.env.PERF_BUFFER ?? 1000);
const BUDGET_MS = 100;
const LONG_TASK_MS = 50;
const REPEAT_EVERY_MS = 33;
const REPEAT_FOR_MS = 3000;
const PRESSES = 10; // of each of j, ↓, k and ↑ at each place
const ENDS = 10; // g and G in turn

test.skip(!process.env.PERF, "PERF=1 runs the keyboard measurement");

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

/** holdRows scrolls the list to its foot until it holds want rows, loaded as scrolling loads them. */
async function holdRows(page: Page, want: number): Promise<void> {
  const grid = page.getByRole("grid");
  for (let n = 200; n < want; n += 200) {
    await page.getByTestId("list-main").evaluate((el) => (el.scrollTop = el.scrollHeight));
    await expect(grid).toHaveAttribute("aria-rowcount", String(n + 200));
  }
}

type Repeat = { on: boolean; keydowns: number; frames: number[]; longTasks: number[] };

test(`NFR-202: j, k, the arrows, g and G paint the selected row within ${BUDGET_MS} ms p95 with ${Math.min(BUFFER, MAX_ROWS).toLocaleString("en")} rows held at ${BUFFER.toLocaleString("en")} requests, and held j paints every row with no long task`, async ({ page, browser }) => {
  test.setTimeout(30 * 60_000);
  core = await startCore({ maxRequests: BUFFER });
  await seed(core.otlp, BUFFER, 30 * 60_000);
  await page.goto(core.url);
  const grid = page.getByRole("grid");
  await expect(grid).toHaveAttribute("aria-rowcount", "200", { timeout: 30_000 });
  await expect(page.getByTestId("list-count")).toHaveText(`${BUFFER} recorded`);
  const held = Math.min(BUFFER, MAX_ROWS);
  await holdRows(page, held);
  await page.getByTestId("list-main").evaluate((el) => (el.scrollTop = 0));

  const moves: { place: string; key: string; ms: number }[] = [];
  const press = async (place: string, key: string, to: number) => {
    const m = await timeKey(page, key);
    expect(m.row, `${key} near the ${place} selects row ${to}`).toBe(to);
    moves.push({ place, key, ms: m.ms });
  };
  // From row `from`, ten presses each of j, ↓, k and ↑, back to where they started; at the end of
  // the rows, k and ↑ first.
  const around = async (place: string, from: number) => {
    let at = from;
    const keys = from === held ? ["k", "ArrowUp", "j", "ArrowDown"] : ["j", "ArrowDown", "k", "ArrowUp"];
    for (const key of keys) {
      for (let i = 0; i < PRESSES; i++) {
        at += key === "j" || key === "ArrowDown" ? 1 : -1;
        await press(place, key, at);
      }
    }
  };

  await press("top", "g", 1);
  await around("top", 1);

  // The middle row is selected the way a developer comes back to it: opened, then Esc to the list.
  const middle = Math.floor(held / 2);
  await page.getByTestId("list-main").evaluate((el, at) => {
    const grid = el.querySelector<HTMLElement>('[role="grid"]')!;
    el.scrollTop = ((at - 1) * parseFloat(grid.style.height)) / Number(grid.getAttribute("aria-rowcount")) - el.clientHeight / 2;
  }, middle);
  await page.locator(`[role="grid"] [aria-rowindex="${middle}"] .req`).click();
  await expect(page.getByTestId("det-header")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.locator('[role="grid"] [aria-selected="true"]')).toHaveAttribute("aria-rowindex", String(middle));
  await around("middle", middle);

  await press("end", "G", held);
  await around("end", held);
  for (let i = 0; i < ENDS; i++) await press("ends", i % 2 === 0 ? "g" : "G", i % 2 === 0 ? 1 : held);

  // Key repeat from the first row, each frame's selected row in view recorded (0 when none is).
  await press("ends", "g", 1);
  await page.evaluate(() => {
    const w = window as unknown as { __repeat: Repeat };
    const r: Repeat = { on: true, keydowns: 0, frames: [], longTasks: [] };
    w.__repeat = r;
    new PerformanceObserver((list) => {
      for (const e of list.getEntries()) r.longTasks.push(Math.round(e.duration * 10) / 10);
    }).observe({ type: "longtask" });
    addEventListener("keydown", () => void (r.on && r.keydowns++), { capture: true });
    const scroller = document.querySelector<HTMLElement>('[data-testid="list-main"]')!;
    const frame = () => {
      if (!r.on) return;
      const row = scroller.querySelector<HTMLElement>('[role="row"][aria-selected="true"]');
      const box = row?.getBoundingClientRect();
      const top = scroller.querySelector(".cols")!.getBoundingClientRect().bottom;
      r.frames.push(row && box && box.top >= top - 1 && box.bottom <= scroller.getBoundingClientRect().bottom + 1 ? Number(row.getAttribute("aria-rowindex")) : 0);
      requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
  });
  const j = { key: "j", code: "KeyJ", windowsVirtualKeyCode: 74, text: "j" };
  const cdp = await page.context().newCDPSession(page);
  const t0 = Date.now();
  let presses = 0;
  for (let due = t0; due <= t0 + REPEAT_FOR_MS; due += REPEAT_EVERY_MS) {
    if (due > Date.now()) await new Promise((r) => setTimeout(r, due - Date.now()));
    await cdp.send("Input.dispatchKeyEvent", { type: "keyDown", autoRepeat: presses > 0, ...j });
    presses++;
  }
  const repeatedFor = Date.now() - t0;
  await cdp.send("Input.dispatchKeyEvent", { type: "keyUp", ...j });
  await cdp.detach();
  await page.waitForTimeout(500);
  const seen = await page.evaluate(() => {
    const r = (window as unknown as { __repeat: Repeat }).__repeat;
    r.on = false;
    return r;
  });
  const painted = new Set(seen.frames);
  const notPainted = Array.from({ length: presses }, (_, i) => i + 2).filter((row) => !painted.has(row));
  const longTasks = seen.longTasks.filter((d) => d > LONG_TASK_MS);

  const keys = ["j", "ArrowDown", "k", "ArrowUp", "g", "G"];
  const result = {
    buffer: BUFFER,
    rows_held: held,
    budget_ms: BUDGET_MS,
    moves: figure(moves.map((m) => m.ms), BUDGET_MS),
    by_place: Object.fromEntries(["top", "middle", "end", "ends"].map((p) => [p, figure(moves.filter((m) => m.place === p).map((m) => m.ms), BUDGET_MS)])),
    by_key: Object.fromEntries(keys.map((k) => [k, figure(moves.filter((m) => m.key === k).map((m) => m.ms), BUDGET_MS)])),
    repeat: {
      every_ms: REPEAT_EVERY_MS,
      for_ms: repeatedFor,
      presses,
      keydowns_seen: seen.keydowns,
      last_row: seen.frames.at(-1) ?? 0,
      frames: seen.frames.length,
      rows_not_painted: notPainted.length,
      not_painted: notPainted,
      long_tasks_ms: seen.longTasks,
      longest_task_ms: Math.max(0, ...seen.longTasks),
      budget_long_task_ms: LONG_TASK_MS,
    },
  };
  recordPerf(`keyboard-${BUFFER}`, browser, result);
  test.info().annotations.push({
    type: "measurement",
    description: `moves p50 ${result.moves.p50} ms, p95 ${result.moves.p95} ms over ${moves.length}; held j: ${presses} presses, ${notPainted.length} rows not painted, longest task ${result.repeat.longest_task_ms} ms`,
  });
  expect(moves.length).toBeGreaterThanOrEqual(100);
  expect(result.moves.p95, `p95 of ${moves.length} moves with ${held} rows held at ${BUFFER} requests`).toBeLessThanOrEqual(BUDGET_MS);
  expect(seen.keydowns, "every repeated keydown reached the page").toBe(presses);
  expect(result.repeat.last_row, "each repeated j moved the selection one row").toBe(presses + 1);
  expect(notPainted, "every row held j selects is painted selected in turn").toEqual([]);
  expect(longTasks, `no task over ${LONG_TASK_MS} ms while j is held`).toEqual([]);
});

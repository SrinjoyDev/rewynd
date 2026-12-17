// What every browser performance spec records with its figures (NFR-010, RELEASING.md
// "Performance"): the machine it ran on, the browser's version and the commit it measured, so a
// figure is never taken for another machine's or another commit's. PERF_MACHINE labels the machine
// ("reference laptop: <model>", or "builder: i7-10610U under WSL2 — not the reference laptop");
// without it the figures say "unlabelled". Each spec writes one JSON file into PERF_OUT (else
// E2E_OUT, else a folder in the temp directory); perf-table.mjs turns a folder of them into the
// release notes' table. Every figure is a percentile by nearest rank (NFR-201 to NFR-208: p95 over
// at least 20 samples). The time* functions below are each journey's end event, shared by its
// budget spec and phases-perf.spec.ts: each resolves with t0, the start on the page's clock (the
// input event's timeStamp, or performance.now() for a scripted change), and ms, from t0 to the
// first animation frame that shows the result.

import { expect, type Browser, type Page } from "@playwright/test";
import { spawnSync } from "node:child_process";
import { mkdirSync, writeFileSync } from "node:fs";
import { cpus, platform, release, tmpdir, totalmem } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { PAGE_ROWS } from "../../src/logic/listMerge.ts";

export const perfDir = (): string => process.env.PERF_OUT ?? process.env.E2E_OUT ?? join(tmpdir(), "rewynd-dashboard-e2e");

export function machine() {
  return {
    label: process.env.PERF_MACHINE || `unlabelled: ${cpus()[0]?.model ?? "unknown CPU"}`,
    cpu: cpus()[0]?.model ?? "unknown",
    threads: cpus().length,
    memory_gb: Math.round(totalmem() / 2 ** 30),
    os: `${platform()} ${release()}`,
  };
}

/** commit is the checkout's HEAD, with " (modified)" when tracked files differ from it. */
export function commit(): string {
  const git = (...args: string[]) => spawnSync("git", args, { cwd: dirname(fileURLToPath(import.meta.url)), encoding: "utf8" });
  const head = git("rev-parse", "HEAD");
  if (head.status !== 0) return "unknown";
  return `${head.stdout.trim()}${git("status", "--porcelain", "--untracked-files=no").stdout.trim() ? " (modified)" : ""}`;
}

/** recordPerf writes result as PERF_OUT/<name>.json, with the machine, the browser and the commit, and returns the path. */
export function recordPerf(name: string, browser: Browser, result: Record<string, unknown>): string {
  const dir = perfDir();
  mkdirSync(dir, { recursive: true });
  const path = join(dir, `${name}.json`);
  const doc = { name, measured_at: new Date().toISOString(), machine: machine(), browser: `${browser.browserType().name()} ${browser.version()}`, commit: commit(), ...result };
  writeFileSync(path, `${JSON.stringify(doc, null, 2)}\n`);
  return path;
}

/** nearestRank is the p-th percentile of xs by nearest rank: the smallest sample with at least p % of them at or below it. */
export function nearestRank(xs: readonly number[], p: number): number {
  const s = [...xs].sort((a, b) => a - b);
  return s[Math.max(0, Math.ceil((p / 100) * s.length) - 1)]!;
}

const round = (ms: number) => Math.round(ms * 10) / 10;

/** figure is how a timed journey is recorded: its samples in ms, their count, p50, p95 and maximum, and its budget. */
export function figure(samples: readonly number[], budget: number) {
  const ms = samples.map(round);
  return { n: ms.length, p50: nearestRank(ms, 50), p95: nearestRank(ms, 95), max: Math.max(...ms), budget, samples: ms };
}

export type Timed = { t0: number; ms: number };

/**
 * watchFirstPage runs in the page before it loads (addInitScript): it sets window.__list to the
 * time of the first frame after the grid holds its first page of rows with the first rendered.
 */
export function watchFirstPage(): void {
  const w = window as unknown as { __list: number };
  w.__list = 0;
  const seen = new MutationObserver(() => {
    const grid = document.querySelector('[role="grid"]');
    if (grid?.getAttribute("aria-rowcount") !== "200" || !grid.querySelector('[aria-rowindex="1"]')) return;
    seen.disconnect();
    requestAnimationFrame(() => (w.__list = performance.now()));
  });
  seen.observe(document, { childList: true, subtree: true, attributes: true, attributeFilter: ["aria-rowcount"] });
}

/**
 * timeKey presses key in the list and resolves when the row it selected is painted, selected and in
 * view below the column header, with that row's place (aria-rowindex). The row is the one selected
 * in the first frame after the keydown, when the key's handler and the render it causes have run.
 */
export async function timeKey(page: Page, key: string): Promise<Timed & { row: number }> {
  await page.evaluate(() => {
    const w = window as unknown as { __key?: Promise<Timed & { row: number }> };
    w.__key = new Promise((resolve, reject) => {
      addEventListener(
        "keydown",
        (e) => {
          const t0 = e.timeStamp;
          let id: string | undefined;
          const frame = () => {
            const scroller = document.querySelector<HTMLElement>('[data-testid="list-main"]')!;
            id ??= scroller.querySelector<HTMLElement>('[role="row"][aria-selected="true"]')?.dataset.id;
            const row = id === undefined ? null : scroller.querySelector<HTMLElement>(`[role="row"][data-id="${id}"]`);
            const box = row?.getBoundingClientRect();
            const top = scroller.querySelector(".cols")!.getBoundingClientRect().bottom;
            if (row && box && row.getAttribute("aria-selected") === "true" && box.top >= top - 1 && box.bottom <= scroller.getBoundingClientRect().bottom + 1) {
              resolve({ t0, ms: performance.now() - t0, row: Number(row.getAttribute("aria-rowindex")) });
            } else if (performance.now() - t0 > 10_000) reject(new Error(`${e.key}: no selected row painted in view within 10 s`));
            else requestAnimationFrame(frame);
          };
          requestAnimationFrame(frame);
        },
        { capture: true, once: true },
      );
    });
  });
  await page.keyboard.press(key);
  return page.evaluate(() => (window as unknown as { __key: Promise<Timed & { row: number }> }).__key);
}

/** timeOlder scrolls the list's foot into view and resolves when the grid holds want rows and renders the first of the page it loaded. */
export function timeOlder(page: Page, want: number): Promise<Timed> {
  return page.evaluate(
    ({ want, rows }) =>
      new Promise<Timed>((resolve, reject) => {
        const scroller = document.querySelector<HTMLElement>('[data-testid="list-main"]')!;
        const grid = scroller.querySelector<HTMLElement>('[role="grid"]')!;
        const t0 = performance.now();
        scroller.scrollTop = scroller.scrollHeight;
        const frame = () => {
          if (grid.getAttribute("aria-rowcount") === String(want) && grid.querySelector(`[aria-rowindex="${want - rows + 1}"]`)) resolve({ t0, ms: performance.now() - t0 });
          else if (performance.now() - t0 > 10_000) reject(new Error(`the list did not reach ${want} rows within 10 s`));
          else requestAnimationFrame(frame);
        };
        requestAnimationFrame(frame);
      }),
    { want, rows: PAGE_ROWS },
  );
}

/** timeStep scrolls the list down by one viewport of rows and resolves when every row slot in view holds its row, or with null at the end. */
export function timeStep(page: Page): Promise<Timed | null> {
  return page.evaluate(
    () =>
      new Promise<Timed | null>((resolve, reject) => {
        const scroller = document.querySelector<HTMLElement>('[data-testid="list-main"]')!;
        const grid = scroller.querySelector<HTMLElement>('[role="grid"]')!;
        const rows = Number(grid.getAttribute("aria-rowcount"));
        const rowHeight = parseFloat(grid.style.height) / rows;
        const view = scroller.clientHeight - grid.offsetTop;
        if (scroller.scrollTop >= scroller.scrollHeight - scroller.clientHeight - 1) return resolve(null);
        const t0 = performance.now();
        scroller.scrollTop += view;
        const frame = () => {
          const first = Math.floor(scroller.scrollTop / rowHeight);
          const last = Math.min(rows - 1, Math.floor((scroller.scrollTop + view - 1) / rowHeight));
          let painted = true;
          for (let i = first; i <= last && painted; i++) {
            painted = grid.querySelector<HTMLElement>(`[aria-rowindex="${i + 1}"]`)?.style.transform === `translateY(${i * rowHeight}px)`;
          }
          if (painted) resolve({ t0, ms: performance.now() - t0 });
          else if (performance.now() - t0 > 10_000) reject(new Error(`rows ${first + 1} to ${last + 1} were not all painted within 10 s`));
          else requestAnimationFrame(frame);
        };
        requestAnimationFrame(frame);
      }),
  );
}

/** A filter change: a click that leaves its control checked or not, or the search box's text. */
export type FilterAct = { click: string; checked: boolean } | { search: string };
/** What the grid shows for a query: its first row's id (null when nothing matches) and its row count. */
export type Rows = { first: string | null; count: number };

/** firstPage reads from the core the first page of rows a query shows. */
export async function firstPage(core: string, query: string): Promise<Rows> {
  const res = await fetch(new URL(`api/v1/requests?${query}limit=${PAGE_ROWS}`, core));
  if (!res.ok) throw new Error(`${query}: ${res.status}`);
  const page = (await res.json()) as { items: { request: { id: string } }[] };
  return { first: page.items[0]?.request.id ?? null, count: page.items.length };
}

/**
 * timeChange makes one filter change in the page (a search waits out its debounce) and resolves
 * when the grid shows want, or the empty state when want is empty, with control, for a click, the
 * milliseconds until its control shows its new state.
 */
export function timeChange(page: Page, act: FilterAct, want: Rows): Promise<Timed & { control: number | null }> {
  return page.evaluate(
    ({ act, want }) =>
      new Promise<Timed & { control: number | null }>((resolve, reject) => {
        const shown = () => {
          if (want.count === 0) return document.querySelector('[data-testid="filtered-empty"]') !== null;
          const grid = document.querySelector('[role="grid"]');
          const first = grid?.querySelector<HTMLElement>('[aria-rowindex="1"]');
          return grid?.getAttribute("aria-rowcount") === String(want.count) && first?.dataset.id === want.first;
        };
        let control: number | null = null;
        let controlShown = () => true;
        const t0 = performance.now();
        if ("click" in act) {
          // The control is found again each frame: a render may replace it.
          controlShown = () => document.querySelector<HTMLInputElement>(act.click)?.checked === act.checked;
          document.querySelector<HTMLInputElement>(act.click)!.click();
        } else {
          const box = document.querySelector<HTMLInputElement>("#f-search")!;
          box.value = act.search;
          box.dispatchEvent(new Event("input", { bubbles: true }));
        }
        const check = () => {
          const now = performance.now();
          if ("click" in act && control === null && controlShown()) control = now - t0;
          if (shown() && ("search" in act || control !== null)) resolve({ t0, ms: now - t0, control });
          else if (now - t0 > 10_000) reject(new Error("the list did not update within 10 s"));
          else requestAnimationFrame(check);
        };
        requestAnimationFrame(check);
      }),
    { act, want },
  );
}

/**
 * timeOpen does act (a click on a list row, or a key) and resolves when the detail of the request
 * whose trace id is trace shows its first waterfall row.
 */
export async function timeOpen(page: Page, trace: string, event: "click" | "keydown", act: () => Promise<void>): Promise<Timed> {
  await page.evaluate(
    ({ trace, event }) => {
      const w = window as unknown as { __open?: Promise<Timed> };
      w.__open = new Promise((resolve, reject) => {
        addEventListener(
          event,
          (e) => {
            const t0 = e.timeStamp;
            const frame = () => {
              if (document.querySelector('[data-testid="det-trace"]')?.textContent?.startsWith(trace) && document.querySelector('[data-testid="wf-row"]')) resolve({ t0, ms: performance.now() - t0 });
              else if (performance.now() - t0 > 20_000) reject(new Error(`trace ${trace} was not shown within 20 s`));
              else requestAnimationFrame(frame);
            };
            requestAnimationFrame(frame);
          },
          { capture: true, once: true },
        );
      });
    },
    { trace, event },
  );
  await act();
  return page.evaluate(() => (window as unknown as { __open: Promise<Timed> }).__open);
}

/** backToList closes a detail with Esc and waits for the list to focus the request's row again, its keys handled from then on. */
export async function backToList(page: Page, id: string): Promise<void> {
  await expect(page.getByTestId("det-header")).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.locator(`[role="grid"] [data-id="${id}"] .req`)).toBeFocused();
}

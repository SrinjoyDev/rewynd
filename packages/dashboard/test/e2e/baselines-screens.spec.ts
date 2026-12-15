// Screenshots of the prototype's baseline states (screen `load`: load-compare, load-scope-mismatch;
// overlays ov-save, ov-replace and ov-delete; component baseline-picker), in Mocha and Latte at 1280
// and 1024 px, and load-compare at 1600 px too, where the baselines take the grid's second column.
// One core seeded through OTLP with the load buffer (otlp.ts loadMix, 312 flows), a baseline
// "before" saved over the last 100 flows, then traffic that changed (GET /api/users faster, GET
// /api/feed slower, POST /api/exports new), the CLI's own "Nightly run" baseline and a broken.json
// that is no snapshot. Axe runs on every state captured. They are written to SCREENS_DIR as
// <state>-<mocha|latte>-<width>.png; without SCREENS_DIR the spec is skipped.

import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { readFileSync, utimesSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { startCore, type Core } from "./core.ts";
import { flowsIn, http, loadMix, ms, send, type Story } from "./otlp.ts";

const dir = process.env.SCREENS_DIR;
test.skip(!dir, "set SCREENS_DIR to write the screenshots");

const FLOWS = 312;

let core: Core;

test.beforeAll(async () => {
  core = await startCore();
  const mixed = FLOWS - flowsIn(loadMix(0n, 0));
  await send(core.otlp, loadMix((BigInt(Date.now()) - BigInt(FLOWS * 1000) - 60_000n) * 1_000_000n, mixed));
  const cli = (...args: string[]) => {
    const r = core.cli(args, "");
    expect(r.code, r.out).toBe(0);
  };
  cli("stats", "--save", "Nightly run");
  const nightly = join(core.home, "snapshots", "Nightly run.json");
  const snap = JSON.parse(readFileSync(nightly, "utf8")) as Record<string, unknown>;
  snap.saved_at = new Date(Date.now() - 14 * 3600_000).toISOString().replace(/\.\d+Z$/, "Z");
  writeFileSync(nightly, JSON.stringify(snap, null, 2));
  const broken = join(core.home, "snapshots", "broken.json");
  writeFileSync(broken, "this is not a snapshot\n");
  const old = new Date(Date.now() - 3 * 86400_000);
  utimesSync(broken, old, old);
  cli("stats", "--last", "100", "--save", "before");
  await send(core.otlp, changed());
});

test.afterAll(async () => {
  await core?.stop();
});

/**
 * changed is the traffic after the change: 90 flows, so the last 100 hold ten from before. GET
 * /api/users lost its N+1 and is faster, GET /api/feed is slower, and POST /api/exports is new.
 */
function changed(): Story[] {
  const start = BigInt(Date.now()) * 1_000_000n - ms(45_000);
  return Array.from({ length: 90 }, (_, i) => {
    const at = start + ms(i * 500);
    if (i % 9 < 4) return http({ method: "GET", path: "/api/users", route: "/api/users", queries: 1, durMs: 31 + (i % 5), start: at });
    if (i % 9 < 7) return http({ method: "GET", path: "/api/feed", route: "/api/feed", queries: 3, durMs: 118 + (i % 7), start: at });
    return http({ method: "POST", path: "/api/exports", route: "/api/exports", status: i % 18 === 7 ? 500 : 201, durMs: 64, start: at });
  });
}

const themes = [
  ["mocha", "dark"],
  ["latte", "light"],
] as const;
const widths = [
  [1280, 800],
  [1024, 768],
] as const;

async function open(page: Page, theme: string, width: number, height: number, path: string): Promise<void> {
  await page.setViewportSize({ width, height });
  await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
  await page.goto(new URL(path, core.url).href);
  await expect(page.getByTestId("load-tiles")).toBeVisible();
}

async function expectAxeClean(page: Page, what: string): Promise<void> {
  const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  const bad = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
  expect(bad.map((v) => `${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(" ")).join(", ")})`), what).toEqual([]);
}

async function shot(page: Page, state: string, flavour: string, width: number): Promise<void> {
  await page.mouse.move(0, 0);
  await page.waitForTimeout(600);
  await expectAxeClean(page, `${state} ${flavour} ${width}`);
  await page.screenshot({ path: join(dir!, `${state}-${flavour}-${width}.png`) });
}

for (const [flavour, theme] of themes) {
  for (const [width, height] of [...widths, [1600, 1000] as const]) {
    test(`load-compare (${flavour}, ${width}px): compared with “before”, saved over the last 100 flows, the same scope now`, async ({ page }) => {
      await open(page, theme, width, height, "/load?last=100&baseline=before");
      await expect(page.getByTestId("load-compare").locator("h2")).toHaveText("Compared with before");
      await expect(page.getByTestId("load-mismatch")).toHaveCount(0);
      await expect(page.getByTestId("cmp-row").filter({ hasText: "POST /api/exports" }).locator(".chg")).toHaveText("new");
      await shot(page, "load-compare", flavour, width);
    });
  }

  for (const [width, height] of widths) {
    test(`load-scope-mismatch (${flavour}, ${width}px): “before” covers the last 100 flows, the figures the whole buffer`, async ({ page }) => {
      await open(page, theme, width, height, "/load?baseline=before");
      await expect(page.getByTestId("load-mismatch").locator(".banner-text")).toHaveText(
        "Scopes differ: baseline “before” covers the last 100 flows, all services; now: whole buffer, all services. Deltas compare different windows.",
      );
      await shot(page, "load-scope-mismatch", flavour, width);
    });

    test(`load-baselines (${flavour}, ${width}px): the list with the CLI's read-only “Nightly run” and an unreadable broken.json`, async ({ page }) => {
      await open(page, theme, width, height, "/load?last=100&baseline=before");
      const list = page.getByTestId("load-baselines");
      await expect(list.locator(".base-name")).toHaveText(["before.json", "Nightly run.json", "broken.json"]);
      await expect(list.locator(".ro")).toHaveText("read-only");
      await list.scrollIntoViewIfNeeded();
      await shot(page, "load-baselines", flavour, width);
    });

    test(`ov-save (${flavour}, ${width}px): Save baseline… refusing “before v2” inline, nothing written`, async ({ page }) => {
      await open(page, theme, width, height, "/load?last=100");
      await page.getByTestId("load-save-baseline").click();
      await page.locator("#save-name").fill("before v2");
      await page.locator("#save-name").press("Enter");
      await expect(page.getByTestId("save-err")).toHaveText("Spaces are not allowed — use - or _ instead. Nothing was written.");
      await shot(page, "ov-save-refusal", flavour, width);
    });

    test(`ov-replace (${flavour}, ${width}px): saving “before” again asks before replacing it`, async ({ page }) => {
      await open(page, theme, width, height, "/load?last=100");
      await page.getByTestId("load-save-baseline").click();
      await page.locator("#save-name").fill("before");
      await page.locator("#save-name").press("Enter");
      await expect(page.getByTestId("ov-replace").locator("h2")).toHaveText("Replace baseline ‘before’?");
      await shot(page, "ov-replace", flavour, width);
    });

    test(`ov-delete (${flavour}, ${width}px): Delete baseline before asks first, naming the file`, async ({ page }) => {
      await open(page, theme, width, height, "/load?last=100&baseline=before");
      await page.getByRole("button", { name: "Delete baseline before" }).click();
      await expect(page.getByTestId("ov-delete").locator("h2")).toHaveText("Delete baseline ‘before’?");
      await shot(page, "ov-delete", flavour, width);
    });
  }
}

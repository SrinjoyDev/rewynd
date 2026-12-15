// Screenshots of REWYND-020's prototype states, each reached by its real trigger against a real
// core: onboarding-first-run with the Go tab open (a fresh core), onboarding-cleared (after
// `rewynd clear`), requests-disconnected (the core killed while the list is open),
// requests-version-changed (the core restarted as a binary stamped 0.3.1 under a page served by
// 0.3.0, so another build id) and store-error (the database file's bytes replaced with non-database
// bytes). Mocha and Latte at 1280 and 1024 px, written to SCREENS_DIR as
// <state>-<mocha|latte>-<width>.png, each checked with axe first; without SCREENS_DIR the spec is
// skipped.

import { expect, test, type Page } from "@playwright/test";
import { join } from "node:path";
import { buildVersion, startCore, type Core } from "./core.ts";
import { seed } from "./otlp.ts";
import { expectAxeClean, makeUnreadable } from "./states.ts";

const dir = process.env.SCREENS_DIR;
test.skip(!dir, "set SCREENS_DIR to write the screenshots");

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

const themes = [
  ["mocha", "dark"],
  ["latte", "light"],
] as const;
const widths = [
  [1280, 800],
  [1024, 768],
] as const;

async function open(page: Page, theme: string, width: number, height: number): Promise<void> {
  await page.setViewportSize({ width, height });
  await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
  await page.goto(core.url);
}

async function shot(page: Page, state: string, flavour: string, width: number): Promise<void> {
  await page.mouse.move(0, 0);
  await page.waitForTimeout(1000); // the arrival highlights have faded
  await expectAxeClean(page, `${state} (${flavour}, ${width}px)`);
  await page.screenshot({ path: join(dir!, `${state}-${flavour}-${width}.png`) });
}

for (const [flavour, theme] of themes) {
  for (const [width, height] of widths) {
    test(`onboarding-first-run (${flavour}, ${width}px): a fresh core with nothing recorded, the Go tab open`, async ({ page }) => {
      core = await startCore();
      await open(page, theme, width, height);
      await page.getByRole("tab", { name: "Go", exact: true }).click();
      await expect(page.getByRole("tab", { name: "Go", exact: true })).toHaveAttribute("aria-selected", "true");
      await shot(page, "onboarding-first-run", flavour, width);
    });

    test(`onboarding-cleared (${flavour}, ${width}px): rewynd clear run while 312 flows were shown`, async ({ page }) => {
      core = await startCore();
      await seed(core.otlp, 312);
      await open(page, theme, width, height);
      await expect(page.getByTestId("list-count")).toHaveText("312 recorded");
      expect(core.cli(["clear"]).code).toBe(0);
      await expect(page.getByTestId("onb-cleared")).toBeVisible({ timeout: 2000 });
      await shot(page, "onboarding-cleared", flavour, width);
    });

    test(`requests-disconnected (${flavour}, ${width}px): the core killed while the list of 312 flows is open`, async ({ page }) => {
      core = await startCore();
      await seed(core.otlp, 312);
      await open(page, theme, width, height);
      await expect(page.getByTestId("list-count")).toHaveText("312 recorded");
      await page.keyboard.press("j");
      await page.keyboard.press("j");
      await core.kill();
      await expect(page.getByTestId("banner-offline")).toBeVisible({ timeout: 3000 });
      await expect(page.getByTestId("banner-retry")).toHaveText(/^Retrying in \d+s · backoff 2s$/, { timeout: 5000 });
      await shot(page, "requests-disconnected", flavour, width);
    });

    test(`requests-version-changed (${flavour}, ${width}px): the core restarted as 0.3.1, another build id, under a page served by 0.3.0`, async ({ page }) => {
      test.setTimeout(120_000);
      const [old, next] = [buildVersion("0.3.0"), buildVersion("0.3.1")];
      core = await startCore({ bin: old });
      await seed(core.otlp, 312);
      await open(page, theme, width, height);
      await expect(page.getByTestId("list-count")).toHaveText("312 recorded");
      await core.kill();
      await expect(page.getByTestId("banner-offline")).toBeVisible({ timeout: 3000 });
      await core.start(next);
      await expect(page.getByTestId("banner-version")).toContainText("rewynd was updated to 0.3.1", { timeout: 12_000 });
      await shot(page, "requests-version-changed", flavour, width);
    });

    test(`store-error (${flavour}, ${width}px): the database file's bytes replaced with non-database bytes while the list is open`, async ({ page }) => {
      core = await startCore();
      await seed(core.otlp, 312);
      await open(page, theme, width, height);
      await expect(page.getByTestId("list-count")).toHaveText("312 recorded");
      await makeUnreadable(core);
      await expect(page.getByTestId("store-error")).toBeVisible({ timeout: 2000 });
      await shot(page, "store-error", flavour, width);
    });
  }
}

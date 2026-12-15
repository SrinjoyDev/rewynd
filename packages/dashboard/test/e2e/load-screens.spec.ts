// Screenshots of the prototype's load states (screen `load`: load-all, load-billing, load-empty),
// and of requests-endpoint-filter reached from an endpoint row's Requests, in Mocha and Latte at
// 1280 and 1024 px, against a core seeded through OTLP with the load buffer (otlp.ts loadMix, 312
// flows: examples/distributed's gateway → billing checkouts and both services' GET /health). Axe
// runs on every state captured. They are written to SCREENS_DIR as <state>-<mocha|latte>-<width>.png;
// without SCREENS_DIR the spec is skipped.

import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { join } from "node:path";
import { startCore, type Core } from "./core.ts";
import { flowsIn, loadMix, send } from "./otlp.ts";

const dir = process.env.SCREENS_DIR;
test.skip(!dir, "set SCREENS_DIR to write the screenshots");

const FLOWS = 312;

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

async function seeded(): Promise<Core> {
  const c = await startCore();
  const mixed = FLOWS - flowsIn(loadMix(0n, 0));
  await send(c.otlp, loadMix((BigInt(Date.now()) - BigInt(FLOWS * 1000)) * 1_000_000n, mixed));
  return c;
}

async function open(page: Page, theme: string, width: number, height: number, path: string): Promise<void> {
  await page.setViewportSize({ width, height });
  await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
  await page.goto(new URL(path, core.url).href);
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

const healthRow = (page: Page, svc: string) =>
  page.locator('#load-table tbody tr[data-testid="load-row"]').filter({ has: page.locator(".svc-tag", { hasText: new RegExp(`^${svc}$`) }) }).filter({ hasText: "/health" });

for (const [flavour, theme] of themes) {
  for (const [width, height] of widths) {
    test(`load-all (${flavour}, ${width}px): the whole buffer of 312 flows, gateway and billing both in the endpoint table`, async ({ page }) => {
      core = await seeded();
      await open(page, theme, width, height, "/load");
      await expect(page.getByTestId("scope-sum")).toHaveText(`Whole buffer · all services · ${FLOWS} flows`);
      await expect(healthRow(page, "gateway")).toHaveCount(1);
      await expect(healthRow(page, "billing")).toHaveCount(1);
      await shot(page, "load-all", flavour, width);
    });

    test(`load-billing (${flavour}, ${width}px): scoped to the billing entry service`, async ({ page }) => {
      core = await seeded();
      await open(page, theme, width, height, "/load?service=billing");
      await expect(page.getByTestId("scope-sum")).toHaveText(/^Whole buffer · billing · \d+ flows$/);
      await expect(page.getByTestId("load-scope-service")).toHaveText("Entry services: billing");
      await expect(page.locator(".svc-tag")).toHaveCount(0);
      await shot(page, "load-billing", flavour, width);
    });

    test(`load-empty (${flavour}, ${width}px): a fresh core, nothing to measure yet`, async ({ page }) => {
      core = await startCore();
      await open(page, theme, width, height, "/load");
      await expect(page.getByTestId("load-empty")).toBeVisible();
      await expect(page.getByTestId("scope-sum")).toHaveText("Nothing recorded");
      await shot(page, "load-empty", flavour, width);
    });

    test(`requests-endpoint-filter (${flavour}, ${width}px): reached from the load view, billing GET /health's Requests`, async ({ page }) => {
      core = await seeded();
      await open(page, theme, width, height, "/load");
      await healthRow(page, "billing").getByRole("button", { name: /^Requests/ }).click();
      await expect(page).toHaveURL(`${core.url}?method=GET&route=/health&entry_service=billing`);
      await expect(page.getByTestId("endpoint-chip")).toHaveText("EndpointGET /health · billing");
      await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "3");
      await shot(page, "requests-endpoint-filter", flavour, width);
    });
  }
}

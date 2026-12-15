// Screenshots of REWYND-023's states, each reached by its real action against a real core seeded
// with core/cmd/eval-seed and the prototype's requests: the detail's action row on POST /api/orders →
// 500 and once the prune evicted it; the agent menu from a row's button and from the detail's "Copy
// id, command or link…"; the Select and copy fallback after Copy JSON with the clipboard refused;
// the cleared onboarding after Clear all; and the deep links that miss and that are ambiguous.
// Mocha and Latte at 1280 and 1024 px. Each is checked with axe first, then written to SCREENS_DIR
// as <state>-<mocha|latte>-<width>.png, the state named after the prototype's; without SCREENS_DIR
// the spec is skipped.

import { expect, test, type Page } from "@playwright/test";
import { join } from "node:path";
import { evalSeed, startCore, type Core } from "./core.ts";
import { emailJob, feedOk, http, ordersFailed, pay502, send, usersN1, type Story } from "./otlp.ts";
import { expectAxeClean } from "./states.ts";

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

/** The prototype's ids: orders and feed share the prefix 6928a8, which the ambiguous deep link names. */
const ORDERS_ID = "6928a80f1c2b4e0d9a7f3b5c8e1d2a4f";
const FEED_ID = "6928a8e35d104c7b9e2f0a6b1c3d5e7f";

function withId(s: Story, id: string): Story {
  for (const sp of s.spans) sp.traceId = id;
  s.traceId = id;
  return s;
}

type Seeded = { orders: Story; feed: Story };

/** seed records eval-seed's scenarios and the prototype's requests, a second apart, orders newest. */
async function seed(maxRequests?: number): Promise<Seeded> {
  core = await startCore(maxRequests === undefined ? {} : { maxRequests });
  if (maxRequests === undefined) evalSeed(core);
  const t0 = BigInt(Date.now() - 40_000) * 1_000_000n;
  const at = (s: number) => t0 + BigInt(s) * 1_000_000_000n;
  const s: Seeded = { feed: withId(feedOk(at(1)), FEED_ID), orders: withId(ordersFailed(at(5)), ORDERS_ID) };
  for (const x of [s.feed, emailJob(at(2)), pay502(at(3)), usersN1(at(4)), s.orders]) await send(core.otlp, [x]);
  return s;
}

async function setup(page: Page, theme: string, width: number, height: number, deny = false): Promise<void> {
  await page.setViewportSize({ width, height });
  await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
  if (deny) {
    await page.addInitScript(() => {
      const refuse = () => Promise.reject(new DOMException("Write permission denied.", "NotAllowedError"));
      navigator.clipboard.writeText = refuse;
      navigator.clipboard.write = refuse;
    });
  }
}

/** openOrders shows the list, then opens POST /api/orders from it, as a developer does. */
async function openOrders(page: Page): Promise<void> {
  await page.goto(core.url);
  await page.locator(`[role="grid"] [data-id="${ORDERS_ID}"]`).click();
  await expect(page.getByTestId("det-actions")).toBeVisible();
}

async function shot(page: Page, state: string, flavour: string, width: number): Promise<void> {
  await page.mouse.move(0, 0);
  await page.waitForTimeout(600);
  await expectAxeClean(page, `${state} (${flavour}, ${width}px)`);
  await page.screenshot({ path: join(dir!, `${state}-${flavour}-${width}.png`) });
}

for (const [flavour, theme] of themes) {
  for (const [width, height] of widths) {
    const at = `(${flavour}, ${width}px)`;

    test(`detail-orders-500 ${at}: the action row: Copy for agent, Copy id, command or link…, Copy JSON, Download HTML, Copy link`, async ({ page }) => {
      await seed();
      await setup(page, theme, width, height);
      await openOrders(page);
      await expect(page.getByRole("button", { name: "Copy JSON" })).toBeEnabled();
      await shot(page, "detail-orders-500", flavour, width);
    });

    test(`detail-orders-500-evicted ${at}: forced prune evicts the open request: Copy JSON and Download HTML off with the reason`, async ({ page }) => {
      test.setTimeout(90_000);
      await seed(8);
      await setup(page, theme, width, height);
      await openOrders(page);
      for (let i = 0; i < 8; i++) await send(core.otlp, [http({ path: `/api/later/${i}`, durMs: 10 + i })]);
      await expect(page.getByTestId("det-evicted")).toBeVisible({ timeout: 20_000 });
      await expect(page.getByTestId("det-blocked-reason")).toHaveText("This request was evicted from the buffer");
      await shot(page, "detail-orders-500-evicted", flavour, width);
    });

    test(`ov-agent-row ${at}: req-row-agent: Hand to your agent from POST /api/orders's row`, async ({ page }) => {
      await seed();
      await setup(page, theme, width, height);
      await page.goto(core.url);
      const row = page.locator(`[role="grid"] [data-id="${ORDERS_ID}"]`);
      await row.hover();
      await row.getByRole("button", { name: /^Hand .+ to your agent$/ }).click();
      await expect(page.getByTestId("ov-agent")).toBeVisible();
      await shot(page, "ov-agent-row", flavour, width);
    });

    test(`ov-agent-detail ${at}: det-copy-menu: Copy id, command or link… from the detail`, async ({ page }) => {
      await seed();
      await setup(page, theme, width, height);
      await openOrders(page);
      await page.getByRole("button", { name: "Copy id, command or link…" }).click();
      await expect(page.getByTestId("ov-agent")).toBeVisible();
      await shot(page, "ov-agent-detail", flavour, width);
    });

    test(`ov-json ${at}: det-copy-json with the clipboard refused: the JSON selected, to select and copy`, async ({ page }) => {
      await seed();
      await setup(page, theme, width, height, true);
      await openOrders(page);
      await page.getByRole("button", { name: "Copy JSON" }).click();
      await expect(page.getByRole("dialog", { name: "Select and copy" })).toBeVisible();
      await expect(page.getByRole("textbox", { name: "Text to copy" })).toBeFocused();
      await shot(page, "ov-json", flavour, width);
    });

    test(`onboarding-cleared ${at}: req-clear-all: Clear all from the list`, async ({ page }) => {
      await seed();
      await setup(page, theme, width, height);
      await page.goto(core.url);
      await page.getByRole("button", { name: /^Clear all \(\d+\)$/ }).click();
      await expect(page.getByTestId("onb-cleared")).toBeVisible({ timeout: 1000 });
      await shot(page, "onboarding-cleared", flavour, width);
    });

    test(`deeplink-missing ${at}: a link to 0000dead, which the buffer does not hold`, async ({ page }) => {
      await seed();
      await setup(page, theme, width, height);
      await page.goto(`${core.url}requests/0000dead`);
      await expect(page.getByTestId("deeplink-missing")).toBeVisible();
      await shot(page, "deeplink-missing", flavour, width);
    });

    test(`deeplink-ambiguous ${at}: a link to 6928a8, which POST /api/orders and GET /api/feed share`, async ({ page }) => {
      await seed();
      await setup(page, theme, width, height);
      await page.goto(`${core.url}requests/6928a8`);
      await expect(page.getByTestId("dl-pick")).toHaveCount(2);
      await expect(page.getByTestId("dl-pick").first().locator(".d")).not.toBeEmpty();
      await shot(page, "deeplink-ambiguous", flavour, width);
    });
  }
}

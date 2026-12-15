// Screenshots of REWYND-021's prototype states (screen detail), each reached by its real action
// against a real core seeded with core/cmd/eval-seed and examples/distributed's checkout plus the
// prototype's requests: opened from the list, a late OTLP batch, a forced prune, a group expanded,
// billing chosen in the service filter, an orphan batch. Mocha and Latte at 1600, 1280 and 1024 px;
// at 1600 the side list shows, and a selected span's attributes take the third column. Each is
// checked with axe first, then written to SCREENS_DIR as <state>-<mocha|latte>-<width>.png; without
// SCREENS_DIR the spec is skipped.

import { expect, test, type Page } from "@playwright/test";
import { join } from "node:path";
import { evalSeed, startCore, type Core } from "./core.ts";
import { checkoutOrphan, distributed, emailJob, feedOk, http, lateLog, ms, ordersFailed, pay502, post, send, usersN1, type Story } from "./otlp.ts";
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
  [1600, 1000],
  [1280, 800],
  [1024, 768],
] as const;

type Seeded = { orders: Story; users: Story; pay: Story; job: Story; feed: Story; checkout: Story };

/** seed records eval-seed's scenarios, examples/distributed's checkout and the prototype's requests, a second apart. */
async function seed(): Promise<Seeded> {
  evalSeed(core);
  const t0 = BigInt(Date.now() - 40_000) * 1_000_000n;
  const at = (s: number) => t0 + ms(s * 1000);
  const [gw, billing] = distributed({ start: at(6) });
  const s: Seeded = { feed: feedOk(at(1)), job: emailJob(at(2)), pay: pay502(at(3)), users: usersN1(at(4)), orders: ordersFailed(at(5)), checkout: gw };
  for (const x of [s.feed, s.job, s.pay, s.users, s.orders]) await send(core.otlp, [x]);
  await send(core.otlp, [gw, billing]);
  return s;
}

/** open shows the list, then opens a request from it, as a developer does. */
async function open(page: Page, theme: string, width: number, height: number, s: Story): Promise<void> {
  await page.setViewportSize({ width, height });
  await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
  await page.goto(core.url);
  await page.locator(`[role="grid"] [data-id="${s.traceId}"]`).click();
  await expect(page.getByTestId("det-header")).toBeVisible();
  await expect(page.getByTestId("wf").locator('[role="treeitem"]').first()).toBeVisible();
}

/** select opens a span's attributes: at 1600 px only, where they take the third column. */
async function select(page: Page, width: number, label: string | RegExp): Promise<void> {
  if (width < 1600) return;
  await page.getByTestId("wf").locator(".wf-label", { hasText: label }).last().click();
  await expect(page.getByTestId("det-attrs")).toBeVisible();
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

    test(`detail-orders-500 ${at}: open POST /api/orders → 500 from the list: the exception, the failed INSERT with its params`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.orders);
      await select(page, width, "pg.query");
      await shot(page, "detail-orders-500", flavour, width);
    });

    test(`detail-orders-500-evicted ${at}: forced prune: 8 newer requests into an 8-request buffer, and the core's prune evicts the open request`, async ({ page }) => {
      test.setTimeout(90_000);
      core = await startCore({ maxRequests: 8 });
      const s = await seed();
      await open(page, theme, width, height, s.orders);
      for (let i = 0; i < 8; i++) await send(core.otlp, [http({ path: `/api/later/${i}`, durMs: 10 + i })]);
      await expect(page.getByTestId("det-evicted")).toBeVisible({ timeout: 20_000 });
      await shot(page, "detail-orders-500-evicted", flavour, width);
    });

    test(`detail-orders-500-updated ${at}: late batch: a later OTLP log arrives for the open request`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.orders);
      await post(core.otlp, "/v1/logs", lateLog(s.orders, "order rejected: total missing", "ERROR"));
      await expect(page.getByTestId("det-updated")).toHaveText("Updated · 1 new log", { timeout: 2000 });
      await shot(page, "detail-orders-500-updated", flavour, width);
    });

    test(`detail-users-n1 ${at}: open GET /api/users: ten identical queries folded into one ×10 N+1 row`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.users);
      await expect(page.getByTestId("wf-group").locator(".x")).toHaveText("×10");
      await shot(page, "detail-users-n1", flavour, width);
    });

    test(`detail-users-n1-expanded ${at}: expand group: each of the ten executions with its parameter`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.users);
      await page.getByRole("button", { name: "Expand 10 repeated queries" }).click();
      await expect(page.getByTestId("wf").locator(".wf-exec")).toHaveCount(10);
      await select(page, width, "#3");
      await shot(page, "detail-users-n1-expanded", flavour, width);
    });

    test(`detail-pay-502 ${at}: open POST /api/pay → 502: the upstream charge call answered 500`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.pay);
      await select(page, width, /^POST$/);
      await shot(page, "detail-pay-502", flavour, width);
    });

    test(`detail-email-job ${at}: open JOB process email.send, failed with SMTPConnectError`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.job);
      await expect(page.getByTestId("det-status")).toHaveText("fail");
      await shot(page, "detail-email-job", flavour, width);
    });

    test(`detail-checkout-dist ${at}: open POST /api/checkout, one trace across gateway → billing`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.checkout);
      await expect(page.getByTestId("det-services")).toHaveText("gateway → billing");
      await select(page, width, "POST /charge");
      await shot(page, "detail-checkout-dist", flavour, width);
    });

    test(`detail-checkout-dist-billing ${at}: billing: Only billing chosen in the detail's service filter`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.checkout);
      await page.getByLabel("Show one service").selectOption({ label: "Only billing" });
      await shot(page, "detail-checkout-dist-billing", flavour, width);
    });

    test(`detail-checkout-dist-orphan ${at}: orphan batch: billing's spans recorded before gateway's call to billing`, async ({ page }) => {
      core = await startCore();
      await seed();
      const c = checkoutOrphan();
      await send(core.otlp, c.now);
      await open(page, theme, width, height, c.later);
      await expect(page.getByTestId("wf-orphans")).toBeVisible();
      await shot(page, "detail-checkout-dist-orphan", flavour, width);
    });

    test(`detail-feed-ok ${at}: open a healthy GET /api/feed: No problems detected`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.feed);
      await expect(page.getByTestId("prob-clean")).toBeVisible();
      await shot(page, "detail-feed-ok", flavour, width);
    });
  }
}

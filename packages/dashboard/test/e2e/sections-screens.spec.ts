// Screenshots of REWYND-022's prototype states (screen detail), each reached by its real action
// against a real core seeded with core/cmd/eval-seed, examples/distributed's checkout and the
// prototype's requests: opened from the list, a run's executions shown. Mocha and Latte at 1280 and
// 1024 px. Each shot is as tall as the detail, so every section of the state is in it. Each is
// checked with axe first, then written to SCREENS_DIR as <state>-sections-<mocha|latte>-<width>.png;
// without SCREENS_DIR the spec is skipped.

import { expect, test, type Page } from "@playwright/test";
import { join } from "node:path";
import { evalSeed, startCore, type Core } from "./core.ts";
import { checkoutDist, emailJob, feedOk, ms, ordersFailed, ordersLogs, pay502, post, send, usersN1, type Story } from "./otlp.ts";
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

type Seeded = { orders: Story; users: Story; pay: Story; job: Story; checkout: Story };

/** seed records eval-seed's scenarios, examples/distributed's checkout with its 16 KB body, and the prototype's requests with their logs, a second apart. */
async function seed(): Promise<Seeded> {
  evalSeed(core);
  const t0 = BigInt(Date.now() - 40_000) * 1_000_000n;
  const at = (s: number) => t0 + ms(s * 1000);
  const c = checkoutDist(at(6));
  const s: Seeded = { job: emailJob(at(2)), pay: pay502(at(3)), users: usersN1(at(4)), orders: ordersFailed(at(5)), checkout: c.stories[0] };
  for (const x of [feedOk(at(1)), s.job, s.pay, s.users, s.orders]) await send(core.otlp, [x]);
  await send(core.otlp, c.stories);
  await post(core.otlp, "/v1/logs", ordersLogs(s.orders));
  for (const l of c.logs) await post(core.otlp, "/v1/logs", l);
  return s;
}

/** open shows the list, then opens a request from it, as a developer does. */
async function open(page: Page, theme: string, width: number, height: number, s: Story): Promise<void> {
  await page.setViewportSize({ width, height });
  await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
  await page.goto(core.url);
  await page.locator(`[role="grid"] [data-id="${s.traceId}"]`).click();
  await expect(page.getByTestId("det-header")).toBeVisible();
  await expect(page.getByTestId("det-response")).toBeVisible();
}

/** shot grows the window to the detail's full height at the same width, checks it with axe, and writes it. */
async function shot(page: Page, state: string, flavour: string, width: number, height: number): Promise<void> {
  await page.mouse.move(0, 0);
  const full = await page.getByTestId("det-scroll").evaluate((el) => el.scrollHeight - el.clientHeight + window.innerHeight);
  await page.setViewportSize({ width, height: Math.max(height, Math.min(9000, full)) });
  await page.waitForTimeout(600);
  await expectAxeClean(page, `${state} (${flavour}, ${width}px)`);
  await page.screenshot({ path: join(dir!, `${state}-sections-${flavour}-${width}.png`) });
}

for (const [flavour, theme] of themes) {
  for (const [width, height] of widths) {
    const at = `(${flavour}, ${width}px)`;

    test(`detail-orders-500 ${at}: open POST /api/orders → 500 from the list: the exception and its stack, the failed INSERT with its params, the logs, the request's redacted headers and JSON body, the response's headers`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.orders);
      await expect(page.getByTestId("exc")).toBeVisible();
      await expect(page.getByTestId("request-body")).toBeVisible();
      await shot(page, "detail-orders-500", flavour, width, height);
    });

    test(`detail-users-n1-expanded ${at}: open GET /api/users, then Show the 10 executions: each execution in order with its parameter`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.users);
      await page.getByTestId("det-queries").getByRole("button", { name: "Show the 10 executions" }).click();
      await expect(page.getByTestId("q-exec")).toHaveCount(10);
      await shot(page, "detail-users-n1-expanded", flavour, width, height);
    });

    test(`detail-pay-502 ${at}: open POST /api/pay → 502: the charge call upstream failed with 500`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.pay);
      await expect(page.getByTestId("out-row")).toHaveClass(/is-err/);
      await shot(page, "detail-pay-502", flavour, width, height);
    });

    test(`detail-checkout-dist ${at}: open POST /api/checkout (gateway → billing): the 16 KB body the shim cut, shown raw`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.checkout);
      await expect(page.getByTestId("request-trunc")).toBeVisible();
      await shot(page, "detail-checkout-dist", flavour, width, height);
    });

    test(`detail-email-job ${at}: open JOB process email.send: its request and response are Not applicable`, async ({ page }) => {
      core = await startCore();
      const s = await seed();
      await open(page, theme, width, height, s.job);
      await expect(page.getByTestId("request-na")).toBeVisible();
      await shot(page, "detail-email-job", flavour, width, height);
    });
  }
}

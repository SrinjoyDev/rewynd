// Screenshots of the prototype's list states (screen `requests`: requests-live,
// requests-new-arrivals, requests-paused, requests-loading; since REWYND-019 also
// requests-filtered-empty, requests-endpoint-filter, requests-url-notice, the services popover open
// and an invalid threshold) in Mocha and Latte at 1280 and 1024 px, against a core seeded through
// OTLP with the prototype's stories. They are written to SCREENS_DIR as
// <state>-<mocha|latte>-<width>.png; without SCREENS_DIR the spec is skipped.

import { expect, test, type Page } from "@playwright/test";
import { join } from "node:path";
import { startCore, type Core } from "./core.ts";
import { distributed, EXPRESS, http, job, seed, send } from "./otlp.ts";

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

async function open(page: Page, theme: string, width: number, height: number, path = "/"): Promise<void> {
  await page.setViewportSize({ width, height });
  await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
  await page.goto(new URL(path, core.url).href);
}

/** The prototype's 312 flows, with examples/distributed's checkouts and GET /api/users also served by the express example. */
async function seedListing(): Promise<void> {
  await seed(core.otlp, 300);
  const t = BigInt(Date.now() - 60_000) * 1_000_000n;
  await send(core.otlp, [
    ...distributed({ start: t }),
    ...distributed({ start: t + 5_000_000_000n, status: 500, durMs: 412 }),
    ...Array.from({ length: 10 }, (_, i) =>
      http({ service: EXPRESS, method: "GET", path: "/api/users", route: "/api/users", queries: i % 3 === 0 ? 10 : 2, sameQuery: i % 3 === 0, durMs: 30 + i * 9, start: t + BigInt(i) * 3_000_000_000n }),
    ),
  ]);
}

async function shot(page: Page, state: string, flavour: string, width: number): Promise<void> {
  await page.mouse.move(0, 0);
  await page.waitForTimeout(1000); // the arrival highlights have faded
  await page.screenshot({ path: join(dir!, `${state}-${flavour}-${width}.png`) });
}

for (const [flavour, theme] of themes) {
  for (const [width, height] of widths) {
    test(`requests-live (${flavour}, ${width}px): the live list of 312 recorded flows, newest first, with the tape`, async ({ page }) => {
      core = await startCore();
      await seed(core.otlp, 312);
      await open(page, theme, width, height);
      await expect(page.getByTestId("list-count")).toHaveText("312 recorded");
      await send(core.otlp, [http({ method: "POST", path: "/api/orders", route: "/api/orders", status: 500, durMs: 97, queries: 2, exception: { type: "TypeError", message: "x" } })]);
      await expect(page.getByTestId("list-count")).toHaveText("313 recorded");
      await page.keyboard.press("j");
      await page.keyboard.press("j");
      await shot(page, "requests-live", flavour, width);
    });

    test(`requests-new-arrivals (${flavour}, ${width}px): scrolled away, 4 new requests wait behind the indicator`, async ({ page }) => {
      core = await startCore();
      await seed(core.otlp, 312);
      await open(page, theme, width, height);
      await expect(page.getByTestId("list-count")).toHaveText("312 recorded");
      await page.getByTestId("list-main").evaluate((el) => (el.scrollTop = 14 * 32));
      await send(core.otlp, [http({ path: "/api/feed", route: "/api/feed" }), http({ path: "/api/users", route: "/api/users", queries: 10, sameQuery: true }), http({ method: "POST", path: "/api/pay", status: 502 }), job({ queue: "email.send" })]);
      await expect(page.getByTestId("new-pill")).toHaveText("4 new requests ↑");
      await shot(page, "requests-new-arrivals", flavour, width);
    });

    test(`requests-paused (${flavour}, ${width}px): live paused, 7 arrivals counted on the control, the tag reads PAUSED`, async ({ page }) => {
      core = await startCore();
      await seed(core.otlp, 312);
      await open(page, theme, width, height);
      await expect(page.getByTestId("list-count")).toHaveText("312 recorded");
      await page.getByTestId("req-pause").click();
      await send(core.otlp, Array.from({ length: 7 }, (_, i) => http({ path: `/api/users/${i}`, route: "/api/users/:id" })));
      await expect(page.getByTestId("req-pause")).toHaveText("Resume live · 7 new");
      await expect(page.getByTestId("conn-tag")).toHaveText("PAUSED");
      await shot(page, "requests-paused", flavour, width);
    });

    test(`requests-loading (${flavour}, ${width}px): connecting to the core, the first page's skeleton`, async ({ page }) => {
      core = await startCore();
      await seed(core.otlp, 312);
      let release = () => {};
      const held = new Promise<void>((r) => (release = r));
      await page.route("**/api/v1/head", async (route) => {
        await held;
        await route.continue().catch(() => undefined);
      });
      await open(page, theme, width, height);
      await expect(page.getByTestId("skeleton")).toBeVisible();
      await expect(page.getByTestId("conn-tag")).toHaveText("CONNECTING");
      await page.waitForTimeout(300);
      await page.screenshot({ path: join(dir!, `requests-loading-${flavour}-${width}.png`) });
      release();
    });

    test(`requests-filtered-empty (${flavour}, ${width}px): searching "graphql" matches none of 40 recorded flows; Clear filters, never onboarding`, async ({ page }) => {
      core = await startCore();
      await seed(core.otlp, 40);
      await open(page, theme, width, height);
      await expect(page.getByTestId("list-count")).toHaveText("40 recorded");
      await page.getByRole("searchbox", { name: "Search path or request id" }).fill("graphql");
      await expect(page.getByRole("heading", { level: 2 })).toHaveText("No requests match these filters — 40 recorded");
      await shot(page, "requests-filtered-empty", flavour, width);
    });

    test(`requests-endpoint-filter (${flavour}, ${width}px): opened from the load view, GET /api/users in the express example, with its removable chip`, async ({ page }) => {
      core = await startCore();
      await seedListing();
      await open(page, theme, width, height, `/?method=GET&route=/api/users&entry_service=${EXPRESS}`);
      await expect(page.getByTestId("endpoint-chip")).toHaveText(`EndpointGET /api/users · ${EXPRESS}`);
      await expect(page.getByTestId("list-count")).toHaveText("Showing 10 of 312 recorded");
      await shot(page, "requests-endpoint-filter", flavour, width);
    });

    test(`requests-url-notice (${flavour}, ${width}px): /?status=6xx&slow=-5 opens the whole list with a notice naming both parameters`, async ({ page }) => {
      core = await startCore();
      await seed(core.otlp, 312);
      await open(page, theme, width, height, "/?status=6xx&slow=-5");
      await expect(page.getByTestId("url-notice")).toHaveText("Ignored 2 filter parameters in the address: status=6xx, slow=-5. Showing the list without them.");
      await expect(page.getByTestId("list-count")).toHaveText("312 recorded");
      await shot(page, "requests-url-notice", flavour, width);
    });

    test(`requests-services-popover (${flavour}, ${width}px): the services in the buffer with the any-span rule, billing chosen`, async ({ page }) => {
      core = await startCore();
      await seedListing();
      await open(page, theme, width, height);
      await expect(page.getByTestId("list-count")).toHaveText("312 recorded");
      await page.getByTestId("req-filter-service").click();
      await page.getByRole("checkbox", { name: "billing" }).check();
      await expect(page.getByTestId("list-count")).toHaveText("Showing 2 of 312 recorded");
      await shot(page, "requests-services-popover", flavour, width);
    });

    test(`requests-invalid-threshold (${flavour}, ${width}px): Slow ≥ -5 ms is refused at the control, the 5xx results stay`, async ({ page }) => {
      core = await startCore();
      await seed(core.otlp, 312);
      await open(page, theme, width, height);
      await page.getByRole("radio", { name: "5xx", exact: true }).check();
      await expect(page.getByTestId("list-count")).toHaveText(/^Showing \d+ of 312 recorded$/);
      await page.getByRole("textbox", { name: "Slow threshold in milliseconds" }).fill("-5");
      await expect(page.getByTestId("f-slow-err")).toHaveText("Slow threshold must be a whole number of ms from 1 to 600000.");
      await shot(page, "requests-invalid-threshold", flavour, width);
    });
  }
}

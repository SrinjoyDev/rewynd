// REWYND-020 in Chromium against real cores fed through OTLP: the empty buffer's onboarding (its
// stacks, commands, copy controls, listeners from meta and ARIA tabs), the list replacing it on the
// first request and its short form after a clear; a killed core (the banner within 3 s, stale data,
// disabled actions, the 1, 2, 4, 8, 10 s retries, none while hidden) and its return; a core replaced
// by another build (the reload prompt and no data call after); an unreadable database (the store
// error, on any route) and a busy one (never surfaces). axe runs on every state.

import { expect, test, type Page } from "@playwright/test";
import { buildVersion, startCore, type Core } from "./core.ts";
import { http, seed, send } from "./otlp.ts";
import { apiCalls, expectAxeClean, holdWriteLock, makeUnreadable, setVisibility } from "./states.ts";

let core: Core;

test.afterEach(async () => {
  await core?.stop();
});

type Meta = { version: string; db_path: string; ui_url: string; otlp: { http: string; grpc: string | null } };

async function meta(): Promise<Meta> {
  return (await (await fetch(`${core.url}api/v1/meta`)).json()) as Meta;
}

/** open loads the dashboard at path, failing the test on any dialog, and marks the page so a reload would show. */
async function open(page: Page, path = "/", theme?: "dark" | "light"): Promise<void> {
  page.on("dialog", (d) => {
    throw new Error(`a dialog opened: ${d.message()}`);
  });
  if (theme) await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
  await page.goto(new URL(path, core.url).href);
  await page.evaluate(() => ((window as unknown as { __loaded: boolean }).__loaded = true));
}

const notReloaded = (page: Page) => page.evaluate(() => (window as unknown as { __loaded?: boolean }).__loaded === true);
const grid = (page: Page) => page.getByRole("grid", { name: "Recorded requests, newest first" });
const tab = (page: Page, name: string) => page.getByRole("tab", { name, exact: true });
const panel = (page: Page) => page.locator('[role="tabpanel"]:not([hidden])');

/** The commands REQ-070 criterion 1 names for each stack, the Go tab as REWYND-002 left it. */
function commands(otlpHTTP: string): Record<string, string[]> {
  return {
    "Node.js": ["npm i -D @rewynd/cli", "rewynd run npm run dev"],
    Python: ["pip install rewynd", "rewynd-run uvicorn app:app"],
    Go: ["go get github.com/SrinjoyDev/rewynd/sdk/go", "rewynd run go run ."],
    "Any OpenTelemetry language": ["rewynd run -- <command>", "rewynd run -- java -javaagent:opentelemetry-javaagent.jar -jar app.jar", `OTEL_EXPORTER_OTLP_ENDPOINT=http://${otlpHTTP}`],
  };
}

test.describe("the empty buffer's onboarding", () => {
  for (const theme of ["dark", "light"] as const) {
    test(`AC-1, AC-2: a fresh core shows onboarding with four stacks, their commands and copy controls, the listeners from meta, and the Go tab under rewynd run with no warning (${theme === "dark" ? "Mocha" : "Latte"})`, async ({ page }) => {
      core = await startCore();
      const m = await meta();
      await open(page, "/", theme);
      await expect(page.getByRole("heading", { level: 1, name: "Nothing recorded yet." })).toBeVisible();
      await expect(page.getByTestId("onboarding")).toContainText("rewynd records each request and job your backend handles");
      await expect(page.getByTestId("onb-wait")).toHaveText("Waiting for the first request… the list opens by itself, no reload.");

      // The listbar holds the count and the empty tape only; the filters, pause, next error and the header are away.
      await expect(page.getByTestId("list-count")).toHaveText("0 recorded");
      await expect(page.getByRole("img", { name: "Empty tape — waiting for the first request" })).toBeVisible();
      for (const id of ["filter-bar", "req-pause", "req-next-error", "load-older"]) await expect(page.getByTestId(id)).toHaveCount(0);
      await expect(page.locator(".cols")).toHaveCount(0);

      // What the core listens on is meta's, never a hard-coded port.
      const host = new URL(m.ui_url).host;
      await expect(page.getByRole("list", { name: "Core listeners" }).getByRole("listitem")).toHaveText([
        `✓OTLP/HTTP listening on ${m.otlp.http}`,
        `✓OTLP/gRPC listening on ${m.otlp.grpc}`,
        `✓Dashboard on ${host} · nothing leaves this machine`,
      ]);

      const want = commands(m.otlp.http);
      await expect(page.getByRole("tablist", { name: "Your stack" }).getByRole("tab")).toHaveText(Object.keys(want));
      await expect(tab(page, "Node.js")).toHaveAttribute("aria-selected", "true");
      await expectAxeClean(page, "onboarding-first-run");
      for (const [name, cmds] of Object.entries(want)) {
        await tab(page, name).click();
        await expect(tab(page, name)).toHaveAttribute("aria-selected", "true");
        await expect(panel(page)).toHaveCount(1);
        await expect(panel(page)).toHaveAttribute("aria-labelledby", (await tab(page, name).getAttribute("id"))!);
        await expect(panel(page).locator(".cmd code")).toHaveText(cmds);
        for (const cmd of cmds) await expect(panel(page).getByRole("button", { name: `Copy ${cmd}`, exact: true })).toHaveText("Copy");
      }

      // AC-2: Go runs under rewynd run like the others, with rewynd.Start(ctx) at boot and no do-not-wrap warning.
      await tab(page, "Go").click();
      await expect(panel(page).locator(".step-t")).toHaveText(["Add the Go SDK", "Call rewynd.Start(ctx) at boot, then run your app through rewynd"]);
      await expect(panel(page)).not.toContainText(/directly|not under|do not wrap|don't wrap|without rewynd run|warning/i);
      await expect(panel(page).locator(".step-n")).toHaveText("Instrument handlers and queries with the standard OpenTelemetry packages (otelhttp, otelsql).");
      await expectAxeClean(page, "onboarding-first-run, Go tab");
    });
  }

  test("AC-1: arrow keys move between the tabs and wrap, Home and End jump, and moving selects; the selected tab is the one tab stop", async ({ page }) => {
    core = await startCore();
    await open(page);
    await tab(page, "Node.js").focus();
    const steps: [string, string][] = [
      ["ArrowRight", "Python"],
      ["ArrowRight", "Go"],
      ["ArrowRight", "Any OpenTelemetry language"],
      ["ArrowRight", "Node.js"],
      ["ArrowLeft", "Any OpenTelemetry language"],
      ["Home", "Node.js"],
      ["End", "Any OpenTelemetry language"],
      ["ArrowLeft", "Go"],
    ];
    for (const [key, name] of steps) {
      await page.keyboard.press(key);
      await expect(tab(page, name), `${key} selects ${name}`).toBeFocused();
      await expect(tab(page, name)).toHaveAttribute("aria-selected", "true");
      await expect(tab(page, name)).toHaveAttribute("tabindex", "0");
      await expect(page.locator('[role="tab"][tabindex="0"]')).toHaveCount(1);
      await expect(page.locator('[role="tab"][aria-selected="true"]')).toHaveCount(1);
    }
    // Tab leaves the tablist for the panel's first copy control.
    await page.keyboard.press("Tab");
    await expect(page.getByRole("button", { name: "Copy go get github.com/SrinjoyDev/rewynd/sdk/go", exact: true })).toBeFocused();
    // The list's keys stay quiet while the onboarding stands in for it: no filter or pause was set.
    await page.keyboard.press("f");
    await page.keyboard.press("p");
    expect(new URL(page.url()).search).toBe("");
    await expect(page.getByTestId("conn-tag")).toHaveText("LIVE");
  });

  test("AC-1: each copy control copies its command, reads Copied for 2 s and says so in the toast", async ({ page, context }) => {
    core = await startCore();
    await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin: core.url });
    const m = await meta();
    await open(page);
    const copy = page.getByRole("button", { name: "Copy npm i -D @rewynd/cli", exact: true });
    await copy.click();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe("npm i -D @rewynd/cli");
    const copied = page.getByRole("button", { name: "Copied npm i -D @rewynd/cli", exact: true });
    await expect(copied).toHaveText("Copied");
    await expect(page.getByTestId("toast")).toHaveText("Copied ‘npm i -D @rewynd/cli’");
    await expect(copy).toHaveText("Copy", { timeout: 2600 });

    await tab(page, "Any OpenTelemetry language").click();
    const endpoint = `OTEL_EXPORTER_OTLP_ENDPOINT=http://${m.otlp.http}`;
    await page.getByRole("button", { name: `Copy ${endpoint}`, exact: true }).click();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(endpoint);
  });

  // Since REWYND-023 every copy falls back the same way (its AC-3): the one Select and copy dialog.
  test("AC-1: a refused clipboard shows the command selected in the Select and copy dialog, and focus comes back to the control", async ({ page }) => {
    core = await startCore();
    await page.addInitScript(() => {
      navigator.clipboard.writeText = () => Promise.reject(new DOMException("Write permission denied.", "NotAllowedError"));
    });
    await open(page);
    const copy = page.getByRole("button", { name: "Copy rewynd run npm run dev", exact: true });
    await copy.click();
    const dialog = page.getByRole("dialog", { name: "Select and copy" });
    await expect(dialog).toBeVisible();
    const field = dialog.getByRole("textbox", { name: "Text to copy" });
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("rewynd run npm run dev");
    expect(await field.evaluate((el: HTMLTextAreaElement) => [el.selectionStart, el.selectionEnd])).toEqual([0, "rewynd run npm run dev".length]);
    await expectAxeClean(page, "the copy fallback");
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(copy).toBeFocused();
  });

  test("AC-1: a core whose gRPC port was taken says OTLP/gRPC is disabled, with no check mark", async ({ page }) => {
    core = await startCore({ grpcBusy: true });
    const m = await meta();
    expect(m.otlp.grpc).toBeNull();
    await open(page);
    const items = page.getByRole("list", { name: "Core listeners" }).getByRole("listitem");
    await expect(items.nth(1)).toHaveText("OTLP/gRPC is disabled");
    await expect(items.nth(1).locator(".ok-mark")).toHaveCount(0);
    await expect(items.nth(0)).toHaveText(`✓OTLP/HTTP listening on ${m.otlp.http}`);
  });

  test("AC-3: the first request recorded replaces onboarding within 1 s, without a reload", async ({ page }) => {
    core = await startCore();
    await open(page);
    await expect(page.getByTestId("onboarding")).toBeVisible();
    const story = http({ method: "POST", path: "/api/orders", route: "/api/orders", status: 201, durMs: 31 });
    await send(core.otlp, [story]);
    const committed = Date.now();
    await expect(page.locator(`[role="row"][data-id="${story.traceId}"]`)).toBeVisible({ timeout: 1000 });
    test.info().annotations.push({ type: "commit-to-list", description: `${Date.now() - committed} ms` });
    await expect(page.getByTestId("onboarding")).toHaveCount(0);
    await expect(page.getByTestId("list-count")).toHaveText("1 recorded");
    await expect(page.getByTestId("filter-bar")).toBeVisible();
    expect(await notReloaded(page)).toBe(true);
  });

  for (const theme of ["dark", "light"] as const) {
    test(`AC-3: after rewynd clear the short cleared state appears within 2 s, with the full instructions one click away (${theme === "dark" ? "Mocha" : "Latte"})`, async ({ page }) => {
      core = await startCore();
      await seed(core.otlp, 12);
      await open(page, "/", theme);
      await expect(grid(page)).toHaveAttribute("aria-rowcount", "12");
      expect(core.cli(["clear"]).code).toBe(0);
      const cleared = page.getByTestId("onb-cleared");
      await expect(cleared.getByRole("heading", { level: 1 })).toHaveText("Buffer cleared — waiting for the next request", { timeout: 2000 });
      await expect(cleared).toContainText("Every service's recordings were removed. Saved baselines are untouched.");
      await expect(page.getByTestId("onboarding")).toBeHidden();
      const show = page.getByRole("button", { name: "Show setup instructions" });
      await expect(show).toHaveAttribute("aria-expanded", "false");
      await expect(show).toHaveAttribute("aria-controls", "onb-full");
      await expectAxeClean(page, "onboarding-cleared");
      await show.click();
      await expect(page.getByRole("button", { name: "Hide setup instructions" })).toHaveAttribute("aria-expanded", "true");
      await expect(page.getByTestId("onboarding")).toBeVisible();
      await expect(page.getByRole("tablist", { name: "Your stack" })).toBeVisible();
      await expectAxeClean(page, "onboarding-cleared, instructions shown");
      await page.getByRole("button", { name: "Hide setup instructions" }).click();
      await expect(page.getByTestId("onboarding")).toBeHidden();
      // The next request brings the list back by itself.
      await send(core.otlp, [http({ path: "/api/feed" })]);
      await expect(grid(page)).toHaveAttribute("aria-rowcount", "1", { timeout: 1000 });
    });
  }
});

test.describe("a lost connection", () => {
  for (const theme of ["dark", "light"] as const) {
    test(`AC-4: within 3 s of the core being killed, the banner says how to start it, the list stays visible marked stale, and actions that need the core are disabled (${theme === "dark" ? "Mocha" : "Latte"})`, async ({ page }) => {
      core = await startCore();
      await seed(core.otlp, 260);
      await open(page, "/", theme);
      await expect(grid(page)).toHaveAttribute("aria-rowcount", "200");
      await expect(page.getByTestId("load-older")).toBeEnabled();
      await core.kill();
      const killed = Date.now();
      const banner = page.getByRole("alert").filter({ hasText: "rewynd core is not running" });
      await expect(banner).toBeVisible({ timeout: 3000 });
      test.info().annotations.push({ type: "killed-to-banner", description: `${Date.now() - killed} ms` });
      await expect(banner.locator(".banner-text")).toHaveText(
        "rewynd core is not running — start it with rewynd ui or rewynd serve. Showing what was loaded before it stopped; it is marked stale.",
      );
      await expect(banner.getByRole("button", { name: "Copy rewynd ui", exact: true })).toHaveText("Copy rewynd ui");
      await expect(banner.getByTestId("banner-retry")).toHaveText(/^(Retrying in \d+s · backoff (1|2|4|8|10)s|Retrying now…)$/);
      await expect(page.getByTestId("conn-tag")).toHaveText("OFFLINE");
      await expect(page.getByTestId("sb-keys")).toHaveText("stale — reconnecting");

      // The list stays, marked stale: its text desaturated at full contrast, its marks dimmed.
      await expect(grid(page)).toHaveAttribute("aria-rowcount", "200");
      await expect(page.getByTestId("list-main")).toHaveClass(/\bis-stale\b/);
      expect(await page.locator(".ri").first().evaluate((el) => getComputedStyle(el).filter)).toBe("grayscale(1)");
      expect(await page.locator(".ri .mini").first().evaluate((el) => getComputedStyle(el).opacity)).toBe("0.6");
      expect(await page.locator(".ri .req").first().evaluate((el) => getComputedStyle(el).opacity)).toBe("1");
      expect(await banner.evaluate((el) => getComputedStyle(el).filter)).toBe("none");

      // Actions that need the core are disabled with that reason.
      await expect(page.getByTestId("load-older")).toBeDisabled();
      await expect(page.getByTestId("load-older")).toHaveAttribute("title", "The core is not running");
      await expect(page.getByTestId("req-nav-load")).toHaveAttribute("aria-disabled", "true");
      await expect(page.getByTestId("req-nav-load")).toHaveAttribute("title", "The core is not running");
      await page.keyboard.press("Shift+S");
      expect(new URL(page.url()).pathname).toBe("/");
      await expectAxeClean(page, "requests-disconnected");
    });
  }

  test("AC-4: on the load view, Save baseline…, Compare and Delete are disabled with the reason, and the figures keep their values marked stale", async ({ page }) => {
    core = await startCore();
    await seed(core.otlp, 40);
    expect(core.cli(["stats", "--save", "before"]).code).toBe(0);
    const calls = apiCalls(page);
    await open(page, "/load");
    const total = page.getByTestId("tile-flows-v");
    await expect(total).toHaveText("40");
    await expect(page.getByTestId("base-row")).toHaveCount(1);
    await core.kill();
    await expect(page.getByTestId("banner-offline")).toBeVisible({ timeout: 3000 });
    const reason = "The core is not running";
    for (const id of ["load-save-baseline", "load-base", "base-delete"]) {
      await expect(page.getByTestId(id), id).toBeDisabled();
      await expect(page.getByTestId(id), id).toHaveAttribute("title", reason);
    }
    const compare = page.getByRole("button", { name: "before.json" });
    await expect(compare).toBeDisabled();
    await expect(compare).toHaveAttribute("title", reason);
    await expect(total).toHaveText("40");
    await expect(page.getByTestId("load-main")).toHaveClass(/\bis-stale\b/);
    expect(await page.getByTestId("load-tiles").evaluate((el) => getComputedStyle(el).filter)).toBe("grayscale(1)");
    // While offline only head is asked, on the backoff: the figures are not.
    const since = Date.now();
    await page.waitForTimeout(4000);
    expect(calls.filter((c) => c.at >= since && !c.path.startsWith("/api/v1/head"))).toEqual([]);
    await expectAxeClean(page, "the load view while the core is not running");
  });

  test("AC-5: retries wait 1, 2, 4, 8 then 10 s with one request each; a hidden tab sends none, and becoming visible retries at once", async ({ page }) => {
    test.setTimeout(120_000);
    core = await startCore();
    await seed(core.otlp, 20);
    await open(page);
    await expect(grid(page)).toHaveAttribute("aria-rowcount", "20");
    const calls = apiCalls(page);
    await core.kill();
    const offline = page.getByTestId("banner-offline");
    await expect(offline).toBeVisible({ timeout: 3000 });
    const from = Date.now();
    await expect(offline.getByTestId("banner-retry")).toHaveText(/backoff 8s$/, { timeout: 20_000 });
    await page.waitForTimeout(Math.max(0, from + 27_500 - Date.now()));
    const heads = calls.filter((c) => c.path === "/api/v1/head").map((c) => c.at);
    const failing = heads.filter((at) => at >= from - 1500);
    const gaps = failing.slice(1).map((at, i) => at - failing[i]!);
    test.info().annotations.push({ type: "retry-gaps-ms", description: gaps.join(", ") });
    // Before the second miss, the usual 500 ms pace; from the poll that went offline: 1, 2, 4, 8,
    // then 10 s, one head request each.
    const offlineAt = gaps.findIndex((g) => g > 800);
    expect(offlineAt, `gaps ${gaps.join(", ")}`).toBeGreaterThanOrEqual(0);
    for (const g of gaps.slice(0, offlineAt)) expect(Math.abs(g - 500), `gaps ${gaps.join(", ")}`).toBeLessThan(250);
    const backoff = gaps.slice(offlineAt);
    const want = [1000, 2000, 4000, 8000, 10_000];
    expect(backoff.length, `gaps ${gaps.join(", ")}`).toBeGreaterThanOrEqual(want.length);
    want.forEach((w, i) => expect(Math.abs(backoff[i]! - w), `backoff step ${i}: ${backoff[i]} ms, want ${w}`).toBeLessThan(400));
    expect(calls.filter((c) => c.at >= from && c.path !== "/api/v1/head")).toEqual([]);

    // Hidden: nothing, however long; visible: one retry at once.
    await setVisibility(page, "hidden");
    const hidden = Date.now();
    await page.waitForTimeout(12_000);
    expect(calls.filter((c) => c.at > hidden + 50).map((c) => c.path)).toEqual([]);
    const shown = Date.now();
    await setVisibility(page, "visible");
    await expect.poll(() => calls.filter((c) => c.at >= shown && c.path === "/api/v1/head").length, { timeout: 1000 }).toBe(1);
    expect(calls.find((c) => c.at >= shown)!.at - shown).toBeLessThan(300);
  });

  test("AC-5: when the same build comes back the banner goes, the list refreshes, and new requests arrive without a reload", async ({ page }) => {
    test.setTimeout(60_000);
    core = await startCore();
    await seed(core.otlp, 30);
    await open(page);
    await expect(grid(page)).toHaveAttribute("aria-rowcount", "30");
    await core.kill();
    await expect(page.getByTestId("banner-offline")).toBeVisible({ timeout: 3000 });
    // While the core is down another client clears the buffer: only a refresh can show it.
    expect(core.cli(["clear"]).code).toBe(0);
    const calls = apiCalls(page);
    const restarted = Date.now();
    await core.start();
    await expect(page.getByTestId("banner-offline")).toHaveCount(0, { timeout: 12_000 });
    test.info().annotations.push({ type: "restart-to-live", description: `${Date.now() - restarted} ms` });
    await expect(page.getByTestId("conn-tag")).toHaveText("LIVE");
    await expect(page.getByTestId("onb-cleared")).toBeVisible({ timeout: 2000 });
    await expect(page.getByTestId("list-main")).not.toHaveClass(/\bis-stale\b/);
    const story = http({ method: "GET", path: "/api/back", route: "/api/back" });
    await send(core.otlp, [story]);
    await expect(page.locator(`[role="row"][data-id="${story.traceId}"]`)).toBeVisible({ timeout: 1000 });
    expect(calls.some((c) => c.path.startsWith("/api/v1/requests"))).toBe(true);
    expect(await notReloaded(page)).toBe(true);
  });

  test("AC-5: when the same build comes back the first page is fetched again, the rows lose their stale marking", async ({ page }) => {
    test.setTimeout(60_000);
    core = await startCore();
    await seed(core.otlp, 30);
    await open(page);
    await expect(grid(page)).toHaveAttribute("aria-rowcount", "30");
    await core.kill();
    await expect(page.getByTestId("banner-offline")).toBeVisible({ timeout: 3000 });
    const calls = apiCalls(page);
    await core.start();
    await expect(page.getByTestId("conn-tag")).toHaveText("LIVE", { timeout: 12_000 });
    await expect.poll(() => calls.filter((c) => /^\/api\/v1\/requests\?limit=200$/.test(c.path)).length, { timeout: 2000 }).toBe(1);
    await expect(grid(page)).toHaveAttribute("aria-rowcount", "30");
    await expect(page.getByTestId("list-main")).not.toHaveClass(/\bis-stale\b/);
    await expect(page.getByTestId("req-nav-load")).not.toHaveAttribute("aria-disabled", "true");
    expect(await notReloaded(page)).toBe(true);
  });
});

test.describe("a core replaced by another build", () => {
  for (const theme of ["dark", "light"] as const) {
    test(`AC-6: the tab shows 'rewynd was updated to <version> — reload', keeps the stale data, stops calling the data API and shows no raw error; Reload loads the new version (${theme === "dark" ? "Mocha" : "Latte"})`, async ({ page }) => {
      test.setTimeout(90_000);
      const next = buildVersion("0.3.1-e2e");
      core = await startCore();
      const before = await meta();
      await seed(core.otlp, 25);
      await open(page, "/", theme);
      await expect(grid(page)).toHaveAttribute("aria-rowcount", "25");
      const calls = apiCalls(page);
      await core.kill();
      await expect(page.getByTestId("banner-offline")).toBeVisible({ timeout: 3000 });
      await core.start(next);
      const banner = page.getByRole("alert").filter({ hasText: "rewynd was updated" });
      await expect(banner).toBeVisible({ timeout: 12_000 });
      const shown = Date.now();
      await expect(banner.locator(".banner-text")).toHaveText(
        `rewynd was updated to 0.3.1-e2e — reload to use the new version. The list below is from ${before.version} and is not refreshing.`,
      );
      await expect(banner.getByRole("button", { name: "Reload" })).toBeVisible();
      await expect(page.getByTestId("banner-offline")).toHaveCount(0);
      await expect(page.getByTestId("conn-tag")).toHaveText("STALE");
      expect(calls.filter((c) => c.path === "/api/v1/meta").length, "meta is read once for the new version").toBe(1);
      await expect(grid(page)).toHaveAttribute("aria-rowcount", "25");
      await expect(page.getByTestId("list-main")).toHaveClass(/\bis-stale\b/);
      await expectAxeClean(page, "requests-version-changed");

      // No data call after: not on a timer, not on a filter change, not on a new export.
      await send(core.otlp, [http({ path: "/api/after-the-update" })]);
      await page.getByRole("radio", { name: "5xx", exact: true }).check();
      await page.getByRole("searchbox", { name: "Search path or request id" }).fill("orders");
      await page.waitForTimeout(5000);
      expect(calls.filter((c) => c.at > shown).map((c) => c.path)).toEqual([]);
      await expect(page.locator("body")).not.toContainText(/ApiError|DecodeError|expected |answered \d{3}|fetch failed|urn:rewynd/);

      await banner.getByRole("button", { name: "Reload" }).click();
      await expect(page.getByTestId("sb-version")).toHaveText("rewynd 0.3.1-e2e");
      await expect(page.getByTestId("conn-tag")).toHaveText("LIVE");
      await expect(page.getByTestId("banner-version")).toHaveCount(0);
      expect(await notReloaded(page)).toBe(false);
    });
  }
});

test.describe("the store", () => {
  for (const theme of ["dark", "light"] as const) {
    test(`AC-7: an unreadable database shows 'rewynd cannot read its database' with the path and the error, Retry and Copy rewynd status, never an empty buffer (${theme === "dark" ? "Mocha" : "Latte"})`, async ({ page, context }) => {
      core = await startCore();
      await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin: core.url });
      const m = await meta();
      await seed(core.otlp, 10);
      await open(page, "/", theme);
      await expect(grid(page)).toHaveAttribute("aria-rowcount", "10");
      const calls = apiCalls(page);
      await makeUnreadable(core);
      const card = page.getByRole("alert").filter({ hasText: "rewynd cannot read its database" });
      await expect(card).toBeVisible({ timeout: 2000 });
      await expect(card.getByRole("heading", { level: 1 })).toHaveText("rewynd cannot read its database");
      await expect(card.getByTestId("store-error-path")).toHaveText(`at ${m.db_path}`);
      await expect(card.getByTestId("store-error-detail")).toHaveText("error file is not a database (26)");
      await expect(card).toContainText("This is not an empty buffer — the core is running but cannot read what it recorded.");
      await expect(card).toContainText("rewynd status shows the path the core resolved, including REWYND_DB and REWYND_HOME overrides.");
      // Never an empty buffer, never the list: the toolbar is empty and the view is away.
      await expect(page.getByTestId("onboarding")).toHaveCount(0);
      await expect(page.getByTestId("onb-cleared")).toHaveCount(0);
      await expect(grid(page)).toHaveCount(0);
      await expect(page.getByTestId("listbar")).toHaveCount(0);
      await expect(page.getByTestId("filter-bar")).toHaveCount(0);
      await expect(page.getByTestId("conn-tag")).toHaveText("STORE ERROR");
      await expect(page.getByTestId("reel-value")).toHaveText("— / 1000");
      await expect(page.getByTestId("req-nav-load")).toHaveAttribute("aria-disabled", "true");
      await expect(page.getByTestId("req-nav-load")).toHaveAttribute("title", "rewynd cannot read its database");
      await expectAxeClean(page, "store-error");

      // Retry polls head at once; still failing, the card stays with the error the core gives now.
      await page.waitForTimeout(200);
      const pressed = Date.now();
      await card.getByRole("button", { name: "Retry" }).click();
      await expect.poll(() => calls.some((c) => c.path === "/api/v1/head" && c.at >= pressed && c.at - pressed < 300)).toBe(true);
      await expect(card.getByTestId("store-error-detail")).toHaveText("error file is not a database (26)");

      await card.getByRole("button", { name: "Copy rewynd status", exact: true }).click();
      expect(await page.evaluate(() => navigator.clipboard.readText())).toBe("rewynd status");
      await expect(card.getByRole("button", { name: "Copied rewynd status", exact: true })).toHaveText("Copied");
    });
  }

  test("AC-7: the store error stands in for any route: the load view too", async ({ page }) => {
    core = await startCore();
    const m = await meta();
    await seed(core.otlp, 10);
    await open(page, "/load");
    await expect(page.getByTestId("tile-flows-v")).toHaveText("10");
    await makeUnreadable(core);
    const card = page.getByTestId("store-error");
    await expect(card).toBeVisible({ timeout: 2000 });
    await expect(card.getByTestId("store-error-path")).toHaveText(`at ${m.db_path}`);
    await expect(page.getByTestId("load-main")).toHaveCount(0);
    await expect(page.getByTestId("load-scope")).toHaveCount(0);
    expect(new URL(page.url()).pathname).toBe("/load");
  });

  test("AC-7: a busy database, held by another writer within the 5 s busy timeout, never reaches the page", async ({ page }) => {
    core = await startCore();
    await seed(core.otlp, 10);
    await open(page);
    await expect(grid(page)).toHaveAttribute("aria-rowcount", "10");
    const states = new Set<string>();
    const story = http({ method: "POST", path: "/api/while-busy", route: "/api/while-busy" });
    let sent: Promise<void> = Promise.resolve();
    let committed = false;
    await holdWriteLock(core, 3000, async () => {
      // The export waits for the lock within the core's busy timeout, and commits once it is released.
      sent = send(core.otlp, [story]).then(() => void (committed = true));
      const until = Date.now() + 3000;
      while (Date.now() < until) {
        states.add((await page.getByTestId("conn-tag").textContent()) ?? "");
        await expect(page.getByTestId("store-error")).toHaveCount(0);
        await expect(page.getByTestId("banner-offline")).toHaveCount(0);
        await page.waitForTimeout(100);
      }
      expect(committed, "the export waits while the lock is held").toBe(false);
    });
    await sent;
    expect([...states]).toEqual(["LIVE"]);
    await expect(page.locator(`[role="row"][data-id="${story.traceId}"]`)).toBeVisible({ timeout: 2000 });
  });
});

// REWYND-023 in the browser, against real cores fed through OTLP and compared with the real CLI on
// the same database: Clear all and Shift C (AC-1), Download HTML (AC-2), Copy JSON and the one
// clipboard fallback (AC-3), the agent menu from a row, a detail and a, with a short id another
// request has come to share (AC-4), deep links that resolve, miss and are ambiguous (AC-5), and the
// server actions off with their reason while the request is evicted or the core is down, the others
// still working (AC-6). axe runs on every state reached.

import { expect, test, type BrowserContext, type Page, type Request } from "@playwright/test";
import { existsSync, readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";
import { startCore, type Core } from "./core.ts";
import { emailJob, feedOk, http, ordersFailed, send, usersN1, type Story } from "./otlp.ts";
import { expectAxeClean } from "./states.ts";

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

const short = (s: Story) => s.traceId.slice(0, 8);
const allowClipboard = (context: BrowserContext) => context.grantPermissions(["clipboard-read", "clipboard-write"], { origin: core.url });
const clipboard = (page: Page) => page.evaluate(() => navigator.clipboard.readText());
const rowOf = (page: Page, s: Story) => page.locator(`[role="grid"] [data-id="${s.traceId}"]`);
const live = (page: Page) => page.getByTestId("live-region");
const toast = (page: Page) => page.getByTestId("toast");
const lsJSON = () => JSON.parse(core.cli(["ls", "--json"]).stdout) as { id: string }[] | null;

/** uiURL is the dashboard address the core reports (meta ui_url); the token is never read. */
async function uiURL(): Promise<string> {
  const m = (await (await fetch(`${core.url}api/v1/meta`)).json()) as { ui_url: string };
  return m.ui_url;
}

/** deny makes the clipboard refuse every write, as a denied permission does. */
async function deny(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const refuse = () => Promise.reject(new DOMException("Write permission denied.", "NotAllowedError"));
    navigator.clipboard.writeText = refuse;
    navigator.clipboard.write = refuse;
  });
}

/** seeded starts a core holding feed, the job, users and orders (newest), a second apart. */
async function seeded(maxRequests?: number): Promise<{ feed: Story; job: Story; users: Story; orders: Story }> {
  core = await startCore(maxRequests === undefined ? {} : { maxRequests });
  const t0 = BigInt(Date.now() - 20_000) * 1_000_000n;
  const at = (s: number) => t0 + BigInt(s) * 1_000_000_000n;
  const s = { feed: feedOk(at(1)), job: emailJob(at(2)), users: usersN1(at(3)), orders: ordersFailed(at(4)) };
  for (const x of [s.feed, s.job, s.users, s.orders]) await send(core.otlp, [x]);
  return s;
}

async function openList(page: Page, rows: number): Promise<void> {
  await page.goto(core.url);
  await expect(page.locator('[role="grid"] [role="row"]')).toHaveCount(rows);
}

async function openDetail(page: Page, s: Story): Promise<void> {
  await page.goto(`${core.url}requests/${short(s)}`);
  await expect(page.getByTestId("det-header")).toBeVisible();
}

test.describe("AC-1: Clear all", () => {
  test("AC-1: Clear all (N) sends one guarded POST with no confirmation, reads Clearing… while pending, shows the cleared onboarding within 1 s, empties `rewynd ls`, and keeps saved baselines", async ({ page }) => {
    const s = await seeded();
    expect(core.cli(["stats", "--save", "before"]).code).toBe(0);
    const snapshot = readFileSync(`${core.home}/snapshots/before.json`);
    page.on("dialog", (d) => {
      throw new Error(`a ${d.type()} dialog asked: ${d.message()}`);
    });
    await openList(page, 4);
    const clear = page.getByRole("button", { name: "Clear all (4)" });
    await expect(clear).toHaveAccessibleDescription("Clears recordings from every service, not only the filtered view. Shortcut Shift+C.");
    // Even with a service filter on, it reads Clear all and clears every service.
    await page.goto(`${core.url}?service=api`);
    await expect(clear).toBeVisible();
    await expectAxeClean(page, "the list with Clear all");

    const posts: Request[] = [];
    page.on("request", (r) => r.url().endsWith("/api/v1/clear") && posts.push(r));
    let release!: () => void;
    const held = new Promise<void>((r) => (release = r));
    await page.route("**/api/v1/clear", async (route) => {
      await held;
      await route.continue();
    });
    await clear.click();
    const pending = page.getByRole("button", { name: "Clearing…" });
    await expect(pending).toBeDisabled();
    expect(lsJSON()?.length).toBe(4); // nothing cleared until the POST lands
    const answered = page.waitForResponse((r) => r.url().endsWith("/api/v1/clear"));
    release();
    expect((await answered).status()).toBe(200);
    await expect(page.getByTestId("onb-cleared")).toBeVisible({ timeout: 1000 });
    await expect(page.getByTestId("onb-cleared")).toContainText("Buffer cleared — waiting for the next request");
    await expect(live(page)).toHaveText("Cleared 4 requests from every service.");
    await expect(page.locator("dialog[open]")).toHaveCount(0);

    expect(posts).toHaveLength(1);
    const p = posts[0]!;
    expect(p.method()).toBe("POST");
    expect(p.postData()).toBe("{}");
    const headers = await p.allHeaders();
    expect(headers["content-type"]).toBe("application/json");
    expect(headers["x-rewynd-token"]).toMatch(/^[0-9a-f]{64}$/);
    expect(headers["origin"]).toBe(core.url.replace(/\/$/, ""));
    expect(lsJSON()).toBeNull();
    expect(readFileSync(`${core.home}/snapshots/before.json`)).toEqual(snapshot);
    expect(core.cli(["stats", "--baseline", "before"]).code).toBe(0);
    void s;
    await expectAxeClean(page, "onboarding-cleared after Clear all");
  });

  test("AC-1: Shift C clears all from the list's keyboard; c and C alone do nothing", async ({ page }) => {
    await seeded();
    await openList(page, 4);
    const posts: string[] = [];
    page.on("request", (r) => r.url().endsWith("/api/v1/clear") && posts.push(r.method()));
    await page.keyboard.press("j");
    await page.keyboard.press("c");
    await page.keyboard.press("CapsLock");
    await page.keyboard.press("C");
    await page.keyboard.press("CapsLock");
    await page.waitForTimeout(300);
    expect(posts).toEqual([]);
    await page.keyboard.press("Shift+C");
    await expect(page.getByTestId("onb-cleared")).toBeVisible({ timeout: 2000 });
    expect(posts).toEqual(["POST"]);
    expect(lsJSON()).toBeNull();
  });

  test("AC-1: a POST the core refuses, or one that never arrives, leaves the list as it was, with the reason beside the control", async ({ page }) => {
    await seeded();
    await openList(page, 4);
    // Sent without its token, the core's own guard refuses the clear.
    await page.route("**/api/v1/clear", async (route) => {
      const { ["x-rewynd-token"]: _token, ...rest } = await route.request().allHeaders();
      await route.continue({ headers: rest });
    });
    await page.getByRole("button", { name: "Clear all (4)" }).click();
    const err = page.getByTestId("clear-err");
    await expect(err).toHaveText("Not cleared: a state-changing request needs the dashboard's origin and token.");
    await expect(err).toHaveAttribute("role", "alert");
    await expect(page.locator('[role="grid"] [role="row"]')).toHaveCount(4);
    await expect(page.getByTestId("onb-cleared")).toHaveCount(0);
    expect(lsJSON()?.length).toBe(4);
    await expectAxeClean(page, "a refused clear");

    await page.unroute("**/api/v1/clear");
    await page.route("**/api/v1/clear", (route) => route.abort("connectionrefused"));
    await page.getByRole("button", { name: "Clear all (4)" }).click();
    await expect(err).toHaveText("Not cleared: the core did not answer.");
    await expect(page.locator('[role="grid"] [role="row"]')).toHaveCount(4);
    expect(lsJSON()?.length).toBe(4);
  });

  test("AC-1: while the core is not running Clear all is disabled with the reason, and Shift C sends nothing and says why", async ({ page }) => {
    await seeded();
    await openList(page, 4);
    await core.kill();
    await expect(page.getByTestId("banner-offline")).toBeVisible({ timeout: 5000 });
    const clear = page.getByTestId("req-clear-all");
    await expect(clear).toBeDisabled();
    await expect(clear).toHaveAttribute("title", "The core is not running");
    const posts: string[] = [];
    page.on("request", (r) => r.url().endsWith("/api/v1/clear") && posts.push(r.method()));
    await page.locator('[role="grid"] .req').first().focus();
    await page.keyboard.press("Shift+C");
    await expect(live(page)).toHaveText("The core is not running");
    expect(posts).toEqual([]);
    await core.start();
    await expect(clear).toBeEnabled({ timeout: 15_000 });
    expect(lsJSON()?.length).toBe(4);
  });
});

test.describe("AC-2: Download HTML", () => {
  test("AC-2: saves rewynd-<short id>.html whose bytes equal `rewynd export <id> -o`, carries the review note, and opened offline makes no request", async ({ page, context }, info) => {
    const s = await seeded();
    await openDetail(page, s.orders);
    const button = page.getByRole("button", { name: "Download HTML" });
    await expect(button).toHaveAccessibleDescription("Exports contain recorded headers, bodies and SQL after redaction — review before sharing.");
    const [download] = await Promise.all([page.waitForEvent("download"), button.click()]);
    const control = page.getByTestId("det-download");
    await expect(control).toHaveText("Downloaded");
    await expect(toast(page)).toHaveText(`Downloaded rewynd-${short(s.orders)}.html`);
    expect(download.suggestedFilename()).toBe(`rewynd-${short(s.orders)}.html`);
    const saved = info.outputPath(download.suggestedFilename());
    await download.saveAs(saved);
    await expect(control).toHaveText("Download HTML", { timeout: 2600 });

    const cli = info.outputPath("cli-export.html");
    expect(core.cli(["export", short(s.orders), "-o", cli]).code).toBe(0);
    expect(existsSync(cli)).toBe(true);
    expect(readFileSync(saved).equals(readFileSync(cli))).toBe(true);
    expect(readFileSync(saved).length).toBeGreaterThan(1000);

    // Opened from disk with the network off, the export asks for nothing.
    await context.setOffline(true);
    const viewer = await context.newPage();
    const asked: string[] = [];
    viewer.on("request", (r) => asked.push(r.url()));
    const fileURL = pathToFileURL(saved).href;
    await viewer.goto(fileURL);
    await viewer.waitForLoadState("load");
    await viewer.waitForTimeout(500);
    expect(asked.filter((u) => u !== fileURL)).toEqual([]);
    await expect(viewer.locator("body")).toContainText("/api/orders");
    await viewer.close();
    await context.setOffline(false);
  });

  test("AC-2: an export the core no longer has says why in the toast, and the page stays where it is", async ({ page }) => {
    const s = await seeded();
    await openDetail(page, s.orders);
    // The core clears between the page's last head and the click (another client's clear).
    await page.route("**/api/v1/requests/*/export", async (route) => {
      core.cli(["clear"]);
      await route.continue();
    });
    await page.getByRole("button", { name: "Download HTML" }).click();
    await expect(toast(page)).toHaveText(`Not downloaded: no request ${s.orders.traceId} in the buffer; it may have been cleared or evicted.`);
    await expect(toast(page)).toHaveClass(/is-err/);
    expect(page.url()).toBe(`${core.url}requests/${short(s.orders)}`);
  });
});

test.describe("AC-3: Copy JSON and the clipboard fallback", () => {
  test("AC-3: Copy JSON puts exactly what `rewynd show <id> --json` prints on the clipboard: two-space indent, schema_version 1", async ({ page, context }) => {
    const s = await seeded();
    await allowClipboard(context);
    await openDetail(page, s.orders);
    const button = page.getByRole("button", { name: "Copy JSON" });
    const fetched = page.waitForResponse((r) => r.url().endsWith(`/api/v1/requests/${s.orders.traceId}?format=cli`));
    await button.click();
    expect((await fetched).status()).toBe(200);
    await expect(page.getByRole("button", { name: "Copied JSON" })).toHaveText("Copied JSON");
    await expect(toast(page)).toHaveText("Copied JSON");
    const want = core.cli(["show", short(s.orders), "--json"]).stdout;
    const got = await clipboard(page);
    expect(got).toBe(want);
    expect(got.split("\n")[1]).toMatch(/^ {2}"/);
    expect((JSON.parse(got) as { schema_version: number }).schema_version).toBe(1);
    await expect(button).toHaveText("Copy JSON", { timeout: 2600 });
  });

  test("AC-3: with ClipboardItem refused, Copy JSON still copies the same bytes once they arrive", async ({ page, context }) => {
    const s = await seeded();
    await allowClipboard(context);
    await page.addInitScript(() => {
      navigator.clipboard.write = () => Promise.reject(new DOMException("Write permission denied.", "NotAllowedError"));
    });
    await openDetail(page, s.orders);
    await page.getByRole("button", { name: "Copy JSON" }).click();
    await expect(toast(page)).toHaveText("Copied JSON");
    expect(await clipboard(page)).toBe(core.cli(["show", short(s.orders), "--json"]).stdout);
  });

  test("AC-3: when the clipboard is refused, the JSON is shown selected in a text area with Select and copy, and focus comes back to Copy JSON", async ({ page }) => {
    const s = await seeded();
    await deny(page);
    await openDetail(page, s.orders);
    const button = page.getByRole("button", { name: "Copy JSON" });
    await button.click();
    const dialog = page.getByRole("dialog", { name: "Select and copy" });
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText("The browser did not allow clipboard access. The text is selected — press Ctrl/⌘ C.");
    const area = dialog.getByRole("textbox", { name: "Text to copy" });
    await expect(area).toBeFocused();
    const want = core.cli(["show", short(s.orders), "--json"]).stdout;
    expect(await area.inputValue()).toBe(want);
    expect(await area.evaluate((el: HTMLTextAreaElement) => [el.selectionStart, el.selectionEnd, el.readOnly, el.rows])).toEqual([0, want.length, true, 16]);
    await expectAxeClean(page, "ov-json");
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(button).toBeFocused();
  });

  test("AC-3: every other copy falls back the same way: Copy for agent, Copy link, and the agent menu's copies, also with no Clipboard API at all", async ({ page }) => {
    const s = await seeded();
    await page.addInitScript(() => Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true }));
    await openDetail(page, s.orders);
    const dialog = page.getByRole("dialog", { name: "Select and copy" });
    const area = dialog.getByRole("textbox", { name: "Text to copy" });
    const base = await uiURL();

    await page.getByRole("button", { name: "Copy for agent" }).click();
    await expect(area).toHaveValue(new RegExp(`^Use rewynd to debug request ${short(s.orders)} \\(POST /api/orders → 500\\)\\.`));
    await page.keyboard.press("Escape");

    await page.getByRole("button", { name: /^Copy link / }).click();
    await expect(area).toHaveValue(`${base}requests/${short(s.orders)}`);
    await page.keyboard.press("Escape");

    await page.getByRole("button", { name: "Copy id, command or link…" }).click();
    const menu = page.getByRole("dialog", { name: `Hand ${short(s.orders)} to your agent` });
    await menu.getByRole("button", { name: `Copy rewynd show ${short(s.orders)} --json` }).click();
    await expect(area).toHaveValue(`rewynd show ${short(s.orders)} --json`);
    await expect(area).toBeFocused();
    await expectAxeClean(page, "ov-json over the agent menu");
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(menu).toBeVisible();
    await expect(menu.getByRole("button", { name: `Copy rewynd show ${short(s.orders)} --json` })).toBeFocused();
  });
});

test.describe("AC-4: hand a request to an agent", () => {
  test("AC-4: from a row, the menu copies the short id, the full id, runnable show/diagnose/export commands, the prompt and the link, each confirmed with Copied", async ({ page, context }, info) => {
    const s = await seeded();
    await allowClipboard(context);
    await openList(page, 4);
    const row = rowOf(page, s.orders);
    await row.hover();
    const opener = row.getByRole("button", { name: `Hand ${short(s.orders)} to your agent` });
    await opener.click();
    const id = short(s.orders);
    const menu = page.getByRole("dialog", { name: `Hand ${id} to your agent` });
    await expect(menu).toBeVisible();
    await expect(page).toHaveURL(core.url); // the row's own click did not open the detail
    await expect(menu.getByTestId("ag-sum")).toHaveText(/^POST \/api\/orders → 500 · api · \d+s ago$/);
    const prompt = `Use rewynd to debug request ${id} (POST /api/orders → 500). Call the rewynd MCP tool diagnose with id "${id}", then get_request for the full trace.`;
    await expect(menu.getByTestId("ag-prompt")).toHaveText(prompt);
    const link = `${await uiURL()}requests/${id}`;
    const want: [string, string, string, string][] = [
      ["short", "Short id", id, "Copy id"],
      ["full", "Full id", s.orders.traceId, "Copy full id"],
      ["show", "Show", `rewynd show ${id} --json`, "Copy"],
      ["diagnose", "Diagnose", `rewynd diagnose ${id} --json`, "Copy"],
      ["export", "Export", `rewynd export ${id} -o rewynd-${id}.html`, "Copy"],
      ["link", "Link", link, "Copy link"],
    ];
    await expect(menu.locator(".ag-list li")).toHaveCount(want.length);
    for (const [key, label, text, button] of want) {
      const li = menu.getByTestId(`ag-${key}`);
      await expect(li.locator(".ag-k")).toHaveText(label);
      await expect(li.locator("code")).toHaveText(text);
      const copy = li.getByRole("button");
      await expect(copy).toHaveText(button);
      await copy.click();
      expect(await clipboard(page)).toBe(text);
      await expect(copy).toHaveText("Copied");
    }
    await expect(menu.getByTestId("ag-copy-export")).toHaveText("Copy", { timeout: 2600 });
    await menu.getByRole("button", { name: "Copy for agent" }).click();
    expect(await clipboard(page)).toBe(prompt);
    await expect(toast(page)).toHaveText(`For your agent: ${prompt.slice(0, 64)}…`);
    await expect(menu).toContainText("Agents connected through rewynd mcp return this same link as dashboard_url, so you can check their reading of the trace.");
    await expectAxeClean(page, "ov-agent from a row");

    // The commands run as copied.
    expect(JSON.parse(core.cli(["show", id, "--json"]).stdout).id).toBe(s.orders.traceId);
    expect(core.cli(["diagnose", id, "--json"]).code).toBe(0);
    expect(core.cli(["export", id, "-o", info.outputPath(`rewynd-${id}.html`)]).code).toBe(0);
    // The link opens the request.
    await page.keyboard.press("Escape");
    await expect(menu).toBeHidden();
    await expect(opener).toBeFocused();
    await page.goto(link);
    await expect(page.getByTestId("det-header")).toBeVisible();
  });

  test("AC-4: a short id a later request has come to share is lengthened in every copied text until unique", async ({ page, context }) => {
    core = await startCore();
    await allowClipboard(context);
    const tail = "0123456789abcdef012345";
    const a = http({ method: "GET", path: "/api/a", traceId: `abcdef01aa${tail}` });
    await send(core.otlp, [a]);
    await openList(page, 1);
    await expect(rowOf(page, a).locator(".c-id")).toHaveText("abcdef01");
    // Recorded after the page read a's short id: b shares its first 8 characters.
    const b = http({ method: "GET", path: "/api/b", traceId: `abcdef01bb${tail}` });
    await send(core.otlp, [b]);
    await expect(page.locator('[role="grid"] [role="row"]')).toHaveCount(2);
    expect(core.cli(["show", "abcdef01", "--json"]).code).not.toBe(0); // ambiguous for the CLI too

    await rowOf(page, a).hover();
    await rowOf(page, a).getByRole("button", { name: "Hand abcdef01 to your agent" }).click();
    const s = "abcdef01aa";
    const menu = page.getByRole("dialog", { name: `Hand ${s} to your agent` });
    await expect(menu).toBeVisible();
    await expect(menu.getByTestId("ag-prompt")).toHaveText(`Use rewynd to debug request ${s} (GET /api/a → 200). Call the rewynd MCP tool diagnose with id "${s}", then get_request for the full trace.`);
    await expect(menu.locator(".ag-list code")).toHaveText([s, a.traceId, `rewynd show ${s} --json`, `rewynd diagnose ${s} --json`, `rewynd export ${s} -o rewynd-${s}.html`, `${await uiURL()}requests/${s}`]);
    await menu.getByTestId("ag-copy-show").click();
    expect(await clipboard(page)).toBe(`rewynd show ${s} --json`);
    expect(JSON.parse(core.cli(["show", s, "--json"]).stdout).id).toBe(a.traceId);
  });

  test("AC-4: from a detail, the menu opens for its request and Esc gives focus back; a in the list opens the selected row's menu; a in a detail runs Copy for agent", async ({ page, context }) => {
    const s = await seeded();
    await allowClipboard(context);
    await openList(page, 4);
    await page.keyboard.press("j");
    await page.keyboard.press("j");
    const focused = page.locator('[role="grid"] .req:focus');
    await expect(focused).toHaveText("GET /api/users", { useInnerText: true });
    await page.keyboard.press("a");
    const usersMenu = page.getByRole("dialog", { name: `Hand ${short(s.users)} to your agent` });
    await expect(usersMenu).toBeVisible();
    // No list key fires while the menu is open.
    await page.keyboard.press("j");
    await expect(usersMenu).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(usersMenu).toBeHidden();
    await expect(focused).toHaveText("GET /api/users", { useInnerText: true });

    await openDetail(page, s.job);
    const opener = page.getByRole("button", { name: "Copy id, command or link…" });
    await expect(opener).toHaveAttribute("aria-haspopup", "dialog");
    await opener.click();
    const jobMenu = page.getByRole("dialog", { name: `Hand ${short(s.job)} to your agent` });
    await expect(jobMenu.getByTestId("ag-sum")).toHaveText(/^JOB process email\.send → fail · \S+ · \d+s ago$/);
    await expect(jobMenu.getByTestId("ag-prompt")).toHaveText(
      `Use rewynd to debug request ${short(s.job)} (JOB process email.send → fail). Call the rewynd MCP tool diagnose with id "${short(s.job)}", then get_request for the full trace.`,
    );
    await expectAxeClean(page, "ov-agent from a detail");
    await page.keyboard.press("Escape");
    await expect(opener).toBeFocused();

    await page.locator("body").click({ position: { x: 5, y: 300 } });
    await page.keyboard.press("a");
    const copy = page.getByTestId("det-copy-agent");
    await expect(copy).toHaveText("Copied for agent");
    const prompt = `Use rewynd to debug request ${short(s.job)} (JOB process email.send → fail). Call the rewynd MCP tool diagnose with id "${short(s.job)}", then get_request for the full trace.`;
    expect(await clipboard(page)).toBe(prompt);
    await expect(toast(page)).toHaveText(`For your agent: ${prompt.slice(0, 64)}…`);
    await expect(copy).toHaveText("Copy for agent", { timeout: 2600 });
  });

  test("AC-4: the detail's action row is in the prototype's order, Copy link copies the link the core's address makes, and Help lists a and Shift C", async ({ page, context }) => {
    const s = await seeded();
    await allowClipboard(context);
    await openDetail(page, s.orders);
    const row = page.getByTestId("det-actions");
    await expect(row.locator(":scope > *")).toHaveText(["Copy for agent", "Copy id, command or link…", "", "Copy JSON", "Download HTML", "Copy link", ""]);
    await expect(row.locator("button.btn-primary")).toHaveText("Copy for agent");
    await row.getByRole("button", { name: /^Copy link / }).click();
    const link = `${await uiURL()}requests/${short(s.orders)}`;
    expect(link.startsWith(core.url)).toBe(true);
    expect(await clipboard(page)).toBe(link);
    await expect(row.getByTestId("det-copy-link")).toHaveText("Copied link");
    await page.keyboard.press("?");
    const help = page.getByRole("dialog", { name: "Keyboard" });
    await expect(help.locator("tr").filter({ hasText: "Copy the selected request for your agent" })).toHaveText("aCopy the selected request for your agent");
    await expect(help.locator("tr").filter({ hasText: "Clear all (every service)" })).toHaveText("Shift CClear all (every service)");
  });
});

test.describe("AC-5: deep links", () => {
  test("AC-5: /requests/<prefix> of a recorded request opens its detail with the list behind it", async ({ page }) => {
    const s = await seeded();
    await page.goto(`${core.url}requests/${s.users.traceId.slice(0, 6)}`);
    await expect(page.getByTestId("det-header")).toBeVisible();
    await expect(page.getByTestId("det-header").getByRole("heading", { level: 1 })).toHaveText("GET /api/users");
    await expect(page).toHaveURL(`${core.url}requests/${short(s.users)}`);
    await expect(page.getByTestId("det-list").locator('[role="row"]')).toHaveCount(4);
  });

  test("AC-5: an id that matches nothing says it may have been cleared or evicted, explains why, and offers the list; only the address is in the toolbar", async ({ page }) => {
    await seeded();
    await page.goto(`${core.url}requests/0000dead`);
    const card = page.getByTestId("deeplink-missing");
    await expect(card.getByRole("heading", { level: 1 })).toHaveText("No request 0000dead in the buffer — it may have been cleared or evicted");
    await expect(card).toContainText(
      "Links point at this machine's recording. The buffer keeps the newest 1000 flows and a clear removes all of them, so a link from an earlier session or from an agent's older answer can outlive its request.",
    );
    await expect(card).toContainText("Ask your agent to call get_last_error or wait_for_request for a fresh id.");
    await expect(page.locator("main.center-main")).toHaveCount(1);
    await expect(page.getByTestId("det-crumbs").locator(":scope > *")).toHaveText([`${new URL(core.url).host}/requests/0000dead`]);
    await expectAxeClean(page, "deeplink-missing");
    await card.getByRole("button", { name: "Go to requests" }).click();
    await expect(page).toHaveURL(core.url);
    await expect(page.locator('[role="grid"] [role="row"]')).toHaveCount(4);
  });

  test("AC-5: an ambiguous prefix lists the requests it matches, newest first, with their status and duration, and choosing one opens it", async ({ page }) => {
    core = await startCore();
    const tail = "0123456789abcdef012345";
    const t = BigInt(Date.now() - 10_000) * 1_000_000n;
    const a = http({ method: "POST", path: "/api/orders", status: 500, durMs: 95, start: t, traceId: `abcdef01aa${tail}` });
    const b = emailJob(t + 2_000_000_000n);
    b.traceId = `abcdef01bb${tail}`;
    for (const sp of b.spans) sp.traceId = b.traceId;
    await send(core.otlp, [a]);
    await send(core.otlp, [b]);
    await page.goto(`${core.url}requests/abcdef01`);
    const card = page.getByTestId("deeplink-ambiguous");
    await expect(card.getByRole("heading", { level: 1 })).toHaveText("abcdef01 matches 2 requests");
    await expect(card).toContainText("Short ids are prefixes of the 32-character trace id. Choose the one you meant; copied ids are lengthened automatically when a prefix stops being unique.");
    const picks = card.getByTestId("dl-pick");
    await expect(picks).toHaveCount(2);
    await expect(picks.nth(0).locator(".d")).toHaveText("210ms");
    // Each row's short id is the server's: the shortest prefix of at least 8 characters no other id shares.
    await expect(picks.nth(0).locator("span")).toHaveText(["abcdef01b", "JOB", "process email.send", "fail", "210ms", /^\d+s ago$/]);
    await expect(picks.nth(1).locator("span")).toHaveText(["abcdef01a", "POST", "/api/orders", "500", "95ms", /^\d+s ago$/]);
    await expect(picks.nth(0)).toHaveClass(/s-err/);
    await expect(picks.nth(1)).toHaveClass(/s-err/);
    await expectAxeClean(page, "deeplink-ambiguous");
    await picks.nth(1).click();
    await expect(page).toHaveURL(`${core.url}requests/abcdef01a`);
    await expect(page.getByTestId("det-header").getByRole("heading", { level: 1 })).toHaveText("POST /api/orders");
  });

  test("AC-5: links follow the address the core reports, not a fixed 4319", async ({ page, context }) => {
    const s = await seeded();
    await allowClipboard(context);
    const base = await uiURL();
    expect(base).toBe(core.url);
    expect(new URL(base).port).not.toBe("4319");
    await openDetail(page, s.feed);
    await page.getByRole("button", { name: /^Copy link / }).click();
    expect(await clipboard(page)).toBe(`${base}requests/${short(s.feed)}`);
  });
});

test.describe("AC-6: server actions while the request is gone or the core is down", () => {
  test("AC-6: an evicted request disables Copy JSON and Download HTML with the reason; Copy for agent, the menu and Copy link stay usable", async ({ page, context }) => {
    test.setTimeout(90_000);
    const s = await seeded(8);
    await allowClipboard(context);
    await openDetail(page, s.orders);
    for (let i = 0; i < 8; i++) await send(core.otlp, [http({ path: `/api/later/${i}`, durMs: 10 + i })]);
    await expect(page.getByTestId("det-evicted")).toBeVisible({ timeout: 20_000 });
    const reason = "This request was evicted from the buffer";
    for (const name of ["Copy JSON", "Download HTML"]) {
      const b = page.getByRole("button", { name });
      await expect(b).toBeDisabled();
      await expect(b).toHaveAttribute("title", reason);
    }
    await expect(page.getByTestId("det-blocked-reason")).toHaveText(reason);
    await page.getByRole("button", { name: "Copy for agent" }).click();
    expect(await clipboard(page)).toMatch(new RegExp(`^Use rewynd to debug request ${short(s.orders)} `));
    await page.getByRole("button", { name: /^Copy link / }).click();
    expect(await clipboard(page)).toBe(`${core.url}requests/${short(s.orders)}`);
    await page.getByRole("button", { name: "Copy id, command or link…" }).click();
    await expect(page.getByRole("dialog", { name: `Hand ${short(s.orders)} to your agent` })).toBeVisible();
    await page.keyboard.press("Escape");
    await expectAxeClean(page, "detail-orders-500-evicted");
  });

  test("AC-6: with the core down, Copy JSON and Download HTML are disabled with 'The core is not running'; Copy for agent, the menu and Copy link still work", async ({ page, context }) => {
    const s = await seeded();
    await allowClipboard(context);
    const link = `${await uiURL()}requests/${short(s.orders)}`;
    await openDetail(page, s.orders);
    await core.kill();
    await expect(page.getByTestId("banner-offline")).toBeVisible({ timeout: 5000 });
    for (const name of ["Copy JSON", "Download HTML"]) {
      await expect(page.getByRole("button", { name })).toBeDisabled();
      await expect(page.getByRole("button", { name })).toHaveAttribute("title", "The core is not running");
    }
    await expect(page.getByTestId("det-blocked-reason")).toHaveText("The core is not running");
    await page.getByRole("button", { name: "Copy for agent" }).click();
    expect(await clipboard(page)).toMatch(new RegExp(`^Use rewynd to debug request ${short(s.orders)} `));
    await page.getByRole("button", { name: /^Copy link / }).click();
    expect(await clipboard(page)).toBe(link);
    const opener = page.getByRole("button", { name: "Copy id, command or link…" });
    await opener.click();
    const menu = page.getByRole("dialog", { name: `Hand ${short(s.orders)} to your agent` });
    await menu.getByTestId("ag-copy-diagnose").click();
    expect(await clipboard(page)).toBe(`rewynd diagnose ${short(s.orders)} --json`);
    await expect(menu.getByTestId("ag-copy-diagnose")).toHaveText("Copied");
    await expectAxeClean(page, "the agent menu while the core is down");
    await page.keyboard.press("Escape");
    await expect(opener).toBeFocused();
    await core.start();
    await expect(page.getByRole("button", { name: "Copy JSON" })).toBeEnabled({ timeout: 15_000 });
    await expect(page.getByTestId("det-blocked-reason")).toHaveText("");
  });
});

// REWYND-019 AC-7 in the browser: the list worked by keyboard alone, against a real core seeded
// through OTLP, with axe on each state. e moves to the next error below, wrapping, and says "No
// errors in view" when there is none; j/k/arrows, g/G, Enter and Esc move, open and close; / and
// Esc work the search; f and s cycle the status class and toggle Slow; ? lists every shortcut; no
// shortcut fires in a text field or an open dialog; every key's action is also a control.

import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { startCore, type Core } from "./core.ts";
import { http, job, ms, send } from "./otlp.ts";

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

// Newest first: GET /a, POST /orders 500, GET /b, the failed job, GET /c.
async function seedFive(): Promise<void> {
  const t = (BigInt(Date.now()) - 60_000n) * 1_000_000n;
  await send(core.otlp, [
    http({ path: "/c", start: t }),
    job({ queue: "email.send", failed: true, start: t + ms(1000) }),
    http({ path: "/b", start: t + ms(2000) }),
    http({ method: "POST", path: "/orders", status: 500, start: t + ms(3000) }),
    http({ path: "/a", start: t + ms(4000) }),
  ]);
}

async function open(page: Page, theme: "dark" | "light" = "dark"): Promise<void> {
  await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
  page.on("dialog", (d) => {
    throw new Error(`a dialog opened: ${d.message()}`);
  });
  await page.goto(core.url);
  await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "5");
}

async function expectAxeClean(page: Page, what: string): Promise<void> {
  const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  const bad = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
  expect(bad.map((v) => `${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(" ")).join(", ")})`), what).toEqual([]);
}

const selected = (page: Page) => page.locator('[role="row"][aria-selected="true"] .p');
const focusedRow = (page: Page) => page.locator('[role="row"]:has(.req:focus) .p');
const live = (page: Page) => page.getByTestId("live-region");
const search = (page: Page) => page.getByRole("searchbox", { name: "Search path or request id" });

for (const theme of ["dark", "light"] as const) {
  test(`AC-7: a keyboard-only pass of the list, with axe on each state (${theme === "dark" ? "Mocha" : "Latte"})`, async ({ page }) => {
    core = await startCore();
    await seedFive();
    await open(page, theme);
    await expectAxeClean(page, "list");

    // j, k and the arrows move the selection; g and G go to the first and last row.
    await page.keyboard.press("j");
    await expect(focusedRow(page)).toHaveText("/a");
    await page.keyboard.press("ArrowDown");
    await expect(selected(page)).toHaveText("/orders");
    await page.keyboard.press("G");
    await expect(focusedRow(page)).toHaveText("/c");
    await page.keyboard.press("k");
    await expect(selected(page)).toHaveText("email.send");
    await page.keyboard.press("ArrowUp");
    await expect(selected(page)).toHaveText("/b");
    await page.keyboard.press("g");
    await expect(focusedRow(page)).toHaveText("/a");

    // e: the next error below, wrapping; announced.
    await page.keyboard.press("e");
    await expect(focusedRow(page)).toHaveText("/orders");
    await expect(live(page)).toHaveText("Error: POST /orders 500");
    await page.keyboard.press("e");
    await expect(focusedRow(page)).toHaveText("email.send");
    await expect(live(page)).toHaveText("Error: process email.send fail");
    await page.keyboard.press("e");
    await expect(focusedRow(page)).toHaveText("/orders");

    // / goes to the search, and Esc clears it and leaves the box.
    await page.keyboard.press("/");
    await expect(search(page)).toBeFocused();
    await page.keyboard.type("/b");
    await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "1");
    await expectAxeClean(page, "searching");
    await page.keyboard.press("Escape");
    await expect(search(page)).toHaveValue("");
    await expect(search(page)).not.toBeFocused();
    await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "5");

    // f cycles the status class all → 5xx → 4xx → 2xx → all; s toggles Slow at its threshold.
    for (const cls of ["5xx", "4xx", "2xx"]) {
      await page.keyboard.press("f");
      await expect(page.getByRole("radio", { name: cls, exact: true })).toBeChecked();
      await expect(page).toHaveURL(new RegExp(`\\?status=${cls}$`));
    }
    await expectAxeClean(page, "filtered");
    // With no error among the rows, e says so and nothing moves.
    await page.keyboard.press("j");
    const before = await selected(page).textContent();
    await page.keyboard.press("e");
    await expect(live(page)).toHaveText("No errors in view");
    await expect(selected(page)).toHaveText(before!);
    await page.keyboard.press("f");
    await expect(page.getByRole("radio", { name: "All", exact: true })).toBeChecked();
    await page.keyboard.press("s");
    await expect(page.getByRole("checkbox", { name: "Slow ≥ 500 ms" })).toBeChecked();
    await expect(page).toHaveURL(/\?slow=500$/);
    await page.keyboard.press("s");
    await expect(page.getByRole("checkbox", { name: "Slow ≥ 500 ms" })).not.toBeChecked();
    await expect(page).toHaveURL(core.url);

    // p pauses and resumes live.
    await page.keyboard.press("p");
    await expect(page.getByTestId("req-pause")).toHaveAttribute("aria-pressed", "true");
    await page.keyboard.press("p");
    await expect(page.getByTestId("req-pause")).toHaveAttribute("aria-pressed", "false");

    // ? lists every shortcut; Esc closes it and focus returns where it was.
    await page.keyboard.press("g");
    await expect(focusedRow(page)).toHaveText("/a");
    await page.keyboard.press("?");
    const help = page.getByRole("dialog", { name: "Keyboard" });
    await expect(help).toBeVisible();
    await expect(help.locator("tr")).toHaveText([
      "j ↓ / k ↑Move the selection",
      "g / GFirst / last row",
      "EnterOpen the selected request",
      "EscClose the detail · clear and leave search",
      "j / kStep through requests",
      "/Search by path or id",
      "eJump to the next error",
      "fCycle status class (all → 5xx → 4xx → 2xx)",
      "sToggle slow (≥ threshold, default 500 ms)",
      "pPause / resume live",
      "aCopy the selected request for your agent",
      "oJump to the next outbound call (failed first)",
      "Shift SLoad view",
      "Shift CClear all (every service)",
      "?This overlay",
    ]);
    await expectAxeClean(page, "help");
    // No shortcut fires while the overlay is open.
    await page.keyboard.press("j");
    await page.keyboard.press("f");
    await expect(page.getByRole("radio", { name: "All", exact: true })).toBeChecked();
    await page.keyboard.press("Escape");
    await expect(help).toBeHidden();
    await expect(focusedRow(page)).toHaveText("/a");

    // Enter opens the selected request, pushing it on history; Esc closes it back to the list.
    // e's focus follows on the next frame; Enter opens the selected row either way (keyboard-enter.spec.ts).
    await page.keyboard.press("e");
    await expect(focusedRow(page)).toHaveText("/orders");
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/requests\/[0-9a-f]{8,32}$/);
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(core.url);
    await expect(selected(page)).toHaveText("/orders");
  });
}

test("AC-7: no shortcut fires while focus is in a text field: the keys are typed instead", async ({ page }) => {
  core = await startCore();
  await seedFive();
  await open(page);
  for (const [field, keys] of [
    [search(page), "jkgGefsp?"],
    [page.getByRole("textbox", { name: "Last" }), "e"],
  ] as const) {
    await field.click();
    await page.keyboard.type(keys);
    await expect(page.getByRole("dialog", { name: "Keyboard" })).toBeHidden();
    await expect(page.locator('[role="row"][aria-selected="true"]')).toHaveCount(0);
    await expect(page.getByRole("radio", { name: "All", exact: true })).toBeChecked();
    await expect(page.getByTestId("req-pause")).toHaveAttribute("aria-pressed", "false");
    await expect(field).toBeFocused();
  }
  await expect(search(page)).toHaveValue("jkgGefsp?");
  await expect(page.getByRole("textbox", { name: "Last" })).toHaveAttribute("aria-invalid", "true");
  // Nor with Ctrl, Meta or Alt held.
  await page.getByTestId("req-clear-filters").click();
  await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "5");
  await page.locator("body").click({ position: { x: 600, y: 600 } });
  await page.keyboard.press("Alt+j");
  await page.keyboard.press("Control+f");
  await expect(page.locator('[role="row"][aria-selected="true"]')).toHaveCount(0);
  await expect(page.getByRole("radio", { name: "All", exact: true })).toBeChecked();
});

test("AC-7: every keyboard action is also available by pointer", async ({ page }) => {
  core = await startCore();
  await seedFive();
  await open(page);
  // e
  await page.getByRole("button", { name: "Next error" }).click();
  await expect(focusedRow(page)).toHaveText("/orders");
  await expect(live(page)).toHaveText("Error: POST /orders 500");
  // f and s
  await page.getByRole("radio", { name: "5xx", exact: true }).check();
  await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "1");
  await page.getByRole("radio", { name: "All", exact: true }).check();
  await page.getByRole("checkbox", { name: "Slow ≥ 500 ms" }).check();
  await expect(page).toHaveURL(/\?slow=500$/);
  await page.getByRole("checkbox", { name: "Slow ≥ 500 ms" }).uncheck();
  // /
  await search(page).click();
  await expect(search(page)).toBeFocused();
  // p
  await page.getByTestId("req-pause").click();
  await expect(page.getByTestId("req-pause")).toHaveAttribute("aria-pressed", "true");
  await page.getByTestId("req-pause").click();
  // j/k/g/G and Enter: a row is selected and opened by a click
  await page.locator('[role="row"]').filter({ hasText: "/b" }).click();
  await expect(page).toHaveURL(/\/requests\/[0-9a-f]{8,32}$/);
  // Esc in a detail: the Requests view control, back to the list's own history entry
  const length = await page.evaluate(() => history.length);
  await page.getByTestId("load-nav-requests").click();
  await expect(page).toHaveURL(core.url);
  expect(await page.evaluate(() => history.length)).toBe(length);
  // ? and its Esc
  await page.getByRole("button", { name: "Keyboard shortcuts" }).click();
  await expect(page.getByRole("dialog", { name: "Keyboard" })).toBeVisible();
  await page.getByRole("dialog", { name: "Keyboard" }).getByRole("button", { name: "Close" }).click();
  await expect(page.getByRole("dialog", { name: "Keyboard" })).toBeHidden();
  // Shift S
  await page.getByTestId("req-nav-load").click();
  await expect(page).toHaveURL(/\/load$/);
});

test("AC-7: with no error among the rows, the Next error control says 'No errors in view' and nothing moves", async ({ page }) => {
  core = await startCore();
  await send(core.otlp, [http({ path: "/ok-1" }), http({ path: "/ok-2" })]);
  await page.goto(core.url);
  await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "2");
  await page.getByRole("button", { name: "Next error" }).click();
  await expect(live(page)).toHaveText("No errors in view");
  await expect(page.locator('[role="row"][aria-selected="true"]')).toHaveCount(0);
});

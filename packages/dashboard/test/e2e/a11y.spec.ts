// Accessibility of the journeys (REWYND-030 AC-4, NFR-014, NFR-015, NFR-016): axe (WCAG 2.2 A and
// AA, serious and critical) on every view and state the flows of flows.ts reach, in Mocha and Latte
// at 1280 and 1024 px; and Journeys A, B and D completed with the keyboard alone, each control
// reached by Tab or a shortcut and showing its focus. The screen-reader pass and the 200 % text
// check are manual release checks (RELEASING.md), never claimed here.

import { expect, test, type Locator, type Page } from "@playwright/test";
import type { Core } from "./core.ts";
import { FIXTURE_COUNT, FIXTURES, short } from "./fixtures.ts";
import { allowClipboard, appearsWithin, clipboard, FLOWS, listCount, openList, rowOf, startFlowCore } from "./flows.ts";
import { http, ms, ordersFailed, send } from "./otlp.ts";
import { expectAxeClean } from "./states.ts";

let core: Core | undefined;
test.afterEach(async () => {
  await core?.stop();
  core = undefined;
});

const themes = [
  ["mocha", "dark"],
  ["latte", "light"],
] as const;
const widths = [
  [1280, 800],
  [1024, 768],
] as const;

/**
 * The toast is left out: it fades on its own 2.6 s timer, so a check that takes a second can catch
 * it half faded, a moment nobody reads. Its shown state is checked by actions.spec.ts. Nothing is
 * waited for, so the list's arrival highlight is measured from its first frame.
 */
const TOAST = '[data-testid="toast"]';

for (const flow of FLOWS) {
  for (const [flavour, theme] of themes) {
    test(`AC-4: axe finds no serious or critical violation in any state ${flow.id} reaches (${flavour}, 1280 and 1024px)`, async ({ page, context }) => {
      test.setTimeout(150_000);
      core = await startFlowCore(flow);
      await page.setViewportSize({ width: 1280, height: 800 });
      await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
      const checked: string[] = [];
      await flow.run({
        page,
        context,
        core,
        async reach(state, action) {
          for (const [width, height] of widths) {
            await page.setViewportSize({ width, height });
            await expectAxeClean(page, `${flow.id}: ${state} after ${action} (${flavour}, ${width}px)`, [TOAST]);
          }
          await page.setViewportSize({ width: 1280, height: 800 });
          checked.push(state);
        },
      });
      test.info().annotations.push({ type: "states", description: `${checked.length} states checked at 1280 and 1024 px: ${checked.join(", ")}` });
    });
  }
}

// ---- the keyboard alone ---------------------------------------------------------------------------

/**
 * tabTo presses Tab until focus is on target, as a keyboard user does, and checks that the focus
 * shows (:focus-visible). It fails after max presses.
 */
async function tabTo(page: Page, target: Locator, max = 80): Promise<void> {
  await target.waitFor();
  for (let i = 0; i < max; i++) {
    if (await target.evaluate((el) => el === document.activeElement)) {
      expect(await target.evaluate((el) => el.matches(":focus-visible")), "the focus shows").toBe(true);
      return;
    }
    await page.keyboard.press("Tab");
  }
  throw new Error(`Tab never reached ${target}`);
}

test("AC-4: Journey A with the keyboard alone: g and Enter open the arriving 500, Tab and Enter show the evidence, a copies it for the agent", async ({ page, context }) => {
  core = await startFlowCore(FLOWS[0]!);
  await allowClipboard(context, core);
  await openList(page, core, FIXTURE_COUNT);
  const failing = ordersFailed();
  await send(core.otlp, [failing]);
  await appearsWithin(page, failing.traceId, Date.now(), 1000);

  await page.keyboard.press("g");
  await expect(rowOf(page, failing.traceId)).toHaveAttribute("aria-selected", "true");
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("det-header")).toContainText("/api/orders");

  const evidence = page.getByTestId("det-problems").getByTestId("prob").first().getByTestId("det-problem-evidence");
  await tabTo(page, evidence);
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("exc").first()).toBeFocused();

  await page.keyboard.press("a");
  await expect(page.locator("#det-copy-agent")).toHaveText("Copied for agent");
  expect(await clipboard(page)).toContain(`Call the rewynd MCP tool diagnose with id "${short(failing.traceId)}"`);
});

test("AC-4: Journey B with the keyboard alone: / to search, the N+1 group opened with the arrow keys, Shift S, a baseline saved, compared, and the scope matched", async ({ page }) => {
  core = await startFlowCore(FLOWS[1]!);
  const before = BigInt(Date.now() - 60_000) * 1_000_000n;
  const users = (n: number, durMs: number, queries: number, start: bigint) =>
    Array.from({ length: n }, (_, k) => http({ method: "GET", path: "/api/users", route: "/api/users", queries, sameQuery: queries > 1, durMs, start: start + ms(k * 1000) }));
  await send(core.otlp, users(20, 340, 10, before));
  await openList(page, core, FIXTURE_COUNT + 20);

  await page.keyboard.press("/");
  await expect(page.getByRole("searchbox", { name: "Search path or request id" })).toBeFocused();
  await page.keyboard.type("/api/users");
  await expect(listCount(page)).toHaveText(`Showing 21 of ${FIXTURE_COUNT + 20} recorded`);
  // Into the list, then its last row: the oldest match, the fixture's N+1.
  await tabTo(page, page.locator('[role="grid"] .req[tabindex="0"]'));
  await page.keyboard.press("G");
  await expect(rowOf(page, FIXTURES.users)).toHaveAttribute("aria-selected", "true");
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(new RegExp(`/requests/${short(FIXTURES.users)}$`));

  // The span tree: one tab stop, the arrow keys move, Right opens the ×10 group.
  await tabTo(page, page.getByTestId("wf").locator('[role="treeitem"][tabindex="0"]'));
  const group = page.getByTestId("wf-group");
  for (let i = 0; i < 5 && !(await group.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("ArrowDown");
  await expect(group).toBeFocused();
  await page.keyboard.press("ArrowRight");
  await expect(group).toHaveAttribute("aria-expanded", "true");
  await expect(page.getByTestId("wf").locator(".wf-exec")).toHaveCount(10);

  await page.keyboard.press("Shift+S");
  await expect(page).toHaveURL(/\/load$/);
  const last = page.getByTestId("load-scope-last");
  await tabTo(page, last);
  await page.keyboard.type("20");
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("scope-sum")).toContainText("20");
  await tabTo(page, page.getByTestId("load-save-baseline"));
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("save-name")).toBeFocused();
  await page.keyboard.type("before");
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("ov-save")).toBeHidden();
  await expect(page.getByTestId("toast")).toContainText("before");

  await send(core.otlp, users(20, 120, 1, BigInt(Date.now()) * 1_000_000n));
  const compareWith = page.getByTestId("load-base");
  await tabTo(page, compareWith);
  for (let i = 0; i < 5 && (await compareWith.inputValue()) !== "before"; i++) await page.keyboard.press("ArrowDown");
  await expect(compareWith).toHaveValue("before");
  const cmp = page.getByTestId("cmp-row").filter({ hasText: "GET /api/users" });
  await expect(cmp).toContainText("340ms");
  await expect(cmp).toContainText("120ms");
  await expect(cmp).toContainText("better");

  // The whole buffer, then the baseline's scope again.
  await page.keyboard.press("Shift+Tab");
  for (let i = 0; i < 10 && !(await last.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("Shift+Tab");
  await expect(last).toBeFocused();
  await page.keyboard.press("Control+A");
  await page.keyboard.press("Backspace");
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("load-mismatch")).toBeVisible();
  await tabTo(page, page.getByTestId("load-match-scope"));
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("load-mismatch")).toHaveCount(0);
  await expect(last).toHaveValue("20");
});

test("AC-4: Journey D with the keyboard alone: Tab to the stacks, the arrow keys to Python, Enter copies its command, and the first request opens the list", async ({ page, context }) => {
  core = await startFlowCore(FLOWS[3]!);
  await allowClipboard(context, core);
  await page.goto(core.url);
  await expect(page.getByRole("heading", { level: 1, name: "Nothing recorded yet." })).toBeVisible();

  const python = page.getByRole("tab", { name: "Python" });
  await tabTo(page, page.getByRole("tab", { name: "Node.js" }));
  for (let i = 0; i < 4 && !(await python.evaluate((el) => el === document.activeElement)); i++) await page.keyboard.press("ArrowRight");
  await expect(python).toBeFocused();
  await expect(python).toHaveAttribute("aria-selected", "true");
  const copy = page.getByRole("tabpanel").getByRole("button", { name: "Copy pip install rewynd", exact: true });
  await tabTo(page, copy);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("tabpanel").getByRole("button", { name: "Copied pip install rewynd", exact: true })).toBeVisible();
  expect(await clipboard(page)).toBe("pip install rewynd");

  const first = http({ service: "fastapi-app", method: "GET", path: "/items/1", route: "/items/{item_id}" });
  await send(core.otlp, [first]);
  await appearsWithin(page, first.traceId, Date.now(), 1000);
  await expect(listCount(page)).toHaveText("1 recorded");
  await tabTo(page, page.locator('[role="grid"] .req[tabindex="0"]'));
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("det-header")).toContainText("/items/1");
});

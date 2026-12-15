// REWYND-058 in the browser: Enter in the list opens the row the list has selected, also when it
// comes in the same frame as the key that moved the selection, before focus has followed (e, j/k,
// the arrows and g/G move focus a frame later). Such keys go to the page as one batch of trusted key
// events over Chromium's DevTools protocol, with no wait between them, and a probe in the page checks
// that they landed in one frame. Enter on a row's agent button and on the listbar's controls is still
// that control's own action.
//
// Now and then (about 1 batch in 150 here) the browser starts a frame between a batch's two keys;
// Enter then comes after focus has followed, which does not race, so moveThenEnter tries again, up
// to 5 times, until it has seen both keys in one frame. It checks the row opened on every attempt.

import { expect, test, type Page } from "@playwright/test";
import { startCore, type Core } from "./core.ts";
import { http, job, ms, send } from "./otlp.ts";

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

// Newest first: GET /a, POST /orders 500, GET /b, the failed job, GET /c (keyboard.spec.ts's five).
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

type Probe = { keys: [key: string, frame: number][] };

/**
 * prepare sets the theme, and the probe that numbers the frames passing between keys: each keydown
 * is logged with the frame it came in, and asks for the next frame, which moves the count on.
 */
async function prepare(page: Page, theme: "dark" | "light"): Promise<void> {
  await page.addInitScript((t) => {
    localStorage.setItem("rewynd.theme", t);
    const probe: Probe = { keys: [] };
    let frame = 0;
    let asked = false;
    addEventListener(
      "keydown",
      (e) => {
        probe.keys.push([e.key, frame]);
        if (asked) return;
        asked = true;
        requestAnimationFrame(() => {
          frame++;
          asked = false;
        });
      },
      true,
    );
    (window as unknown as { probe: Probe }).probe = probe;
  }, theme);
}

/** open loads the list of five, and resolves with each row's short id by its path. */
async function open(page: Page): Promise<Record<string, string>> {
  await page.goto(core.url);
  await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "5");
  return Object.fromEntries(
    await page.locator('[role="row"]').evaluateAll((rows) => rows.map((r) => [r.querySelector(".p")!.textContent!, r.querySelector(".c-id")!.textContent!])),
  );
}

// The keys sent at once, as Input.dispatchKeyEvent takes them: what page.keyboard sends for each.
const KEYS: Record<string, { key: string; code: string; windowsVirtualKeyCode: number; text?: string; modifiers?: number }> = {
  e: { key: "e", code: "KeyE", windowsVirtualKeyCode: 69, text: "e" },
  j: { key: "j", code: "KeyJ", windowsVirtualKeyCode: 74, text: "j" },
  k: { key: "k", code: "KeyK", windowsVirtualKeyCode: 75, text: "k" },
  g: { key: "g", code: "KeyG", windowsVirtualKeyCode: 71, text: "g" },
  G: { key: "G", code: "KeyG", windowsVirtualKeyCode: 71, text: "G", modifiers: 8 },
  ArrowDown: { key: "ArrowDown", code: "ArrowDown", windowsVirtualKeyCode: 40 },
  ArrowUp: { key: "ArrowUp", code: "ArrowUp", windowsVirtualKeyCode: 38 },
  Enter: { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13, text: "\r" },
};

/**
 * pressAtOnce presses keys one after the other (each one's down, then up) in a single batch of
 * trusted key events, without waiting for the page in between, and resolves with the keydowns the
 * page saw and the frame each came in.
 */
async function pressAtOnce(page: Page, keys: string[]): Promise<Probe["keys"]> {
  await page.evaluate(() => void ((window as unknown as { probe: Probe }).probe.keys.length = 0));
  const cdp = await page.context().newCDPSession(page);
  try {
    await Promise.all(
      keys.flatMap((k) => {
        const key = KEYS[k]!;
        return [
          cdp.send("Input.dispatchKeyEvent", { type: key.text ? "keyDown" : "rawKeyDown", ...key }),
          cdp.send("Input.dispatchKeyEvent", { type: "keyUp", ...key }),
        ];
      }),
    );
  } finally {
    await cdp.detach();
  }
  return page.evaluate(() => (window as unknown as { probe: Probe }).probe.keys);
}

const selected = (page: Page) => page.locator('[role="row"][aria-selected="true"] .p');
const focusedRow = (page: Page) => page.locator('[role="row"]:has(.req:focus) .p');

/** opened is the path of the request whose detail is open, by its short id in the address; "" on the list. */
function opened(page: Page, ids: Record<string, string>): string {
  const id = /\/requests\/([0-9a-f]+)$/.exec(page.url())?.[1];
  return Object.entries(ids).find(([, short]) => short === id)?.[0] ?? "";
}

/**
 * moveThenEnter opens the list, focuses the row from with the key first, then presses move and Enter
 * at once, and checks that the detail opened is the row move selects, to; it tries again until both
 * keys came in one frame (5 attempts at most).
 */
async function moveThenEnter(page: Page, first: string, from: string, move: string, to: string): Promise<void> {
  for (let attempt = 1; ; attempt++) {
    const ids = await open(page);
    await page.keyboard.press(first);
    await expect(focusedRow(page)).toHaveText(from);
    const seen = await pressAtOnce(page, [move, "Enter"]);
    expect(seen.map(([key]) => key)).toEqual([move, "Enter"]);
    await expect.poll(() => opened(page, ids), `${move} then Enter, from ${from}`).toBe(to);
    if (seen[1]![1] === seen[0]![1]) return;
    expect(attempt, `${move} and Enter came in one frame within 5 attempts`).toBeLessThan(5);
  }
}

test("AC-1: e and Enter pressed in the same frame open the error row e selected, not the row focused before", async ({ page }) => {
  core = await startCore();
  await seedFive();
  await prepare(page, "dark");
  // The row focused before e: /a, the first.
  await moveThenEnter(page, "g", "/a", "e", "/orders");
  await expect(page.locator("#det-title"), "the detail opened").toHaveText("POST /orders");
});

for (const theme of ["dark", "light"] as const) {
  test(`AC-2: Enter opens the selected row however the selection moved: in the same frame as j, ↓, k, ↑, G, g or e, and right after a tape click (${theme === "dark" ? "Mocha" : "Latte"})`, async ({ page }) => {
    core = await startCore();
    await seedFive();
    await prepare(page, theme);
    // [the key that focuses the row before, the row it focuses, the key that moves, the row it selects]
    const moves: [string, string, string, string][] = [
      ["g", "/a", "j", "/orders"],
      ["g", "/a", "ArrowDown", "/orders"],
      ["G", "/c", "k", "email.send"],
      ["G", "/c", "ArrowUp", "email.send"],
      ["g", "/a", "G", "/c"],
      ["G", "/c", "g", "/a"],
      ["g", "/a", "e", "/orders"],
    ];
    for (const [first, from, move, to] of moves) await moveThenEnter(page, first, from, move, to);

    // A click on a tape tick selects its request without opening it; Enter right after opens it.
    const ids = await open(page);
    await page.keyboard.press("g");
    await expect(focusedRow(page)).toHaveText("/a");
    const b = await page.locator('[role="row"]').filter({ hasText: "/b" }).getAttribute("data-id");
    await page.getByTestId("tape").locator(`i[data-id="${b}"]`).click();
    await pressAtOnce(page, ["Enter"]);
    await expect.poll(() => opened(page, ids), "a tape click then Enter").toBe("/b");
  });
}

test("AC-3: Enter on the selected row's agent button opens that row's agent menu, and on Pause live pauses; neither opens a row", async ({ page }) => {
  core = await startCore();
  await seedFive();
  await prepare(page, "dark");
  const ids = await open(page);
  await page.keyboard.press("e");
  await expect(focusedRow(page)).toHaveText("/orders");
  await page.keyboard.press("Tab");
  const agent = page.locator('[role="row"][aria-selected="true"]').getByTestId("req-row-agent");
  await expect(agent).toBeFocused();
  await page.keyboard.press("Enter");
  const menu = page.getByRole("dialog", { name: `Hand ${ids["/orders"]} to your agent` });
  await expect(menu).toBeVisible();
  await expect(page).toHaveURL(core.url);
  await page.keyboard.press("Escape");
  await expect(menu).toBeHidden();
  await expect(agent).toBeFocused();

  const pause = page.getByTestId("req-pause");
  await pause.focus();
  await page.keyboard.press("Enter");
  await expect(pause).toHaveAttribute("aria-pressed", "true");
  await expect(page).toHaveURL(core.url);
  await expect(selected(page)).toHaveText("/orders");
});

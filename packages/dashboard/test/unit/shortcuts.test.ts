// The one shortcut registry (REWYND-019 AC-7; REQ-014 criterion 4, REQ-015, NFR-014): every key
// reaches its handler in its scope and nowhere else; no key fires in a text field, in an open
// dialog or with Ctrl, Meta or Alt; e moves to the next error below, wrapping, and finds none when
// there is none.

import assert from "node:assert/strict";
import { afterEach, describe, test } from "node:test";
import { bind, dispatch, inScope, isTextField, nextErrorIndex, SHORTCUTS, shortcutFor, type KeyLike, type ShortcutId, type View } from "../../src/logic/shortcuts.ts";

const body = { tagName: "BODY", isContentEditable: false };
const key = (k: string, more: Partial<KeyLike> = {}): KeyLike => ({
  key: k,
  shiftKey: false,
  ctrlKey: false,
  metaKey: false,
  altKey: false,
  defaultPrevented: false,
  target: body,
  ...more,
});
const views: View[] = ["list", "detail", "other"];

let unbind: (() => void) | null = null;
afterEach(() => {
  unbind?.();
  unbind = null;
});

/** bindAll gives every shortcut a handler that records what it was called for. */
function bindAll(): { id: ShortcutId; key: string }[] {
  const calls: { id: ShortcutId; key: string }[] = [];
  const all = Object.fromEntries(SHORTCUTS.map((s) => [s.id, (e: KeyLike) => void calls.push({ id: s.id, key: e.key })]));
  unbind = bind(all);
  return calls;
}

describe("the registry", () => {
  test("defines each shortcut once, with the design language's keys, and only shortcuts whose behaviour exists", () => {
    assert.deepEqual(
      SHORTCUTS.map((s) => [s.id, s.caps.map((c) => c.join(" ")).join(" / "), s.scope]),
      [
        ["move", "j ↓ / k ↑", "list"],
        ["ends", "g / G", "list"],
        ["open", "Enter", "list"],
        ["close", "Esc", "detail"],
        ["step", "j / k", "detail"],
        ["search", "/", "list"],
        ["next-error", "e", "list"],
        ["status", "f", "list"],
        ["slow", "s", "list"],
        ["pause", "p", "list"],
        ["agent", "a", "requests"],
        ["outbound", "o", "detail"],
        ["load", "Shift S", "any"],
        ["clear", "Shift C", "list"],
        ["help", "?", "any"],
      ],
    );
    assert.equal(new Set(SHORTCUTS.map((s) => s.id)).size, SHORTCUTS.length);
    // j and k move the list's selection and step a detail's request: a key names one shortcut in each view.
    for (const view of views) {
      const keys = SHORTCUTS.filter((s) => inScope(s.scope, view)).flatMap((s) => s.keys.map((k) => `${s.shift ? "Shift+" : ""}${k}`));
      assert.equal(new Set(keys).size, keys.length, `no key belongs to two shortcuts in the ${view} view`);
    }
  });

  test("REWYND-023 AC-4: a copies for the agent in the list and in a detail, nowhere else; one row in Help", () => {
    for (const view of ["list", "detail"] as const) assert.equal(shortcutFor(key("a"), view)?.id, "agent", view);
    assert.equal(shortcutFor(key("a"), "other"), undefined);
    assert.equal(shortcutFor(key("a"), "list")?.description, "Copy the selected request for your agent");
    assert.equal(SHORTCUTS.filter((s) => s.keys.includes("a")).length, 1);
  });

  test("REWYND-023 AC-1: Shift C clears all in the list only; C without Shift (Caps Lock) and c do nothing", () => {
    const c = shortcutFor(key("C", { shiftKey: true }), "list");
    assert.equal(c?.id, "clear");
    assert.equal(c?.description, "Clear all (every service)");
    assert.equal(shortcutFor(key("C"), "list"), undefined);
    assert.equal(shortcutFor(key("c"), "list"), undefined);
    assert.equal(shortcutFor(key("c", { shiftKey: true }), "list"), undefined);
    assert.equal(shortcutFor(key("C", { shiftKey: true }), "detail"), undefined);
    assert.equal(shortcutFor(key("C", { shiftKey: true }), "other"), undefined);
  });

  test("REWYND-022 AC-8: o is the next outbound call in a detail, and nothing in the list", () => {
    const o = shortcutFor(key("o"), "detail");
    assert.equal(o?.id, "outbound");
    assert.equal(o?.description, "Jump to the next outbound call (failed first)");
    assert.equal(shortcutFor(key("o"), "list"), undefined);
    assert.equal(shortcutFor(key("o"), "other"), undefined);
  });

  for (const s of SHORTCUTS) {
    test(`${s.caps.map((c) => c.join(" ")).join(" / ")} runs "${s.description}" in ${s.scope === "any" ? "every view" : s.scope === "requests" ? "the list and the detail only" : `the ${s.scope} only`}`, () => {
      const calls = bindAll();
      for (const view of views) {
        for (const k of s.keys) {
          calls.length = 0;
          const e = key(k, { shiftKey: s.shift === true || k === "?" || k === "G" });
          const fired = dispatch(e, { view, dialogOpen: false });
          const want = inScope(s.scope, view);
          // Outside its scope a key runs nothing, or the one shortcut that view gives it (j and k step a detail).
          const other = want ? undefined : shortcutFor(e, view);
          assert.notEqual(other?.id, s.id);
          assert.equal(fired, want || other !== undefined, `${k} in ${view}`);
          assert.deepEqual(calls, want ? [{ id: s.id, key: k }] : other ? [{ id: other.id, key: k }] : [], `${k} in ${view}`);
        }
      }
    });
  }

  test("Shift S is the load view and s alone toggles Slow; S without Shift (Caps Lock) is neither", () => {
    assert.equal(shortcutFor(key("S", { shiftKey: true }), "list")?.id, "load");
    assert.equal(shortcutFor(key("s"), "list")?.id, "slow");
    assert.equal(shortcutFor(key("S"), "list"), undefined);
    assert.equal(shortcutFor(key("s"), "detail"), undefined);
  });

  test("a key with no bound handler does nothing, and a handler that declines leaves the key to the browser", () => {
    assert.equal(dispatch(key("j"), { view: "list", dialogOpen: false }), false);
    unbind = bind({ open: () => false, move: () => undefined });
    assert.equal(dispatch(key("Enter"), { view: "list", dialogOpen: false }), false);
    assert.equal(dispatch(key("j"), { view: "list", dialogOpen: false }), true);
    assert.equal(dispatch(key("x"), { view: "list", dialogOpen: false }), false);
  });

  test("unbinding takes back only its own handlers", () => {
    const calls: string[] = [];
    const first = bind({ pause: () => void calls.push("first") });
    const second = bind({ pause: () => void calls.push("second") });
    first();
    dispatch(key("p"), { view: "list", dialogOpen: false });
    second();
    dispatch(key("p"), { view: "list", dialogOpen: false });
    assert.deepEqual(calls, ["second"]);
  });
});

describe("no shortcut fires (NFR-014)", () => {
  const typing: [string, unknown][] = [
    ["an input", { tagName: "INPUT" }],
    ["a search box", { tagName: "input" }],
    ["a textarea", { tagName: "TEXTAREA" }],
    ["a select", { tagName: "SELECT" }],
    ["a contenteditable element", { tagName: "DIV", isContentEditable: true }],
  ];
  for (const [what, target] of typing) {
    test(`while focus is in ${what}`, () => {
      const calls = bindAll();
      assert.equal(isTextField(target), true);
      for (const s of SHORTCUTS) for (const k of s.keys) dispatch(key(k, { target, shiftKey: s.shift === true }), { view: "list", dialogOpen: false });
      assert.deepEqual(calls, []);
    });
  }

  test("while a dialog is open, the overlay included", () => {
    const calls = bindAll();
    for (const s of SHORTCUTS) for (const k of s.keys) dispatch(key(k, { shiftKey: s.shift === true }), { view: "list", dialogOpen: true });
    assert.deepEqual(calls, []);
  });

  for (const mod of ["ctrlKey", "metaKey", "altKey"] as const) {
    test(`with ${mod.replace("Key", "")} held`, () => {
      const calls = bindAll();
      for (const k of ["j", "e", "f", "s", "/", "?", "p"]) dispatch(key(k, { [mod]: true }), { view: "list", dialogOpen: false });
      assert.deepEqual(calls, []);
    });
  }

  test("when another handler already took the key", () => {
    const calls = bindAll();
    dispatch(key("j", { defaultPrevented: true }), { view: "list", dialogOpen: false });
    assert.deepEqual(calls, []);
  });

  test("but a button, a checkbox's label or the page itself is not a text field", () => {
    for (const target of [body, { tagName: "BUTTON" }, { tagName: "SUMMARY" }, null, undefined, "x"]) assert.equal(isTextField(target), false);
  });
});

describe("e, the next error (REQ-015 criterion 1, the TUI's nextError)", () => {
  // Rows: 0 ok, 1 error, 2 ok, 3 error, 4 ok.
  const errors = [false, true, false, true, false];
  const isErr = (i: number) => errors[i]!;

  test("selects the next error below the current row", () => {
    assert.equal(nextErrorIndex(5, isErr, 0), 1);
    assert.equal(nextErrorIndex(5, isErr, 1), 3);
    assert.equal(nextErrorIndex(5, isErr, 2), 3);
  });

  test("wraps round to the top", () => {
    assert.equal(nextErrorIndex(5, isErr, 3), 1);
    assert.equal(nextErrorIndex(5, isErr, 4), 1);
  });

  test("with nothing selected, starts at the first row", () => {
    assert.equal(nextErrorIndex(5, isErr, -1), 1);
    assert.equal(nextErrorIndex(2, () => true, -1), 0);
  });

  test("with the selected row the only error, stays on it", () => {
    assert.equal(nextErrorIndex(3, (i) => i === 2, 2), 2);
  });

  test("with no error in view, finds none (-1): nothing moves and 'No errors in view' is announced", () => {
    assert.equal(nextErrorIndex(5, () => false, 2), -1);
    assert.equal(nextErrorIndex(0, () => true, -1), -1);
  });
});

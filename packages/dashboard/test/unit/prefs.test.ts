// The theme follows the operating system until the developer picks dark or light, and the choice is
// remembered in this browser under rewynd.theme (AC-3, NFR-015).

import assert from "node:assert/strict";
import { describe, test } from "node:test";
import { applyTheme, nextTheme, readTheme, saveTheme, THEME_KEY, type PrefStorage } from "../../src/state/prefs.ts";

function memoryStorage(initial: Record<string, string> = {}) {
  const items = new Map(Object.entries(initial));
  const storage: PrefStorage = {
    getItem: (k) => items.get(k) ?? null,
    setItem: (k, v) => void items.set(k, v),
    removeItem: (k) => void items.delete(k),
  };
  return { storage, items };
}

const throwing: PrefStorage = {
  getItem: () => {
    throw new Error("SecurityError: storage is disabled");
  },
  setItem: () => {
    throw new Error("QuotaExceededError");
  },
  removeItem: () => {
    throw new Error("SecurityError: storage is disabled");
  },
};

describe("theme preference", () => {
  test("the key is rewynd.theme", () => {
    assert.equal(THEME_KEY, "rewynd.theme");
  });

  test("with nothing remembered the theme follows the system", () => {
    assert.equal(readTheme(memoryStorage().storage), "system");
    assert.equal(readTheme(null), "system");
  });

  test("a remembered dark or light choice is read back; anything else is the system's", () => {
    assert.equal(readTheme(memoryStorage({ [THEME_KEY]: "dark" }).storage), "dark");
    assert.equal(readTheme(memoryStorage({ [THEME_KEY]: "light" }).storage), "light");
    for (const junk of ["system", "Dark", "mocha", "", "<script>"]) assert.equal(readTheme(memoryStorage({ [THEME_KEY]: junk }).storage), "system");
  });

  test("dark and light are remembered; system forgets the choice", () => {
    const { storage, items } = memoryStorage();
    saveTheme("dark", storage);
    assert.equal(items.get(THEME_KEY), "dark");
    saveTheme("light", storage);
    assert.equal(items.get(THEME_KEY), "light");
    saveTheme("system", storage);
    assert.equal(items.has(THEME_KEY), false);
    assert.deepEqual([...items.keys()], [], "nothing but the theme is stored");
  });

  test("storage that refuses access neither breaks reading nor saving", () => {
    assert.equal(readTheme(throwing), "system");
    assert.doesNotThrow(() => saveTheme("dark", throwing));
    assert.doesNotThrow(() => saveTheme("system", throwing));
  });

  test("the control cycles dark → light → system → dark", () => {
    assert.equal(nextTheme("dark"), "light");
    assert.equal(nextTheme("light"), "system");
    assert.equal(nextTheme("system"), "dark");
  });

  test("a manual choice pins data-theme on <html>; system clears it so prefers-color-scheme applies", () => {
    const attrs = new Map<string, string>();
    const root = { setAttribute: (k: string, v: string) => void attrs.set(k, v), removeAttribute: (k: string) => void attrs.delete(k) };
    applyTheme("dark", root);
    assert.equal(attrs.get("data-theme"), "dark");
    applyTheme("light", root);
    assert.equal(attrs.get("data-theme"), "light");
    applyTheme("system", root);
    assert.equal(attrs.has("data-theme"), false);
  });
});

// Browser preferences (REQ-016 criterion 3, NFR-015). The theme is kept in localStorage under
// rewynd.theme: "dark" (Catppuccin Mocha), "light" (AA-adjusted Latte), or absent for "system",
// which follows the operating system's prefers-color-scheme through tokens.css alone. The last
// service selection is kept under rewynd.services, as a JSON array of names.

import { signal } from "@preact/signals";

export type ThemePref = "system" | "dark" | "light";

export const THEME_KEY = "rewynd.theme";

/** The order the theme control cycles through: dark → light → system → dark. */
const cycle: readonly ThemePref[] = ["dark", "light", "system"];

export function nextTheme(p: ThemePref): ThemePref {
  return cycle[(cycle.indexOf(p) + 1) % cycle.length]!;
}

/** The parts of Web Storage this module uses. */
export type PrefStorage = Pick<Storage, "getItem" | "setItem" | "removeItem">;

// localStorage can be missing (outside a browser) or throw on access (storage disabled); the
// dashboard then works without remembering the choice.
function browserStorage(): PrefStorage | null {
  try {
    return globalThis.localStorage ?? null;
  } catch {
    return null;
  }
}

export function readTheme(storage: PrefStorage | null = browserStorage()): ThemePref {
  try {
    const v = storage?.getItem(THEME_KEY);
    return v === "dark" || v === "light" ? v : "system";
  } catch {
    return "system";
  }
}

export function saveTheme(p: ThemePref, storage: PrefStorage | null = browserStorage()): void {
  try {
    if (p === "system") storage?.removeItem(THEME_KEY);
    else storage?.setItem(THEME_KEY, p);
  } catch {
    // Not remembered; the choice still applies to this page.
  }
}

/** applyTheme marks <html> with data-theme for a manual choice and clears it for "system". */
export function applyTheme(p: ThemePref, root: Pick<Element, "setAttribute" | "removeAttribute"> = document.documentElement): void {
  if (p === "system") root.removeAttribute("data-theme");
  else root.setAttribute("data-theme", p);
}

export const theme = signal<ThemePref>(readTheme());

/** setTheme applies a choice now and remembers it in this browser. */
export function setTheme(p: ThemePref): void {
  theme.value = p;
  saveTheme(p);
  applyTheme(p);
}

export const SERVICES_KEY = "rewynd.services";

/** readServices is the remembered service selection: the strings of a JSON array, else none. */
export function readServices(storage: PrefStorage | null = browserStorage()): string[] {
  try {
    const v: unknown = JSON.parse(storage?.getItem(SERVICES_KEY) ?? "[]");
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : [];
  } catch {
    return [];
  }
}

/** saveServices remembers a service selection in this browser. */
export function saveServices(names: readonly string[], storage: PrefStorage | null = browserStorage()): void {
  try {
    storage?.setItem(SERVICES_KEY, JSON.stringify(names));
  } catch {
    // Not remembered; the selection still applies to this page.
  }
}

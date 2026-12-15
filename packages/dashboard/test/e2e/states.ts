// What the connection specs (REWYND-020) do to a real core besides stopping it: make its database
// unreadable, hold its write lock as a busy writer would, and check a page with axe.
//
// A running core keeps its database open, so a file replaced by rename or made unreadable with
// chmod 000 never reaches it. What does: the file's own bytes replaced with non-database bytes once
// the WAL is checkpointed into it, and then any write, which makes every connection read the file
// again. The core then answers head with 503 store-unavailable, "file is not a database (26)".

import AxeBuilder from "@axe-core/playwright";
import { expect, type Page } from "@playwright/test";
import { randomBytes } from "node:crypto";
import { openSync, closeSync, fstatSync, writeSync } from "node:fs";
import type { Core } from "./core.ts";
import { http, send } from "./otlp.ts";

/** sqlite opens a connection to the core's database, as another program would. */
async function sqlite(path: string) {
  const { DatabaseSync } = await import("node:sqlite");
  return new DatabaseSync(path);
}

/**
 * makeUnreadable replaces the database file's bytes with non-database bytes, in place, after
 * checkpointing the WAL into it, then sends one export: the core's next reads find no database.
 */
export async function makeUnreadable(core: Core): Promise<void> {
  const db = await sqlite(core.db);
  db.exec("PRAGMA wal_checkpoint(TRUNCATE)");
  db.close();
  const fd = openSync(core.db, "r+");
  try {
    writeSync(fd, randomBytes(fstatSync(fd).size), 0, undefined, 0);
  } finally {
    closeSync(fd);
  }
  // The export fails (the store cannot be read); what matters is that it made the core read again.
  await send(core.otlp, [http({ path: "/api/after-the-damage" })]).catch(() => undefined);
}

/**
 * holdWriteLock takes the database's write lock from another connection (BEGIN IMMEDIATE) for ms,
 * as a CLI clear or a second writer would, then lets it go.
 */
export async function holdWriteLock(core: Core, ms: number, during: () => Promise<void>): Promise<void> {
  const db = await sqlite(core.db);
  db.exec("PRAGMA busy_timeout = 5000");
  db.exec("BEGIN IMMEDIATE");
  try {
    await Promise.all([during(), new Promise((r) => setTimeout(r, ms))]);
  } finally {
    db.exec("ROLLBACK");
    db.close();
  }
}

/** expectAxeClean fails on any serious or critical WCAG 2.2 A/AA violation (NFR-014), leaving out the elements exclude selects. */
export async function expectAxeClean(page: Page, what: string, exclude: string[] = []): Promise<void> {
  const axe = new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]);
  for (const selector of exclude) axe.exclude(selector);
  const result = await axe.analyze();
  const bad = result.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
  expect(bad.map((v) => `${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(" ")).join(", ")})`), what).toEqual([]);
}

/** apiCalls records every dashboard API request the page makes from now on, with when it was made. */
export function apiCalls(page: Page): { path: string; at: number }[] {
  const calls: { path: string; at: number }[] = [];
  page.on("request", (r) => {
    const u = new URL(r.url());
    if (u.pathname.startsWith("/api/")) calls.push({ path: u.pathname + u.search, at: Date.now() });
  });
  return calls;
}

/** setVisibility makes the page report itself hidden or visible, as switching tabs does, and tells it. */
export async function setVisibility(page: Page, state: "hidden" | "visible"): Promise<void> {
  await page.evaluate((s) => {
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => s });
    Object.defineProperty(document, "hidden", { configurable: true, get: () => s === "hidden" });
    document.dispatchEvent(new Event("visibilitychange"));
  }, state);
}

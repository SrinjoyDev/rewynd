// REWYND-025 in the browser: baselines saved, compared and deleted from the load view, against a
// real core seeded through OTLP with the load buffer (otlp.ts loadMix) and the real `rewynd` CLI on
// the same data directory. A dashboard save is the file `rewynd stats --baseline` reads (AC-1); a
// taken name is replaced only after confirming, and the CLI's own --save still overwrites silently
// (AC-2); the comparison equals `rewynd stats --baseline <name> --json` cell for cell and row for
// row (AC-3); a scope mismatch names both scopes and can be aligned (AC-4); the list holds every
// snapshot file, a CLI name read-only and a broken file unreadable (AC-5); a delete is what the CLI
// then misses, a failed one keeps the file, and the baseline compared with is in the address (AC-6).
// Axe runs on every dialog and panel.

import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page, type Response } from "@playwright/test";
import { chmodSync, existsSync, mkdirSync, readdirSync, readFileSync, rmSync, utimesSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { CompareResponse, StatsDiff } from "../../src/api/types.ts";
import { compareCells, compareRow } from "../../src/logic/baselines.ts";
import { startCore, type Core } from "./core.ts";
import { flowsIn, http, loadMix, ms, send, type Story } from "./otlp.ts";

const SLASH = "Slashes and “..” are not allowed — the name becomes one file inside snapshots/.";
const SPACE = "Spaces are not allowed — use - or _ instead.";
const START = "Start with a letter or a digit.";
const OTHER = "Use only letters, digits, “.”, “_” and “-”.";

let core: Core;

test.beforeAll(async () => {
  core = await startCore();
  const n = flowsIn(loadMix(0n));
  // Ten minutes ago, one flow a second, so the flows each test adds are the newest.
  await send(core.otlp, loadMix((BigInt(Date.now()) - BigInt(n * 1000) - 600_000n) * 1_000_000n));
});

test.afterAll(async () => {
  await core?.stop();
});

// Every test starts with no baselines.
test.beforeEach(() => {
  if (existsSync(snapshots())) chmodSync(snapshots(), 0o700);
  rmSync(snapshots(), { recursive: true, force: true });
});

const snapshots = () => join(core.home, "snapshots");
const fileOf = (name: string) => join(snapshots(), `${name}.json`);
const readSnap = (name: string) => JSON.parse(readFileSync(fileOf(name), "utf8")) as { total: number; scope?: { services?: string[]; last?: number }; saved_at?: string };

/** rewynd runs the CLI on the test core's data directory and expects it to succeed. */
function rewynd(...args: string[]): { stdout: string; stderr: string } {
  const r = core.cli(args, "");
  expect(r.code, r.out).toBe(0);
  return r;
}

/** cliDiff is `rewynd stats [flags] --baseline <name> --json`. */
const cliDiff = (name: string, ...flags: string[]): StatsDiff => JSON.parse(rewynd("stats", ...flags, "--baseline", name, "--json").stdout) as StatsDiff;

/**
 * afterFix is "after the change" for the comparison: 100 flows, so they are the whole last 100. GET
 * /api/users lost its N+1 and is faster (changed, better), GET /api/feed is slower (changed,
 * worse), POST /api/exports is new and fails 2 in 20, and every other endpoint of the last 100 is
 * gone.
 */
function afterFix(): Story[] {
  const start = BigInt(Date.now()) * 1_000_000n - ms(20_000);
  const out: Story[] = [];
  for (let i = 0; i < 100; i++) {
    const at = start + ms(i * 100);
    if (i % 5 === 0) out.push(http({ method: "GET", path: "/api/feed", route: "/api/feed", queries: 3, durMs: 120 + (i % 7), start: at }));
    else if (i % 5 === 1) out.push(http({ method: "POST", path: "/api/exports", route: "/api/exports", status: i % 50 === 1 ? 500 : 201, durMs: 64, start: at }));
    else out.push(http({ method: "GET", path: "/api/users", route: "/api/users", queries: 1, durMs: 30 + (i % 9), start: at }));
  }
  return out;
}

async function openLoad(page: Page, path = "/load"): Promise<void> {
  await page.goto(new URL(path, core.url).href);
  await expect(page.getByTestId("load-tiles")).toBeVisible();
}

async function expectAxeClean(page: Page, what: string): Promise<void> {
  const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  const bad = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
  expect(bad.map((v) => `${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(" ")).join(", ")})`), what).toEqual([]);
}

const isSave = (r: Response) => new URL(r.url()).pathname === "/api/v1/baselines" && r.request().method() === "POST";
const isCompare = (name: string, query: string) => (r: Response) => {
  const u = new URL(r.url());
  return u.pathname === `/api/v1/baselines/${encodeURIComponent(name)}/compare` && u.search === (query === "" ? "" : `?${query}`) && r.request().method() === "GET";
};

/** compareAfter does act and resolves with the comparison the page then fetched. */
async function compareAfter(page: Page, name: string, query: string, act: () => Promise<unknown>): Promise<CompareResponse> {
  const answer = page.waitForResponse(isCompare(name, query));
  await act();
  const res = await answer;
  expect(res.status()).toBe(200);
  return (await res.json()) as CompareResponse;
}

/** expectPanelEquals checks every cell and endpoint row of the compare panel against the CLI's diff. */
async function expectPanelEquals(page: Page, cli: StatsDiff): Promise<void> {
  for (const cell of compareCells(cli)) {
    await expect(page.getByTestId(`cmp-${cell.id}-vals`), cell.id).toHaveText(`${cell.base} → ${cell.cur}`);
    const d = page.getByTestId(`cmp-${cell.id}-delta`);
    await expect(d, cell.id).toHaveText(cell.delta.text);
    await expect(d, cell.id).toHaveClass(`delta ${cell.delta.judgement}`);
  }
  const rows = page.getByTestId("cmp-row");
  await expect(rows).toHaveCount(cli.endpoints.length);
  for (const [i, e] of cli.endpoints.entries()) {
    const r = compareRow(e);
    await expect(rows.nth(i).locator("td"), r.endpoint).toHaveText([r.service ? `${r.endpoint} ${r.service}` : r.endpoint, r.change, r.baseP95, r.curP95, r.delta?.text ?? "", r.errors]);
  }
}

const field = (page: Page) => page.locator("#save-name");

test.describe("save (AC-1, AC-2)", () => {
  test("AC-1: Save baseline… opens a modal dialog with the name field focused; every invalid name is refused inline with its reason and nothing is written", async ({ page }) => {
    const posts: string[] = [];
    page.on("request", (r) => {
      if (r.method() === "POST" && new URL(r.url()).pathname === "/api/v1/baselines") posts.push(r.postData() ?? "");
    });
    await openLoad(page);
    await page.getByTestId("load-save-baseline").click();
    const dlg = page.getByTestId("ov-save");
    await expect(dlg).toBeVisible();
    expect(await dlg.evaluate((d) => d.matches(":modal"))).toBe(true);
    await expect(field(page)).toBeFocused();
    await expect(page.getByTestId("save-scope")).toHaveText("whole buffer · all services");
    await expect(field(page)).toHaveAttribute("aria-describedby", "save-hint save-err");
    await expect(page.getByTestId("save-err")).toHaveAttribute("role", "alert");

    const refusals: [string, string][] = [
      ["", "Enter a name."],
      [".hidden", START],
      ["-x", START],
      ["_x", START],
      ["../x", SLASH],
      ["..", SLASH],
      ["a/b", SLASH],
      ["a\\b", SLASH],
      ["before v2", SPACE],
      ["a".repeat(65), "Use at most 64 characters (65 now)."],
      ["before!", OTHER],
    ];
    for (const [name, why] of refusals) {
      await field(page).fill(name);
      await field(page).press("Enter");
      await expect(page.getByTestId("save-err"), name).toHaveText(`${why} Nothing was written.`);
      await expect(field(page), name).toHaveAttribute("aria-invalid", "true");
      await expect(field(page), name).toBeFocused();
      await expect(page.getByTestId("save-path"), name).toHaveText("snapshots/<name>.json");
      await expect(dlg).toBeVisible();
    }
    await expectAxeClean(page, "the save dialog refusing a name");
    expect(posts, "no refused name reaches the server").toEqual([]);
    expect(existsSync(snapshots()) ? readdirSync(snapshots()) : [], "nothing was written").toEqual([]);

    // A valid name clears the refusal and names its file; Esc closes, and focus returns to Save baseline….
    await field(page).fill("before");
    await expect(page.getByTestId("save-err")).toHaveText("");
    await expect(field(page)).not.toHaveAttribute("aria-invalid", "true");
    await expect(page.getByTestId("save-path")).toHaveText("snapshots/before.json");
    await page.keyboard.press("Escape");
    await expect(dlg).toBeHidden();
    await expect(page.getByTestId("load-save-baseline")).toBeFocused();
    expect(posts).toEqual([]);
  });

  test("AC-1: a valid name saves snapshots/<name>.json with its scope and saved time, says so, lists it first, and rewynd stats --baseline then prints the delta", async ({ page }) => {
    await openLoad(page, "/load?last=100");
    await expect(page.getByTestId("scope-sum")).toHaveText("last 100 flows · all services · 100 flows");
    await page.getByTestId("load-save-baseline").click();
    await expect(page.getByTestId("save-scope")).toHaveText("last 100 flows · all services");
    await field(page).fill("before");
    const saved = page.waitForResponse(isSave);
    await page.getByTestId("save-submit").click();
    const res = await saved;
    expect(res.status()).toBe(201);
    const sent = res.request();
    expect(await sent.headerValue("x-rewynd-token")).toMatch(/^[0-9a-f]{64}$/);
    expect(await sent.headerValue("content-type")).toBe("application/json");
    expect(JSON.parse(sent.postData() ?? "")).toEqual({ name: "before", last: 100 });

    await expect(page.getByTestId("ov-save")).toBeHidden();
    await expect(page.getByTestId("toast")).toHaveText("Saved baseline ‘before’ — snapshots/before.json");
    await expect(page.getByTestId("toast")).toHaveAttribute("role", "status");
    await expect(page.getByTestId("load-save-baseline")).toBeFocused();

    const snap = readSnap("before");
    expect(snap.scope).toEqual({ last: 100 });
    expect(snap.total).toBe(100);
    expect(Math.abs(Date.now() - Date.parse(snap.saved_at ?? ""))).toBeLessThan(60_000);

    const first = page.getByTestId("base-row").first();
    await expect(first.locator(".base-name")).toHaveText("before.json");
    await expect(first.locator(".base-meta")).toHaveText("saved just now · last 100 flows · all services");
    await expect(page.getByTestId("load-base").locator("option")).toHaveText(["No baseline", "before"]);

    const text = rewynd("stats", "--last", "100", "--baseline", "before");
    expect(text.stdout).toContain('baseline "before" (100 flows)  ->  current (100 flows)');
    expect(text.stdout).toMatch(/latency {3}p50 .+ -> .+ {3}p95 .+ -> .+ {3}p99 .+ -> /);
    expect(text.stderr, "the same scope, so no warning").toBe("");
    expect(cliDiff("before", "--last", "100").base.total).toBe(100);
  });

  test("AC-2: a taken name asks “Replace baseline ‘before’?”; Keep it returns to the dialog with the name kept and writes nothing; Replace overwrites", async ({ page }) => {
    rewynd("stats", "--last", "100", "--save", "before");
    const answers: [number, unknown][] = [];
    page.on("response", (r) => {
      if (isSave(r)) answers.push([r.status(), JSON.parse(r.request().postData() ?? "null")]);
    });
    await openLoad(page, "/load?last=50");
    await page.getByTestId("load-save-baseline").click();
    await field(page).fill("before");
    await field(page).press("Enter");

    const replace = page.getByTestId("ov-replace");
    await expect(replace).toBeVisible();
    await expect(page.getByTestId("ov-save")).toBeHidden();
    await expect(replace).toHaveAttribute("role", "alertdialog");
    await expect(replace.locator("h2")).toHaveText("Replace baseline ‘before’?");
    await expect(replace.locator(".dlg-note")).toHaveText("It was saved just now. Its figures will be overwritten with the current ones; the CLI reads the new file from now on.");
    await expect(page.getByTestId("replace-keep")).toBeFocused();
    await expectAxeClean(page, "the replace dialog");

    await page.getByTestId("replace-keep").click();
    await expect(replace).toBeHidden();
    await expect(page.getByTestId("ov-save")).toBeVisible();
    await expect(field(page)).toHaveValue("before");
    await expect(field(page)).toBeFocused();
    expect(readSnap("before").scope, "kept: nothing written").toEqual({ last: 100 });

    await field(page).press("Enter");
    await expect(replace).toBeVisible();
    const replaced = page.waitForResponse((r) => isSave(r) && r.status() === 200);
    await page.getByTestId("replace-confirm").click();
    await replaced;
    await expect(replace).toBeHidden();
    await expect(page.getByTestId("toast")).toHaveText("Saved baseline ‘before’ — snapshots/before.json");
    await expect(page.getByTestId("load-save-baseline")).toBeFocused();
    const snap = readSnap("before");
    expect(snap.scope).toEqual({ last: 50 });
    expect(snap.total).toBe(50);
    expect(answers).toEqual([
      [409, { name: "before", last: 50 }],
      [409, { name: "before", last: 50 }],
      [200, { name: "before", last: 50, replace: true }],
    ]);
    await expect(page.getByTestId("base-row").first().locator(".base-meta")).toHaveText("saved just now · last 50 flows · all services");
  });

  test("AC-2: Esc on the replace dialog writes nothing and returns focus to Save baseline…", async ({ page }) => {
    rewynd("stats", "--last", "100", "--save", "before");
    await openLoad(page);
    await page.getByTestId("load-save-baseline").click();
    await field(page).fill("before");
    await field(page).press("Enter");
    await expect(page.getByTestId("ov-replace")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByTestId("ov-replace")).toBeHidden();
    await expect(page.getByTestId("ov-save")).toBeHidden();
    await expect(page.getByTestId("load-save-baseline")).toBeFocused();
    expect(readSnap("before").scope).toEqual({ last: 100 });
  });

  test("AC-2: the CLI's own rewynd stats --save still overwrites a baseline silently", async ({ page }) => {
    await openLoad(page, "/load?last=100");
    await page.getByTestId("load-save-baseline").click();
    await field(page).fill("before");
    const saved = page.waitForResponse(isSave);
    await field(page).press("Enter");
    expect((await saved).status()).toBe(201);
    expect(readSnap("before").scope).toEqual({ last: 100 });

    const run = core.cli(["stats", "--save", "before"], "");
    expect(run.code, run.out).toBe(0);
    expect(run.stderr).toBe('saved snapshot "before"\n');
    const snap = readSnap("before");
    expect(snap.scope, "the whole buffer, written over the dashboard's file without asking").toBeUndefined();
    expect(snap.total).toBe(JSON.parse(rewynd("stats", "--json").stdout).total);
    // The page reads the list again when the Compare with control takes focus.
    await page.getByTestId("load-base").focus();
    await expect(page.getByTestId("base-row").first().locator(".base-meta")).toHaveText("saved just now · whole buffer · all services (no scope recorded)");
  });
});

test.describe("compare (AC-3, AC-4)", () => {
  test("AC-3: after a dashboard save, the comparison equals rewynd stats --baseline <name> --json in every cell and endpoint row; better and worse are words; Stop comparing leaves compare mode", async ({ page }) => {
    await openLoad(page, "/load?last=100");
    await page.getByTestId("load-save-baseline").click();
    await field(page).fill("before");
    const saved = page.waitForResponse(isSave);
    await field(page).press("Enter");
    expect((await saved).status()).toBe(201);
    await page.close();

    await send(core.otlp, afterFix());
    const p = await page.context().newPage();
    await openLoad(p, "/load?last=100");
    const api = await compareAfter(p, "before", "last=100", () => p.getByTestId("load-base").selectOption("before"));
    const cli = cliDiff("before", "--last", "100");
    expect(api.diff).toEqual(cli);
    expect(api.scope_mismatch).toBe(false);
    await expect(p).toHaveURL(`${core.url}load?last=100&baseline=before`);

    const panel = p.getByTestId("load-compare");
    await expect(panel.locator("h2")).toHaveText("Compared with before");
    await expectPanelEquals(p, cli);
    // The change this traffic made: GET /api/users faster, GET /api/feed slower, POST /api/exports new, the rest gone.
    const changeOf = (e: string) => p.getByTestId("cmp-row").filter({ has: p.locator("td:first-child", { hasText: new RegExp(`^${e}$`) }) });
    await expect(changeOf("GET /api/users").locator(".chg")).toHaveText("changed");
    await expect(changeOf("GET /api/users").locator(".delta")).toHaveText(/ · better$/);
    await expect(changeOf("GET /api/feed").locator(".delta")).toHaveText(/ · worse$/);
    await expect(changeOf("POST /api/exports").locator(".chg")).toHaveText("new");
    await expect(changeOf("POST /api/orders").locator(".chg")).toHaveText("gone");
    await expect(p.getByTestId("cmp-p95-delta")).toHaveText(/ · better$/);
    await expect(p.getByTestId("cmp-error-rate-delta")).toHaveText(/^\u2212\d+\.\d pp · better$/);
    await expect(p.getByTestId("cmp-throughput-delta"), "throughput carries no judgement").toHaveText(/^[+\u2212]\d+\.\d\d req\/s$/);
    await expect(p.getByTestId("cmp-throughput-delta")).toHaveClass("delta neutral");
    await expect(panel.locator(".sec-note")).toHaveText(
      "Lower latency and error rate are marked better; throughput carries no judgement — more requests can mean more load or a faster system. Same figures as rewynd stats --baseline before --json.",
    );
    await expectAxeClean(p, "the compare panel");

    await panel.getByRole("button", { name: "Stop comparing" }).click();
    await expect(panel).toBeHidden();
    await expect(p).toHaveURL(`${core.url}load?last=100`);
    await expect(p.getByTestId("load-base")).toHaveValue("");
    await expect(p.getByTestId("load-tiles")).toBeVisible();
  });

  test("AC-4: a baseline of another scope is named beside the current one, and “Use the baseline's scope” aligns them", async ({ page }) => {
    rewynd("stats", "--last", "100", "--save", "before");
    await page.goto(new URL("/load", core.url).href);
    const api = await compareAfter(page, "before", "", () => page.getByTestId("load-base").selectOption("before"));
    expect(api.scope_mismatch).toBe(true);
    const cli = core.cli(["stats", "--baseline", "before", "--json"], "");
    expect(cli.stderr).toMatch(/^warning: baseline "before" covers .* but this run covers /);
    expect(api.diff).toEqual(JSON.parse(cli.stdout));

    const banner = page.getByTestId("load-mismatch");
    await expect(banner).toHaveAttribute("role", "status");
    await expect(banner.locator(".banner-text")).toHaveText(
      "Scopes differ: baseline “before” covers the last 100 flows, all services; now: whole buffer, all services. Deltas compare different windows.",
    );
    await expectAxeClean(page, "the scope-mismatch banner");

    const aligned = await compareAfter(page, "before", "last=100", () => banner.getByRole("button", { name: "Use the baseline's scope" }).click());
    expect(aligned.scope_mismatch).toBe(false);
    expect(aligned.current_scope).toEqual({ last: 100 });
    await expect(banner).toBeHidden();
    await expect(page.getByTestId("load-scope-last")).toHaveValue("100");
    await expect(page).toHaveURL(`${core.url}load?last=100&baseline=before`);
    await expect(page.getByTestId("scope-sum")).toHaveText("last 100 flows · all services · 100 flows");
    expect(aligned.diff).toEqual(cliDiff("before", "--last", "100"));
  });

  test("AC-4: a baseline an older CLI saved without a scope counts as the whole buffer and all services", async ({ page }) => {
    // rewynd v0.2.1's format: the stats alone, no scope and no saved time.
    mkdirSync(snapshots(), { recursive: true, mode: 0o700 });
    writeFileSync(fileOf("legacy"), rewynd("stats", "--json").stdout, { mode: 0o600 });
    await page.goto(new URL("/load?last=100&baseline=legacy", core.url).href);
    const banner = page.getByTestId("load-mismatch");
    await expect(banner.locator(".banner-text")).toHaveText(
      "Scopes differ: baseline “legacy” covers the whole buffer, all services; now: last 100 flows, all services. Deltas compare different windows.",
    );
    await expect(page.getByTestId("base-row").filter({ hasText: "legacy.json" }).locator(".base-meta")).toHaveText(
      "saved just now · whole buffer · all services (no scope recorded)",
    );
    const aligned = await compareAfter(page, "legacy", "", () => banner.getByRole("button", { name: "Use the baseline's scope" }).click());
    expect(aligned.scope_mismatch).toBe(false);
    await expect(banner).toBeHidden();
    await expect(page.getByTestId("load-scope-last")).toHaveValue("");
    await expect(page).toHaveURL(`${core.url}load?baseline=legacy`);
    expect(aligned.diff).toEqual(cliDiff("legacy"));
  });
});

test.describe("the list and delete (AC-5, AC-6)", () => {
  /** listFiles writes the list's three kinds: before (the dashboard may write it), Nightly run (the CLI's, read-only), broken.json (no snapshot). */
  function listFiles(): void {
    rewynd("stats", "--save", "Nightly run");
    const nightly = JSON.parse(readFileSync(fileOf("Nightly run"), "utf8")) as Record<string, unknown>;
    nightly.saved_at = new Date(Date.now() - 2 * 3600_000 - 60_000).toISOString().replace(/\.\d+Z$/, "Z");
    writeFileSync(fileOf("Nightly run"), JSON.stringify(nightly, null, 2));
    writeFileSync(fileOf("broken"), "this is not a snapshot\n");
    const old = new Date(Date.now() - 3 * 86400_000 - 3600_000);
    utimesSync(fileOf("broken"), old, old);
    rewynd("stats", "--last", "100", "--save", "before");
  }

  test("AC-5: every snapshot file newest first with its time; a CLI name is comparable but read-only; a broken file is unreadable with comparison disabled", async ({ page }) => {
    listFiles();
    await openLoad(page);
    const rows = page.getByTestId("base-row");
    await expect(rows.locator(".base-name")).toHaveText(["before.json", "Nightly run.json", "broken.json"]);
    await expect(rows.locator(".base-meta")).toHaveText([
      "saved just now · last 100 flows · all services",
      "saved 2 h ago · whole buffer · all services (no scope recorded)",
      "unreadable — not a snapshot file; comparison disabled",
    ]);
    await expect(rows.nth(0).locator(".base-meta")).toHaveAttribute("title", /^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3}$/);

    // before: comparable and deletable; Nightly run: comparable, read-only; broken: deletable, not comparable.
    await expect(rows.nth(0).getByRole("button", { name: "Delete baseline before" })).toBeVisible();
    await expect(rows.nth(1).locator(".ro")).toHaveText("read-only");
    await expect(rows.nth(1).locator(".ro")).toHaveAttribute("title", "Saved by the CLI under a name the dashboard does not write; comparable, not overwritable here");
    await expect(rows.nth(1).getByRole("button", { name: /^Delete/ })).toHaveCount(0);
    await expect(rows.nth(2)).toHaveClass(/\bis-bad\b/);
    await expect(rows.nth(2).getByRole("button", { name: "broken.json" })).toHaveCount(0);
    await expect(rows.nth(2).getByRole("button", { name: "Delete baseline broken" })).toBeVisible();

    const options = page.getByTestId("load-base").locator("option");
    await expect(options).toHaveText(["No baseline", "before", "Nightly run", "broken (unreadable)"]);
    await expect(options.nth(3)).toBeDisabled();
    await expect(page.locator(".bases .sec-note").last()).toHaveText(
      "Shared with rewynd stats --save <name> and --baseline <name>. Saved baselines hold figures only — no payloads — and survive Clear all.",
    );
    await expectAxeClean(page, "the baseline list");

    // Activating a readable name compares with it, as the select does: the CLI's file too.
    const api = await compareAfter(page, "Nightly run", "", () => rows.nth(1).getByRole("button", { name: "Nightly run.json" }).click());
    await expect(page).toHaveURL(`${core.url}load?baseline=Nightly%20run`);
    await expect(page.getByTestId("load-compare").locator("h2")).toHaveText("Compared with Nightly run");
    await expect(rows.nth(1)).toHaveClass(/\bis-active\b/);
    await expect(page.getByTestId("load-base")).toHaveValue("Nightly run");
    const cli = cliDiff("Nightly run");
    expect(api.diff).toEqual(cli);
    await expectPanelEquals(page, cli);
  });

  test("AC-5: with no baselines the list says how to start", async ({ page }) => {
    await openLoad(page);
    await expect(page.getByTestId("bases-empty")).toHaveText("No baselines yet. Save one before a change, then compare after it.");
    await expect(page.getByTestId("load-base").locator("option")).toHaveText(["No baseline"]);
  });

  test("AC-6: delete asks first, naming the file; Delete removes it, ends the comparison, and rewynd stats --baseline then reports no such baseline", async ({ page }) => {
    listFiles();
    const before = rewynd("ls", "--json").stdout;
    await openLoad(page, "/load?last=100&baseline=before");
    await expect(page.getByTestId("load-compare")).toBeVisible();
    const del = page.getByRole("button", { name: "Delete baseline before" });
    await del.click();
    const dlg = page.getByTestId("ov-delete");
    await expect(dlg).toBeVisible();
    await expect(dlg).toHaveAttribute("role", "alertdialog");
    await expect(dlg.locator("h2")).toHaveText("Delete baseline ‘before’?");
    await expect(dlg.locator(".dlg-note")).toHaveText("Removes snapshots/before.json. rewynd stats --baseline will no longer find it. Recorded requests are not affected.");
    await expect(dlg.getByRole("button", { name: "Cancel" })).toBeFocused();
    await expectAxeClean(page, "the delete dialog");

    await dlg.getByRole("button", { name: "Cancel" }).click();
    await expect(dlg).toBeHidden();
    await expect(del).toBeFocused();
    expect(existsSync(fileOf("before"))).toBe(true);

    await del.click();
    const deleted = page.waitForResponse((r) => r.request().method() === "DELETE");
    await page.getByTestId("delete-confirm").click();
    const res = await deleted;
    expect(res.status()).toBe(204);
    expect(new URL(res.url()).pathname).toBe("/api/v1/baselines/before");
    expect(await res.request().headerValue("x-rewynd-token")).toMatch(/^[0-9a-f]{64}$/);
    await expect(dlg).toBeHidden();
    await expect(page.getByTestId("toast")).toHaveText("Deleted baseline ‘before’");
    await expect(page.getByTestId("base-row").locator(".base-name")).toHaveText(["Nightly run.json", "broken.json"]);
    await expect(page.getByTestId("load-compare")).toBeHidden();
    await expect(page).toHaveURL(`${core.url}load?last=100`);
    await expect(page.locator("#h-bases")).toBeFocused();
    expect(existsSync(fileOf("before"))).toBe(false);

    const run = core.cli(["stats", "--baseline", "before"], "");
    expect(run.code).not.toBe(0);
    expect(run.out).toContain('no baseline "before"');
    expect(rewynd("ls", "--json").stdout, "recorded requests are not affected").toBe(before);
  });

  test("AC-6: a failed delete keeps the baseline and says why; one already gone (a retry after a lost answer) is done", async ({ page }) => {
    listFiles();
    await openLoad(page);
    const dlg = page.getByTestId("ov-delete");
    await page.getByRole("button", { name: "Delete baseline before" }).click();
    chmodSync(snapshots(), 0o500);
    try {
      const failed = page.waitForResponse((r) => r.request().method() === "DELETE");
      await page.getByTestId("delete-confirm").click();
      expect((await failed).status()).toBe(500);
      await expect(page.getByTestId("delete-err")).toHaveText(/^The baseline could not be deleted: .*permission denied\.$/);
      await expect(page.getByTestId("delete-err")).toHaveAttribute("role", "alert");
      await expect(dlg).toBeVisible();
      await expectAxeClean(page, "the delete dialog with a failure");
    } finally {
      chmodSync(snapshots(), 0o700);
    }
    expect(existsSync(fileOf("before"))).toBe(true);
    await expect(page.getByTestId("base-row").first().locator(".base-name")).toHaveText("before.json");

    rmSync(fileOf("before"));
    const gone = page.waitForResponse((r) => r.request().method() === "DELETE");
    await page.getByTestId("delete-confirm").click();
    expect((await gone).status()).toBe(404);
    await expect(dlg).toBeHidden();
    await expect(page.getByTestId("toast")).toHaveText("Deleted baseline ‘before’");
    await expect(page.getByTestId("base-row").locator(".base-name")).toHaveText(["Nightly run.json", "broken.json"]);
  });

  test("AC-6: the baseline compared with is in the address, so opening it restores the comparison; one the core does not list, or cannot read, is dropped with the quiet notice", async ({ page }) => {
    listFiles();
    const api = await compareAfter(page, "before", "last=100", () => page.goto(new URL("/load?last=100&baseline=before", core.url).href));
    expect(api.diff).toEqual(cliDiff("before", "--last", "100"));
    await expect(page.getByTestId("load-compare").locator("h2")).toHaveText("Compared with before");
    await expect(page.getByTestId("load-base")).toHaveValue("before");
    await expect(page.getByTestId("load-url-notice")).toHaveCount(0);

    // Choosing another replaces the history entry; it adds none.
    const depth = await page.evaluate(() => history.length);
    await compareAfter(page, "Nightly run", "last=100", () => page.getByTestId("load-base").selectOption("Nightly run"));
    await expect(page).toHaveURL(`${core.url}load?last=100&baseline=Nightly%20run`);
    expect(await page.evaluate(() => history.length)).toBe(depth);

    for (const [name, said] of [
      ["nosuch", "baseline=nosuch"],
      ["broken", "baseline=broken"],
    ] as const) {
      await page.goto(new URL(`/load?baseline=${name}`, core.url).href);
      await expect(page.getByTestId("load-url-notice")).toHaveText(`Ignored 1 filter parameter in the address: ${said}. Showing the figures without it.`);
      await expect(page.getByTestId("load-tiles")).toBeVisible();
      await expect(page.getByTestId("load-compare")).toHaveCount(0);
      await expect(page).toHaveURL(`${core.url}load`);
      await expect(page.getByTestId("load-base")).toHaveValue("");
    }
  });
});

test("the plural fix: one error and one flow are singular in the tiles and the scope summary", async ({ page }) => {
  await send(core.otlp, [http({ method: "POST", path: "/api/orders", route: "/api/orders", status: 500, durMs: 40 })]);
  await openLoad(page, "/load?last=1");
  await expect(page.getByTestId("scope-sum")).toHaveText("last 1 flow · all services · 1 flow");
  await expect(page.getByTestId("tile-error-rate-s")).toHaveText("1 error · 5xx 1 · 4xx 0 · failed jobs 0");
});

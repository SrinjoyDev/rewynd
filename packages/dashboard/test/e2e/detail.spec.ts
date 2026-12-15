// REWYND-021 in the browser: a request's detail against a real core fed through OTLP (and
// core/cmd/eval-seed), compared with the real CLI on the same database. The header and the
// address (AC-1); the problems equal `rewynd diagnose <id> --json` item for item, and Show evidence
// reaches, highlights and focuses each target (AC-2); the detections equal the CLI payload's, a
// duplicate_outbound and a type the dashboard does not know included (AC-3); the waterfall's tree,
// orphans, clamping, collapse and keys (AC-4); the groups equal `rewynd show`'s (AC-5); the span's
// attributes (AC-6); gateway → billing and the service filter (AC-7); find (AC-8); a late OTLP
// batch, a forced prune and a clear (AC-9); j/k and Esc; recorded markup stays text (NFR-005).

import { expect, test, type Locator, type Page } from "@playwright/test";
import { evalSeed, startCore, type Core } from "./core.ts";
import { checkoutOrphan, distributed, emailJob, feedOk, http, lateLog, ordersFailed, pay502, post, repeats, send, usersN1, xss, type Story } from "./otlp.ts";
import { expectAxeClean } from "./states.ts";

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

type Problem = { type: string; summary: string; suggestion?: string };
type Detection = { type: string; severity: string; title: string; summary: string; suggestion?: string; evidence?: Record<string, unknown> };
type Shown = { id: string; trace_id: string; method: string; path: string; route?: string; status_code: number; duration_ms: number; service?: string; kind?: string; error: boolean; started_at: number; detections?: Detection[] };

const show = (id: string): Shown => JSON.parse(core.cli(["show", id, "--json"]).stdout) as Shown;
const diagnose = (id: string): Problem[] => (JSON.parse(core.cli(["diagnose", id, "--json"]).stdout) as { problems: Problem[] | null }).problems ?? [];
const short = (s: Story) => s.traceId.slice(0, 8);

/** openDetail opens a request's detail by its address and waits for its header. */
async function openDetail(page: Page, id: string): Promise<void> {
  await page.goto(`${core.url}requests/${id}`);
  await expect(page.getByTestId("det-header")).toBeVisible();
}

const rowsOf = (page: Page) => page.getByTestId("wf").locator('[role="treeitem"]');
const rowNamed = (page: Page, name: string | RegExp) => rowsOf(page).filter({ has: page.locator(".wf-label", { hasText: name }) });

/** The CLI's dur(): whole ms below 1 s, else seconds with two decimals. */
const dur = (ms: number) => (ms >= 1000 ? `${(ms / 1000).toFixed(2)}s` : `${Math.round(ms)}ms`);

test.describe("AC-1: the header and the address", () => {
  test("AC-1: opened from the list, the header shows method, path, status, duration, entry service, local start with ms, the full trace id with a copy control; the address reads /requests/<short id>", async ({ page }) => {
    core = await startCore();
    const o = ordersFailed();
    await send(core.otlp, [o]);
    await page.goto(core.url);
    await page.locator('[role="row"]').filter({ hasText: "/api/orders" }).click();
    await expect(page).toHaveURL(`${core.url}requests/${short(o)}`);
    const cli = show(short(o));
    const h = page.getByTestId("det-header");
    await expect(h.getByRole("heading", { level: 1 })).toHaveText(`${cli.method} ${cli.path}`);
    await expect(page.getByTestId("det-status")).toHaveText(String(cli.status_code));
    await expect(page.getByTestId("det-dur")).toHaveText(dur(cli.duration_ms));
    await expect(page.getByTestId("det-entry")).toHaveText(cli.service!);
    const started = await page.evaluate((ns) => {
      const d = new Date(Math.floor(ns / 1e6));
      const p = (n: number, w = 2) => String(n).padStart(w, "0");
      return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}.${p(d.getMilliseconds(), 3)}`;
    }, cli.started_at);
    await expect(page.getByTestId("det-started")).toContainText(started);
    await expect(page.getByTestId("det-started")).toContainText(/\(\d+s ago\)/);
    await expect(page.getByTestId("det-trace")).toContainText(cli.trace_id);
    await expect(page.getByRole("button", { name: "Copy full trace id" })).toBeVisible();
    await expect(page.getByTestId("det-route")).toHaveCount(0); // the route is the path
    await expect(page.getByTestId("det-recorded")).toHaveText("2 queries · 0 outbound · 0 logs · 1 exception");
    await expect(page.getByTestId("det-crumb-url")).toHaveText(`${new URL(core.url).host}/requests/${short(o)}`);
    await expect(page.getByTestId("det-services")).toHaveCount(0);
    await expectAxeClean(page, "the detail of POST /api/orders");
  });

  test("AC-1: a job shows JOB, its operation, its label and fail; a route that differs from the path is shown; a full id in the address becomes the short id", async ({ page }) => {
    core = await startCore();
    const j = emailJob();
    const u = http({ method: "GET", path: "/api/users/42", route: "/api/users/:id" });
    await send(core.otlp, [j, u]);
    await openDetail(page, j.traceId);
    await expect(page).toHaveURL(`${core.url}requests/${short(j)}`);
    await expect(page.getByTestId("det-header").getByRole("heading", { level: 1 })).toHaveText("JOB process email.send");
    await expect(page.getByTestId("det-status")).toHaveText("fail");
    await expect(page.getByTestId("det-header")).toHaveClass(/s-job/);
    await expect(page.getByTestId("det-header")).toHaveClass(/is-fail/);
    await openDetail(page, short(u));
    await expect(page.getByTestId("det-route")).toHaveText("/api/users/:id");
  });

  test("an id the buffer does not hold shows 'No request <id> in the buffer' and a way back to the list", async ({ page }) => {
    core = await startCore();
    await send(core.otlp, [feedOk()]);
    await page.goto(`${core.url}requests/0000dead`);
    await expect(page.getByRole("heading", { level: 1 })).toHaveText("No request 0000dead in the buffer — it may have been cleared or evicted");
    await page.getByRole("button", { name: "Go to requests" }).click();
    await expect(page).toHaveURL(core.url);
  });
});

test.describe("AC-2 and AC-3: problems, evidence and detections", () => {
  test("AC-2: for every request, eval-seed's and the prototype's, the Problems block equals `rewynd diagnose <id> --json` item for item, and reads 'No problems detected' when it is empty", async ({ page }) => {
    test.setTimeout(180_000);
    core = await startCore();
    evalSeed(core);
    await send(core.otlp, [ordersFailed(), usersN1(), repeats(), pay502(), emailJob(), feedOk()]);
    await send(core.otlp, distributed());
    const ids = (JSON.parse(core.cli(["ls", "--json", "--last", "100"]).stdout) as Shown[]).map((r) => r.id);
    expect(ids.length).toBeGreaterThanOrEqual(12);
    let clean = 0;
    for (const id of ids) {
      await openDetail(page, id);
      const want = diagnose(id);
      await expect(page.getByTestId("det-problems").getByRole("heading")).toHaveText(`Problems ${want.length}`);
      if (want.length === 0) {
        clean++;
        await expect(page.getByTestId("prob-clean")).toHaveText(`No problems detected. No exception, failed call, failed query, N+1 or slow request in this trace — the same answer rewynd diagnose ${id.slice(0, 8)} gives.`);
        continue;
      }
      const items = page.getByTestId("prob");
      await expect(items).toHaveCount(want.length);
      for (const [i, p] of want.entries()) {
        await expect(items.nth(i).locator(".prob-type")).toHaveText(p.type);
        await expect(items.nth(i).locator(".prob-sum")).toHaveText(p.summary);
        if (p.suggestion) await expect(items.nth(i).locator(".prob-sugg")).toHaveText(p.suggestion);
        else await expect(items.nth(i).locator(".prob-sugg")).toHaveCount(0);
      }
    }
    expect(clean).toBeGreaterThan(0);
  });

  async function evidence(page: Page, i: number): Promise<Locator> {
    await page.getByTestId("prob").nth(i).getByRole("button", { name: "Show evidence" }).click();
    const focused = page.locator(":focus");
    await expect(focused).toHaveClass(/flash/);
    return focused;
  }

  test("AC-2: Show evidence scrolls to, highlights and focuses the exception's card (REWYND-022's Exceptions section), and opens the ancestors of the failed query, the N+1 group and the failed call", async ({ page }) => {
    core = await startCore();
    const o = ordersFailed();
    const u = usersN1();
    const p = pay502();
    await send(core.otlp, [o, u, p]);
    await page.setViewportSize({ width: 1280, height: 600 });
    await openDetail(page, short(o));
    // Collapse everything first: the evidence opens what hides it.
    await page.getByTestId("det-collapse-all").click();
    await expect(rowsOf(page)).toHaveCount(1);
    const insert = o.spans[3]!.spanId;
    // The exception: since REWYND-022 its own card in the Exceptions section, which needs no ancestor opened.
    let target = await evidence(page, 0);
    await expect(target).toHaveAttribute("data-testid", "exc");
    await expect(target).toContainText("QueryFailedError");
    await expect(target).toBeInViewport();
    await expect(rowsOf(page)).toHaveCount(1);
    await page.waitForTimeout(2100);
    await expect(target).not.toHaveClass(/flash/);
    target = await evidence(page, 1); // query_error, recorded on the INSERT's span
    await expect(target).toHaveAttribute("id", `sp-${insert}`);
    await expect(target).toBeInViewport();
    await expect(rowsOf(page)).toHaveCount(4);

    await openDetail(page, short(u));
    target = await evidence(page, 0); // n_plus_one: the folded group
    await expect(target).toHaveAttribute("id", `sg-${u.spans[2]!.spanId}`);
    await expect(target).toHaveAttribute("aria-expanded", "false");
    await expect(target).toContainText("×10");

    await openDetail(page, short(p));
    target = await evidence(page, 0); // outbound_error
    await expect(target).toHaveAttribute("id", `sp-${p.spans[1]!.spanId}`);
  });

  test("AC-3: every detection equals the CLI payload's, a duplicate_outbound included, with its fields as key/value pairs; Show evidence on it opens its row", async ({ page }) => {
    core = await startCore();
    const r = repeats();
    await send(core.otlp, [r]);
    await openDetail(page, short(r));
    const want = show(short(r)).detections ?? [];
    expect(want.map((d) => d.type)).toContain("duplicate_outbound");
    const dets = page.getByTestId("det-d");
    await expect(dets).toHaveCount(want.length);
    for (const [i, d] of want.entries()) {
      const el = dets.nth(i);
      await expect(el.locator("summary")).toHaveText(`${d.severity}${d.title}${d.type}`);
      await el.locator("summary").click();
      const fields: [string, string][] = [["summary", d.summary], ...(d.suggestion ? [["suggestion", d.suggestion] as [string, string]] : [])];
      for (const k of Object.keys(d.evidence ?? {}).sort()) {
        const v = d.evidence![k];
        fields.push([k, typeof v === "string" ? v : JSON.stringify(v)]);
      }
      await expect(el.locator("dt")).toHaveText(fields.map(([k]) => k));
      await expect(el.locator("dd")).toHaveText(fields.map(([, v]) => v));
    }
    const dupAt = want.findIndex((d) => d.type === "duplicate_outbound");
    const probIndex = diagnose(short(r)).findIndex((p) => p.type === "duplicate_outbound");
    await page.getByTestId("prob").nth(probIndex).getByRole("button", { name: "Show evidence" }).click();
    await expect(page.locator(`#det-d-${dupAt}`)).toHaveClass(/flash/);
    await expect(page.locator(`#det-d-${dupAt} summary`)).toBeFocused();
    await expectAxeClean(page, "detections open");
  });

  test("AC-3: a detection type the dashboard does not know renders with its fields as key/value pairs, without error", async ({ page }) => {
    core = await startCore();
    const f = feedOk();
    await send(core.otlp, [f]);
    const errors: string[] = [];
    page.on("pageerror", (e) => errors.push(String(e)));
    page.on("console", (m) => m.type() === "error" && errors.push(m.text()));
    // A later core's detector, as its answer would carry it: the same API answer with one more detection and problem.
    await page.route(`**/api/v1/requests/${short(f)}`, async (route) => {
      const res = await route.fetch();
      const body = (await res.json()) as { request: { detections?: unknown[] }; problems: unknown[] | null };
      const later = { type: "retry_storm", severity: "critical", title: "Retry storm — 3 attempts", summary: "3 attempts in 40ms.", suggestion: "Back off.", evidence: { attempts: [1, 2, 3], target: { host: "x" } } };
      body.request.detections = [later, ...(body.request.detections ?? [])];
      body.problems = [{ type: "retry_storm", summary: later.summary, suggestion: later.suggestion }, ...(body.problems ?? [])];
      await route.fulfill({ response: res, json: body });
    });
    await openDetail(page, short(f));
    const d = page.getByTestId("det-d").first();
    await expect(d.locator("summary")).toHaveText("criticalRetry storm — 3 attempts" + "retry_storm");
    await d.locator("summary").click();
    await expect(d.locator("dt")).toHaveText(["summary", "suggestion", "attempts", "target"]);
    await expect(d.locator("dd")).toHaveText(["3 attempts in 40ms.", "Back off.", "[1,2,3]", '{"host":"x"}']);
    await page.getByTestId("prob").first().getByRole("button", { name: "Show evidence" }).click();
    await expect(page.locator("#det-d-0 summary")).toBeFocused();
    expect(errors).toEqual([]);
  });
});

test.describe("AC-4 and AC-5: the waterfall", () => {
  test("AC-4: spans nest under their parent in start order with name, type, duration and the error word; collapse, Collapse all and Expand all; the tree's keys", async ({ page }) => {
    core = await startCore();
    const o = ordersFailed();
    await send(core.otlp, [o]);
    await openDetail(page, short(o));
    const rows = rowsOf(page);
    await expect(rows).toHaveCount(4);
    await expect(rows.locator(".wf-label")).toHaveText(["POST /api/orders", "OrdersService.create", "pg.query", "pg.query"]);
    expect(await rows.evaluateAll((els) => els.map((e) => Number(e.getAttribute("aria-level"))))).toEqual([1, 2, 3, 3]);
    await expect(rows.locator(".ty")).toHaveText(["http_server", "internal", "db_query", "db_query"]);
    await expect(rows.locator(".wf-dur")).toHaveText(["97ms", "86ms", "4.2ms", "12ms"]);
    await expect(rows.nth(3).locator(".err-word")).toHaveText("error");
    await expect(rows.nth(3).locator(".wf-bar")).toHaveClass(/is-err/);
    await expect(rows.nth(2).locator(".err-word")).toHaveCount(0);
    await expect(rows.locator(".svc-tag")).toHaveCount(0); // one service: no tags
    // A caret collapses one subtree.
    await rows.nth(1).getByRole("button", { name: "Collapse OrdersService.create" }).click();
    await expect(rows).toHaveCount(2);
    await page.getByTestId("det-expand-all").click();
    await expect(rows).toHaveCount(4);
    await page.getByTestId("det-collapse-all").click();
    await expect(rows).toHaveCount(1);
    await page.getByTestId("det-expand-all").click();
    // The keys: Down, Right/Left, Enter.
    await rows.first().focus();
    await page.keyboard.press("ArrowDown");
    await expect(rows.nth(1)).toBeFocused();
    await page.keyboard.press("ArrowLeft");
    await expect(rows.nth(1)).toHaveAttribute("aria-expanded", "false");
    await expect(rows).toHaveCount(2);
    await page.keyboard.press("ArrowRight");
    await expect(rows).toHaveCount(4);
    await page.keyboard.press("ArrowRight");
    await expect(rows.nth(2)).toBeFocused();
    await page.keyboard.press("ArrowLeft");
    await expect(rows.nth(1)).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page.getByTestId("attrs-name")).toHaveText("OrdersService.create");
  });

  test("AC-4: a span whose parent has not arrived is at the top level, marked orphan, and moves under its parent when the parent's batch arrives; a span outside the request window is clamped and marked", async ({ page }) => {
    core = await startCore();
    const c = checkoutOrphan();
    await send(core.otlp, c.now);
    await openDetail(page, short(c.later));
    await expect(page.getByTestId("wf-orphans")).toHaveText("1 span's parent is not in this trace yet — it may arrive in a later batch. It is shown at the top level, never dropped.");
    const lost = rowNamed(page, "POST /charge");
    await expect(lost.locator(".orphan")).toHaveAttribute("title", "Its parent span is not in this trace — an uninstrumented hop, or a batch not exported yet");
    await expect(lost).toHaveAttribute("aria-level", "1");
    await send(core.otlp, [c.later]);
    await expect(page.getByTestId("wf-orphans")).toHaveCount(0, { timeout: 2000 });
    await expect(rowNamed(page, "POST /charge")).toHaveAttribute("aria-level", "3");

    // Clock skew: billing's span ends after gateway's request does.
    const [gw, billing] = distributed();
    billing.spans[0]!.end = gw.spans[0]!.end + 40_000_000n;
    await send(core.otlp, [gw, billing]);
    await openDetail(page, short(gw));
    const bar = rowNamed(page, "POST /charge").locator(".wf-bar");
    await expect(bar).toHaveClass(/is-clamped/);
    await expect(bar).toHaveAttribute("title", "Outside request window — clock skew between services; clamped");
    const box = await bar.boundingBox();
    const track = await rowNamed(page, "POST /charge").locator(".wf-track").boundingBox();
    expect(box!.x + box!.width).toBeLessThanOrEqual(track!.x + track!.width + 0.5);
  });

  test("AC-5: ten identical queries are one ×10 row with total, average, the normalized statement and N+1; opened, each execution in order with its duration and parameters; three repeats fold without the marker; repeated calls fold; non-consecutive repeats stay", async ({ page }) => {
    core = await startCore();
    const u = usersN1();
    const r = repeats();
    await send(core.otlp, [u, r]);
    await openDetail(page, short(u));
    const g = page.getByTestId("wf-group");
    await expect(g).toHaveCount(1);
    await expect(g.locator(".x")).toHaveText("×10");
    await expect(g.locator(".wf-label")).toHaveText("SELECT id, title FROM posts WHERE user_id = ?");
    await expect(g.locator(".flag-n1")).toHaveText("N+1");
    await expect(g.locator(".wf-sub")).toHaveText(/^avg \d+\.\dms$/);
    await expect(g.locator(".wf-dur")).toHaveText(/^Σ \d+ms$/);
    await expect(g.locator(".wf-dur")).toHaveAttribute("title", "total of 10");
    await expect(g.locator(".tooth")).toHaveCount(10);
    await g.getByRole("button", { name: "Expand 10 repeated queries" }).click();
    const execs = page.getByTestId("wf").locator(".wf-exec");
    await expect(execs).toHaveCount(10);
    await expect(execs.locator(".wf-label")).toHaveText(Array.from({ length: 10 }, (_, i) => `#${i + 1}`));
    await expect(execs.locator(".wf-sub")).toHaveText(Array.from({ length: 10 }, (_, i) => `$1 = ${i + 1}`));
    await expect(execs.first().locator(".wf-dur")).toHaveText(/^\d\.\dms$/);
    await expectAxeClean(page, "an open N+1 group");

    await openDetail(page, short(r));
    await expect(page.getByTestId("wf-group").locator(".x")).toHaveText(["×3", "×3"]);
    await expect(page.getByTestId("wf-group").locator(".flag-n1")).toHaveCount(0);
    await expect(page.getByTestId("wf-group").nth(1).locator(".wf-label")).toHaveText("GET http://flags.internal/v1/flags");
    await expect(rowsOf(page).locator(".wf-label")).toHaveText([
      "GET /api/dashboard",
      "SELECT count(*) FROM likes WHERE post_id = ?",
      "pg.query",
      "pg.query",
      "GET http://flags.internal/v1/flags",
    ]);
  });

  test("AC-5: the waterfall's groups equal what `rewynd show` folds, ×N and total, for every seeded request", async ({ page }) => {
    test.setTimeout(180_000);
    core = await startCore();
    evalSeed(core);
    await send(core.otlp, [usersN1(), repeats(), ordersFailed()]);
    const ids = (JSON.parse(core.cli(["ls", "--json", "--last", "100"]).stdout) as Shown[]).map((r) => r.id);
    let groups = 0;
    for (const id of ids) {
      // `rewynd show` prints a folded run as "  <total>  <statement>   ×<n> (avg <avg>)".
      const text = core.cli(["show", id]).stdout;
      const cli = [...text.matchAll(/^\s+(\S+)\s+.*\s{3}×(\d+) \(avg (\S+)\)/gm)].map((m) => ({ n: `×${m[2]}`, total: m[1]! }));
      await openDetail(page, id);
      const shown = await page.getByTestId("wf-group").evaluateAll((els) =>
        els.map((e) => ({ n: e.querySelector(".x")!.textContent!, total: e.querySelector(".wf-dur")!.textContent!.replace("Σ ", "") })),
      );
      expect(shown.map((s) => s.n).sort(), `groups of ${id}`).toEqual(cli.map((c) => c.n).sort());
      groups += cli.length;
      // The same total: as the CLI writes it, or below 10 ms one decimal of the same value (the CLI's
      // whole milliseconds are within half a millisecond of it, and it is never rounded twice).
      const same = (wf: string, cliTotal: string) => wf === cliTotal || (/^\d\.\dms$/.test(wf) && /^\d+ms$/.test(cliTotal) && Math.abs(parseFloat(wf) - parseFloat(cliTotal)) <= 0.55);
      for (const c of cli) expect(shown.some((s) => s.n === c.n && same(s.total, c.total)), `${c.n} ${c.total} of ${id}`).toBe(true);
    }
    expect(groups).toBeGreaterThanOrEqual(4);
  });
});

test.describe("AC-6 and AC-7: attributes and services", () => {
  test("AC-6: a span's attributes are sorted by key, rewynd.* carriers and db.statement.norm hidden, redacted values marked; Esc closes the panel, then the detail", async ({ page }) => {
    core = await startCore();
    const o = ordersFailed();
    await send(core.otlp, [o]);
    await page.goto(core.url);
    await page.locator('[role="row"]').filter({ hasText: "/api/orders" }).click();
    await expect(page.getByTestId("det-header")).toBeVisible();
    await rowNamed(page, "POST /api/orders").locator(".wf-label").click();
    const panel = page.getByTestId("det-attrs");
    await expect(page.getByTestId("attrs-name")).toHaveText("POST /api/orders");
    const keys = await page.getByTestId("attrs-list").locator("dt").allTextContents();
    expect(keys).toEqual([...keys].sort());
    expect(keys.some((k) => k.startsWith("rewynd."))).toBe(false);
    const cli = (JSON.parse(core.cli(["show", short(o), "--json"]).stdout) as { spans: { span_id: string; attributes: Record<string, unknown> }[] }).spans;
    const root = cli.find((s) => s.span_id === o.spans[0]!.spanId)!;
    expect(keys).toEqual(Object.keys(root.attributes).filter((k) => !k.startsWith("rewynd.") && k !== "db.statement.norm").sort());
    await expect(page.getByTestId("attrs-list").locator(".redacted").first()).toHaveText("[redacted]");
    const redacted = await page.getByTestId("attrs-list").locator("dd:has(.redacted)").count();
    expect(redacted).toBeGreaterThanOrEqual(2);
    await expect(panel).toContainText(`Attributes · ${keys.length}`);
    // A query span hides db.statement.norm.
    await rowNamed(page, "pg.query").nth(1).click();
    await expect(page.getByTestId("attrs-name")).toHaveText("pg.query");
    expect(await page.getByTestId("attrs-list").locator("dt").allTextContents()).not.toContain("db.statement.norm");
    await expect(page.getByTestId("attrs-note")).toContainText("db.statement.norm");
    // Playwright's scrolling for the clicks above can stop with a control half under the sticky
    // index band (since REWYND-023's action row made the header taller), which axe's target-size
    // rule measures as a small target; the panel is checked at the detail's top instead.
    await page.getByTestId("det-scroll").evaluate((el) => (el.scrollTop = 0));
    await expectAxeClean(page, "the span's attributes");
    await page.keyboard.press("Escape");
    await expect(panel).toBeHidden();
    await expect(page).toHaveURL(`${core.url}requests/${short(o)}`);
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(core.url);
  });

  test("AC-7: gateway → billing: the header and the index name both, every span carries its service tag, and Only billing dims the rest while billing's ancestors stay at full strength", async ({ page }) => {
    core = await startCore();
    const [gw, billing] = distributed();
    await send(core.otlp, [gw, billing]);
    await openDetail(page, short(gw));
    await expect(page.getByTestId("det-services")).toHaveText("gateway → billing");
    const rows = rowsOf(page);
    await expect(rows.locator(".svc-tag")).toHaveText(["gateway", "gateway", "billing", "billing"]);
    await page.getByLabel("Show one service").selectOption({ label: "Only billing" });
    expect(await rows.evaluateAll((els) => els.map((e) => e.classList.contains("is-dim")))).toEqual([false, false, false, false]);
    await page.getByLabel("Show one service").selectOption({ label: "Only gateway" });
    expect(await rows.evaluateAll((els) => els.map((e) => e.classList.contains("is-dim")))).toEqual([false, false, true, true]);
    await expectAxeClean(page, "Only gateway");
    // A selected row's service tag, dimmed or not, in both themes.
    for (const scheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme: scheme });
      for (const label of ["POST /charge", "pg.query"]) {
        await rowNamed(page, label).locator(".wf-label").click();
        await expect(rowNamed(page, label)).toHaveClass(/is-sel/);
        await expectAxeClean(page, `${label} selected (${scheme})`);
      }
      await page.getByLabel("Show one service").selectOption({ label: "All services" });
      await expectAxeClean(page, `pg.query selected, all services (${scheme})`);
      await page.getByLabel("Show one service").selectOption({ label: "Only gateway" });
    }
  });
});

test.describe("AC-8: find in trace", () => {
  test("AC-8: find keeps matches and their ancestors, ignoring collapse; Esc clears it and the previous collapse comes back", async ({ page }) => {
    core = await startCore();
    const [gw, billing] = distributed();
    await send(core.otlp, [gw, billing]);
    await openDetail(page, short(gw));
    const rows = rowsOf(page);
    await rows.first().getByRole("button", { name: "Collapse POST /api/checkout" }).click();
    await expect(rows).toHaveCount(1);
    await page.getByLabel("Find in this trace").fill("CHARGES");
    await expect(rows.locator(".wf-label")).toHaveText(["POST /api/checkout", "POST", "POST /charge", "pg.query"]);
    await page.getByLabel("Find in this trace").fill("nothing at all");
    await expect(rows).toHaveCount(0);
    await page.getByLabel("Find in this trace").press("Escape");
    await expect(page.getByLabel("Find in this trace")).toHaveValue("");
    await expect(page.getByLabel("Find in this trace")).not.toBeFocused();
    await expect(rows).toHaveCount(1);
  });
});

test.describe("AC-9: a detail that keeps up", () => {
  test("AC-9: a later OTLP batch's log appears within 2 s with 'Updated · 1 new log', and the scroll, collapse and selection do not change", async ({ page }) => {
    core = await startCore();
    const o = ordersFailed();
    await send(core.otlp, [o]);
    await page.setViewportSize({ width: 1600, height: 640 });
    await openDetail(page, short(o));
    await rowNamed(page, "OrdersService.create").getByRole("button", { name: "Collapse OrdersService.create" }).click();
    await rowNamed(page, "POST /api/orders").locator(".wf-label").click();
    const scroller = page.getByTestId("det-scroll");
    await scroller.evaluate((el) => (el.scrollTop = 260));
    const top = await scroller.evaluate((el) => el.scrollTop);
    expect(top).toBeGreaterThan(200);
    await expect(page.getByTestId("idx-logs")).toHaveText("Logs 0");
    const sent = Date.now();
    await post(core.otlp, "/v1/logs", lateLog(o, "order rejected: total missing", "ERROR"));
    await expect(page.getByTestId("det-updated")).toHaveText("Updated · 1 new log", { timeout: 2000 });
    expect(Date.now() - sent).toBeLessThan(2000);
    await expect(page.getByTestId("idx-logs")).toHaveText("Logs 1");
    await expect(page.getByTestId("det-logs").getByRole("heading")).toHaveText("Logs 1");
    expect(await scroller.evaluate((el) => el.scrollTop)).toBe(top);
    await expect(rowsOf(page)).toHaveCount(2);
    await expect(page.getByTestId("attrs-name")).toHaveText("POST /api/orders");
    // Back at the top, the marker goes.
    await scroller.evaluate((el) => (el.scrollTop = 0));
    await expect(page.getByTestId("det-updated")).toHaveCount(0);
  });

  test("AC-9: a forced prune evicts the open request: its content stays, the banner says so, and nothing is fetched for it again", async ({ page }) => {
    test.setTimeout(120_000);
    core = await startCore({ maxRequests: 4 });
    const o = ordersFailed(BigInt(Date.now() - 60_000) * 1_000_000n);
    await send(core.otlp, [o]);
    await openDetail(page, short(o));
    const calls: string[] = [];
    page.on("request", (r) => r.url().includes("/api/v1/requests/") && calls.push(r.url()));
    for (let i = 0; i < 6; i++) await send(core.otlp, [http({ path: `/api/later/${i}` })]);
    // The core prunes every 15 s.
    await expect(page.getByTestId("det-evicted")).toBeVisible({ timeout: 20_000 });
    await expect(page.getByTestId("det-evicted")).toHaveText(
      "This request has been evicted from the buffer. What you see stays readable here; Copy JSON and Download HTML need the core's copy, which is gone.",
    );
    await expect(page.getByTestId("det-evicted")).toHaveAttribute("role", "status");
    await expect(page.getByTestId("det-header")).toBeVisible();
    await expect(rowsOf(page)).toHaveCount(4);
    expect(core.cli(["show", short(o), "--json"]).code).not.toBe(0);
    const after = calls.length;
    await send(core.otlp, [http({ path: "/api/even-later" })]);
    await page.waitForTimeout(1500);
    expect(calls.slice(after).filter((u) => u.includes(o.traceId) || u.endsWith(short(o)))).toEqual([]);
    await expectAxeClean(page, "an evicted detail");
  });

  test("AC-9: `rewynd clear` while the detail is open evicts it within 2 s", async ({ page }) => {
    core = await startCore();
    const o = ordersFailed();
    await send(core.otlp, [o]);
    await openDetail(page, short(o));
    expect(core.cli(["clear"]).code).toBe(0);
    await expect(page.getByTestId("det-evicted")).toBeVisible({ timeout: 2000 });
    await expect(page.getByTestId("det-header")).toBeVisible();
  });

  test("while the core is down the detail stays, marked stale, and it is fetched again when the same core is back", async ({ page }) => {
    core = await startCore();
    const o = ordersFailed();
    await send(core.otlp, [o]);
    await openDetail(page, short(o));
    await core.kill();
    await expect(page.getByTestId("banner-offline")).toBeVisible({ timeout: 3000 });
    await expect(page.getByTestId("det-scroll")).toHaveClass(/is-stale/);
    await expect(page.getByTestId("det-header")).toBeVisible();
    await expectAxeClean(page, "a stale detail");
    await core.start();
    await post(core.otlp, "/v1/logs", lateLog(o, "after the restart"));
    await expect(page.getByTestId("idx-logs")).toHaveText("Logs 1", { timeout: 12_000 });
    await expect(page.getByTestId("det-scroll")).not.toHaveClass(/is-stale/);
  });
});

test.describe("keys and safety", () => {
  test("j and k step through the list's requests in its order, the side list following; Esc goes back to the list with the same row selected", async ({ page }) => {
    core = await startCore();
    const t0 = Date.now();
    const at = (s: number) => BigInt(t0 - 60_000 + s * 1000) * 1_000_000n;
    const stories = [feedOk(at(1)), pay502(at(2)), usersN1(at(3)), ordersFailed(at(4))];
    for (const s of stories) await send(core.otlp, [s]);
    await page.setViewportSize({ width: 1600, height: 1000 });
    await page.goto(core.url);
    await page.locator('[role="row"]').filter({ hasText: "/api/users" }).click();
    await expect(page.getByTestId("det-header").getByRole("heading")).toHaveText("GET /api/users");
    const side = page.getByTestId("det-list");
    await expect(side.locator('[role="row"][aria-selected="true"]')).toContainText("/api/users");
    await page.keyboard.press("j");
    await expect(page).toHaveURL(`${core.url}requests/${short(stories[1]!)}`);
    await expect(page.getByTestId("det-header").getByRole("heading")).toHaveText("POST /api/pay");
    await expect(side.locator('[role="row"][aria-selected="true"]')).toContainText("/api/pay");
    await page.keyboard.press("k");
    await page.keyboard.press("k");
    await expect(page.getByTestId("det-header").getByRole("heading")).toHaveText("POST /api/orders");
    await page.keyboard.press("k"); // the newest: nothing above
    await expect(page.getByTestId("det-header").getByRole("heading")).toHaveText("POST /api/orders");
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(core.url);
    await expect(page.locator('[role="grid"] [role="row"][aria-selected="true"]')).toContainText("/api/orders");
    await expect(page.locator('[role="grid"] [role="row"][aria-selected="true"] .req')).toBeFocused();
  });

  test("NFR-005: recorded markup in the path, a span's name, a statement and an attribute renders as text; nothing runs", async ({ page }) => {
    core = await startCore();
    const x = xss();
    await send(core.otlp, [x]);
    let dialogs = 0;
    page.on("dialog", (d) => {
      dialogs++;
      void d.dismiss();
    });
    await openDetail(page, short(x));
    await expect(page.getByTestId("det-header").getByRole("heading")).toContainText("<img src=x onerror=alert(1)>");
    await expect(rowsOf(page).nth(1).locator(".wf-label")).toHaveText(`<img src=x onerror=alert(1)>"><script>alert(1)</script>`);
    await rowsOf(page).first().click();
    await expect(page.getByTestId("attrs-list")).toContainText(`"><script>alert(1)</script>`);
    expect(await page.locator("img, script:not([src])").count()).toBe(0);
    expect(dialogs).toBe(0);
  });
});

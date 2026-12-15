// REWYND-022 in the browser: the detail's Exceptions, Queries, Outbound, Logs, Request and Response
// sections against a real core fed through OTLP (and core/cmd/eval-seed), compared with the real
// CLI on the same database. The queries as `rewynd show` folds them, with their markers, parameters
// and copies (AC-1); the outbound calls, their failed marker equal to diagnose's outbound_error,
// and Show in waterfall (AC-2); the logs, their offsets, levels, sources, attributes, level filter,
// long messages and span links (AC-3); the exceptions, their stacks, copies and span links, and
// Show evidence (AC-4); headers, bodies, truncation and every Not captured reason (AC-5); markup
// recorded everywhere renders as text with no dialog and no CSP violation (AC-6); find and the
// service filter on the sections (AC-7); and o (AC-8).

import { expect, test, type BrowserContext, type Page } from "@playwright/test";
import { evalSeed, startCore, type Core } from "./core.ts";
import {
  checkoutDist,
  distributed,
  emailJob,
  feedOk,
  http,
  logs,
  ms,
  ordersFailed,
  ordersLogs,
  pay502,
  post,
  repeats,
  send,
  usersN1,
  XSS,
  xss,
  xssLogs,
  type Story,
} from "./otlp.ts";
import { expectAxeClean } from "./states.ts";

// A copy shows the toast, which fades on its own 2.6 s timer, so an axe check right after a copy
// leaves it out, as a11y.spec.ts does: otherwise it can catch the toast half faded, a moment nobody
// reads (seen on REWYND-031's run of this spec). Its shown state is checked by actions.spec.ts.
const TOAST = '[data-testid="toast"]';

let core: Core;
test.afterEach(async () => {
  await core?.stop();
});

type Param = { key: string; value: string };
type Query = { span_id: string; service?: string; db_system?: string; statement: string; statement_normalized: string; duration_ms: number; error?: boolean; params?: Param[] };
type Call = { span_id: string; service?: string; method?: string; url: string; status_code?: number; duration_ms: number; error?: boolean };
type Log = { id: string; span_id?: string; at: number; level?: string; message: string; source?: string; service?: string; attributes?: Record<string, unknown> };
type Exc = { id: string; span_id?: string; type?: string; message: string; stack?: string };
type Payload = { headers?: Record<string, string>; query?: Record<string, string>; body?: string };
type Shown = {
  id: string;
  kind?: string;
  method: string;
  started_at: number;
  counts: { queries: number; outbound: number; logs: number; exceptions: number };
  queries?: Query[];
  outbound?: Call[];
  logs?: Log[];
  exceptions?: Exc[];
  request?: Payload;
  response?: Payload;
  detections?: { type: string; evidence?: Record<string, unknown> }[];
  spans?: { service?: string }[];
};

const show = (id: string): Shown => JSON.parse(core.cli(["show", id, "--json"]).stdout) as Shown;
const diagnose = (id: string): { type: string; summary: string }[] => (JSON.parse(core.cli(["diagnose", id, "--json"]).stdout) as { problems: { type: string; summary: string }[] | null }).problems ?? [];
const short = (s: Story) => s.traceId.slice(0, 8);
const at = (base: bigint, s: number) => base + ms(s * 1000);

async function openDetail(page: Page, id: string): Promise<void> {
  await page.goto(`${core.url}requests/${id}`);
  await expect(page.getByTestId("det-header")).toBeVisible();
}

const sec = (page: Page, id: string) => page.getByTestId(`det-${id}`);
const clipboard = (page: Page) => page.evaluate(() => navigator.clipboard.readText());
const allowClipboard = (context: BrowserContext) => context.grantPermissions(["clipboard-read", "clipboard-write"], { origin: core.url });

/** The CLI's dur(): whole ms below 1 s, else seconds with two decimals. */
const dur = (ms: number) => (ms >= 1000 ? `${(ms / 1000).toFixed(2)}s` : `${Math.round(ms)}ms`);
/** A section shows durations as the waterfall does (one decimal below 10 ms): the same figure as the CLI's, to its rounding. */
const sameDur = (shown: string, cliDur: string) => shown === cliDur || (/^\d\.\dms$/.test(shown) && /^\d+ms$/.test(cliDur) && Math.abs(parseFloat(shown) - parseFloat(cliDur)) <= 0.55);

/** cliQueryLines are the run lines of `rewynd show <id>`'s QUERIES block: each run's ×n (1 alone) and its total as the CLI prints it. */
function cliQueryLines(id: string): { n: number; total: string }[] {
  const text = core.cli(["show", id]).stdout;
  const block = /\nQUERIES \(\d+\)\n([\s\S]*?)(?:\n\n|$)/.exec(text)?.[1] ?? "";
  return block
    .split("\n")
    .filter((l) => l.trim() !== "" && !/^\s+params: /.test(l))
    .map((l) => ({ n: Number(/×(\d+) \(avg/.exec(l)?.[1] ?? 1), total: l.trim().split(/\s+/)[0]! }));
}

/** fold is cli.go's collapse over r.queries: each maximal run of the same service and normalized statement. */
function fold(qs: Query[]): Query[][] {
  const out: Query[][] = [];
  let prev = "";
  for (const q of qs) {
    const key = `${q.service ?? ""}|${q.statement_normalized || q.statement}`;
    if (out.length > 0 && key === prev) out.at(-1)!.push(q);
    else out.push([q]);
    prev = key;
  }
  return out;
}

const paramChip = (p: Param) => (/^\d+$/.test(p.key) ? `$${Number(p.key) + 1} ${p.value}` : p.key === "…" ? p.value : `${p.key}=${p.value}`);

test.describe("AC-1: Queries", () => {
  test("AC-1: for every request, eval-seed's and the prototype's, the Queries section folds exactly as `rewynd show` does, with the count, statements, database, parameters, durations, service tags, and the slow, failed and N+1 markers", async ({ page }) => {
    test.setTimeout(240_000);
    core = await startCore();
    evalSeed(core);
    const t0 = BigInt(Date.now() - 60_000) * 1_000_000n;
    await send(core.otlp, [ordersFailed(at(t0, 1)), usersN1(at(t0, 2)), repeats(at(t0, 3)), feedOk(at(t0, 4)), http({ path: "/api/slow", queries: 1, durMs: 400, start: at(t0, 5) })]);
    await send(core.otlp, distributed({ start: at(t0, 6) }));
    const ids = (JSON.parse(core.cli(["ls", "--json", "--last", "100"]).stdout) as Shown[]).map((r) => r.id);
    expect(ids.length).toBeGreaterThanOrEqual(11);
    let groups = 0;
    let slow = 0;
    let failed = 0;
    let tagged = 0;
    for (const id of ids) {
      await openDetail(page, id);
      const r = show(id);
      const s = sec(page, "queries");
      await expect(s.getByRole("heading", { level: 2 })).toHaveText(`Queries ${r.counts.queries}`);
      const qs = r.queries ?? [];
      if (qs.length === 0) {
        await expect(s.getByTestId("q-none")).toHaveText("No database queries recorded.");
        continue;
      }
      const runs = fold(qs);
      const cli = cliQueryLines(id);
      expect(runs.map((x) => x.length), `${id}: the CLI's folding`).toEqual(cli.map((x) => x.n));
      const cards = s.getByTestId("q");
      await expect(cards).toHaveCount(runs.length);
      const multi = new Set((r.spans ?? []).map((x) => x.service).filter(Boolean)).size > 1;
      for (const [i, run] of runs.entries()) {
        const card = cards.nth(i);
        const head = card.locator(".q-head");
        const first = run[0]!;
        if (first.db_system) await expect(head.locator(".mono").first()).toHaveText(first.db_system);
        if (run.length > 1) {
          groups++;
          await expect(card).toHaveClass(/is-group/);
          await expect(head.locator(".x")).toHaveText(`×${run.length}`);
          const total = (await head.locator(".num").first().textContent())!;
          expect(sameDur(total, cli[i]!.total), `${id} run ${i}: total ${total} vs ${cli[i]!.total}`).toBe(true);
          await expect(card.locator(".q-stmt")).toHaveText(first.statement_normalized || first.statement);
          await expect(head.locator(".flag-n1")).toHaveCount(run.length >= 5 ? 1 : 0);
        } else {
          await expect(card).not.toHaveClass(/is-group/);
          await expect(head.locator(".num").first()).toHaveText(/ms$|s$/);
          expect(sameDur((await head.locator(".num").first().textContent())!, cli[i]!.total)).toBe(true);
          await expect(card.locator(".q-stmt")).toHaveText(first.statement);
          const chips = card.locator(".q-param");
          await expect(chips).toHaveText((first.params ?? []).map(paramChip));
        }
        const isSlow = run.some((q) => q.duration_ms >= 100);
        const isFailed = run.some((q) => q.error);
        slow += isSlow ? 1 : 0;
        failed += isFailed ? 1 : 0;
        await expect(head.locator(".flag-slow")).toHaveText(isSlow ? ["slow query"] : []);
        await expect(head.locator(".flag-err")).toHaveText(isFailed ? ["failed"] : []);
        if (isFailed) await expect(card).toHaveClass(/is-err/);
        await expect(head.locator(".svc-tag")).toHaveText(multi && first.service ? [first.service] : []);
        tagged += multi ? 1 : 0;
      }
    }
    expect(groups, "some request folds a run").toBeGreaterThan(0);
    expect(slow, "some request has a slow query").toBeGreaterThan(0);
    expect(failed, "some request has a failed query").toBeGreaterThan(0);
    expect(tagged, "the distributed trace tags its queries with their service").toBeGreaterThan(0);
  });

  test("AC-1: Copy copies the raw statement and Copy with values the statement then its parameter list, never interpolated; a run lists its executions in order with their parameters on demand", async ({ page, context }) => {
    core = await startCore();
    await allowClipboard(context);
    const t0 = BigInt(Date.now() - 20_000) * 1_000_000n;
    const o = ordersFailed(at(t0, 1));
    const u = usersN1(at(t0, 2));
    const r = repeats(at(t0, 3));
    await send(core.otlp, [o, u, r]);

    await openDetail(page, short(o));
    const insert = sec(page, "queries").getByTestId("q").filter({ hasText: "INSERT INTO orders" });
    await expect(insert).toHaveClass(/is-err/);
    await expect(insert.locator(".flag-err")).toHaveText("failed");
    await expect(insert.locator(".q-param")).toHaveText(["$1 7", "$2 null"]);
    await expect(insert.locator(".q-param.is-null")).toHaveText("$2 null");
    await expect(insert.getByRole("group", { name: "Parameters" })).toBeVisible();
    await insert.getByRole("button", { name: "Copy statement" }).click();
    expect(await clipboard(page)).toBe("INSERT INTO orders (user_id, total) VALUES ($1, $2)");
    await expect(insert.getByRole("button", { name: "Copied statement" })).toBeVisible();
    await insert.getByRole("button", { name: "Copy with values" }).click();
    expect(await clipboard(page)).toBe("INSERT INTO orders (user_id, total) VALUES ($1, $2)\n-- params: $1 = 7, $2 = null");
    await expect(page.getByTestId("toast")).toHaveText("Copied with values");
    await expectAxeClean(page, "the queries of POST /api/orders", [TOAST]);

    await openDetail(page, short(u));
    const group = sec(page, "queries").getByTestId("q").filter({ has: page.locator(".x") });
    await expect(group.locator(".x")).toHaveText("×10");
    await expect(group.locator(".flag-n1")).toHaveText("N+1");
    await expect(group.locator(".q-stmt")).toHaveText("SELECT id, title FROM posts WHERE user_id = ?");
    const toggle = group.getByRole("button", { name: "Show the 10 executions" });
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect(group.getByTestId("q-exec")).toHaveCount(0);
    await toggle.click();
    await expect(group.getByRole("button", { name: "Hide the 10 executions" })).toHaveAttribute("aria-expanded", "true");
    const execs = group.getByTestId("q-exec");
    await expect(execs).toHaveCount(10);
    const want = (show(short(u)).queries ?? []).filter((q) => q.statement.includes("posts"));
    for (const [i, q] of want.entries()) {
      await expect(execs.nth(i).locator("span").nth(0)).toHaveText(`#${i + 1}`);
      expect(sameDur((await execs.nth(i).locator("span").nth(1).textContent())!, dur(q.duration_ms))).toBe(true);
      await expect(execs.nth(i).locator("span").nth(2)).toHaveText(`$1 = ${i + 1}`);
    }
    await group.getByRole("button", { name: "Copy statement" }).click();
    expect(await clipboard(page)).toBe("SELECT id, title FROM posts WHERE user_id = $1");
    await expect(group.getByRole("button", { name: "Copy with values" })).toHaveCount(0);
    await expectAxeClean(page, "an N+1 run opened", [TOAST]);

    // Three repeats fold without the marker; a statement repeated after another step stays in its place.
    await openDetail(page, short(r));
    const cards = sec(page, "queries").getByTestId("q");
    await expect(cards).toHaveCount(3);
    await expect(cards.nth(0).locator(".x")).toHaveText("×3");
    await expect(cards.nth(0).locator(".flag-n1")).toHaveCount(0);
    await expect(cards.nth(2).locator(".q-stmt")).toHaveText("SELECT count(*) FROM likes WHERE post_id = $1");
  });
});

test.describe("AC-2: Outbound", () => {
  test("AC-2: every call with its status in the list's colours, method, URL as text, duration and service when multi-service; failed exactly where diagnose reports outbound_error", async ({ page }) => {
    core = await startCore();
    const t0 = BigInt(Date.now() - 20_000) * 1_000_000n;
    const p = pay502(at(t0, 1));
    const r = repeats(at(t0, 2));
    const m = http({ path: "/api/mixed", durMs: 80, outbound: [{ url: "http://a.test/ok", status: 200 }, { url: "http://a.test/missing", status: 404 }, { url: "http://a.test/down", status: 503 }, { url: "http://a.test/moved", status: 302 }], start: at(t0, 3) });
    await send(core.otlp, [p, r, m]);
    const [gw, billing] = distributed({ start: at(t0, 4) });
    await send(core.otlp, [gw, billing]);
    for (const s of [p, r, m, gw]) {
      await openDetail(page, short(s));
      const want = show(short(s));
      const calls = want.outbound ?? [];
      const failedUrls = diagnose(short(s))
        .filter((x) => x.type === "outbound_error")
        .map((x) => x.summary);
      const table = page.getByTestId("out-table");
      await expect(sec(page, "outbound").getByRole("heading", { level: 2 })).toHaveText(`Outbound ${want.counts.outbound}`);
      const multi = s === gw;
      await expect(table.locator("thead th")).toHaveText(["Status", "Method", "URL", ...(multi ? ["Service"] : []), "Duration", "Waterfall"]);
      for (const th of await table.locator("thead th").all()) await expect(th).toHaveAttribute("scope", "col");
      const rows = page.getByTestId("out-row");
      await expect(rows).toHaveCount(calls.length);
      for (const [i, c] of calls.entries()) {
        const row = rows.nth(i);
        const status = c.status_code ?? 0;
        const failed = !!c.error || status >= 400;
        const summary = `${c.method || "GET"} ${c.url}${status > 0 ? ` -> ${status}` : ""}`;
        expect(failedUrls.includes(summary), `${summary} is diagnose's outbound_error`).toBe(failed);
        await expect(row.locator(".out-st")).toHaveText(`${status > 0 ? status : "—"}${failed ? " failed" : ""}`);
        await expect(row.locator(".out-st")).toHaveClass(status >= 500 ? /s-err/ : status >= 400 ? /s-warn/ : status >= 200 ? /s-ok/ : /s-na/);
        if (failed) await expect(row).toHaveClass(/is-err/);
        else await expect(row).not.toHaveClass(/is-err/);
        await expect(row.locator("td").nth(1)).toHaveText(c.method ?? "");
        await expect(row.locator(".out-url")).toHaveText(c.url);
        await expect(row.locator(".out-url a, a")).toHaveCount(0);
        if (multi) await expect(row.locator(".svc-tag")).toHaveText(c.service!);
        expect(sameDur((await row.locator("td.r").textContent())!, dur(c.duration_ms))).toBe(true);
      }
      await expectAxeClean(page, `the outbound calls of ${short(s)}`);
    }
  });

  test("AC-2: Show in waterfall opens the call's ancestors, scrolls to it, highlights, focuses and selects its span", async ({ page }) => {
    core = await startCore();
    const p = pay502();
    await send(core.otlp, [p]);
    await page.setViewportSize({ width: 1600, height: 700 });
    await openDetail(page, short(p));
    await page.getByTestId("det-collapse-all").click();
    await expect(page.getByTestId("wf").locator('[role="treeitem"]')).toHaveCount(1);
    await page.getByTestId("out-row").first().getByRole("button", { name: "Show in waterfall" }).click();
    const row = page.locator(`#sp-${p.spans[1]!.spanId}`);
    await expect(row).toBeFocused();
    await expect(row).toHaveClass(/flash/);
    await expect(row).toHaveAttribute("aria-selected", "true");
    await expect(row).toBeInViewport();
    await expect(page.getByTestId("attrs-name")).toHaveText("POST");
    await expectAxeClean(page, "Show in waterfall");
  });
});

test.describe("AC-3: Logs", () => {
  test("AC-3: logs in time order with their offset, level, source, full message with its line breaks and attributes with redactions marked, equal to `rewynd show --json`; the level filter narrows them and the heading reads shown of total; a log's span link selects its span", async ({ page }) => {
    core = await startCore();
    const o = ordersFailed();
    await send(core.otlp, [o]);
    await post(core.otlp, "/v1/logs", ordersLogs(o));
    await openDetail(page, short(o));
    const want = show(short(o));
    const all = [...(want.logs ?? [])].sort((a, b) => a.at - b.at);
    expect(all.length).toBe(3);
    const s = sec(page, "logs");
    await expect(s.getByRole("heading", { level: 2 })).toHaveText("Logs 3");
    const lines = s.getByTestId("log");
    await expect(lines).toHaveCount(3);
    await expect(lines.locator(".off")).toHaveText(["+6.2ms", "+17.4ms", "+31.0ms"]);
    await expect(lines.locator(".lvl")).toHaveText(all.map((l) => l.level!));
    await expect(lines.locator(".lvl").first()).toHaveCSS("text-transform", "uppercase");
    await expect(lines.locator(".src")).toHaveText(all.map((l) => l.source!));
    expect(all.map((l) => l.source)).toEqual(["pino", "pino", "pino"]);
    for (const [i, l] of all.entries()) {
      const msg = lines.nth(i).locator(".msg");
      expect((await msg.evaluate((el) => el.firstChild?.textContent ?? ""))).toBe(l.message);
      const attrs = Object.keys(l.attributes ?? {}).sort();
      for (const k of attrs) await expect(msg.locator(".attrs")).toContainText(`${k}=`);
    }
    // The three-line message keeps its line breaks.
    expect(await lines.nth(2).locator(".msg").evaluate((el) => (el as HTMLElement).innerText)).toContain('order rejected: null value in column "total"\n    retry: no\n    user: 7');
    // The password the core redacted is the chip.
    const chip = lines.nth(2).locator(".attrs .redacted");
    await expect(chip).toHaveText("[redacted]");
    await expect(chip).toHaveAttribute("title", "Redacted before it reached disk — the value existed and is hidden");
    await expect(lines.nth(2).locator(".attrs")).toContainText('password="[redacted]"');
    await expectAxeClean(page, "the logs of POST /api/orders");

    // The level filter.
    const filter = page.getByRole("group", { name: "Log levels" });
    await expect(filter.getByRole("checkbox")).toHaveCount(6);
    for (const c of await filter.getByRole("checkbox").all()) await expect(c).toBeChecked();
    await filter.getByRole("checkbox", { name: "info" }).uncheck();
    await expect(s.getByRole("heading", { level: 2 })).toHaveText("Logs 2 of 3");
    await expect(lines).toHaveCount(2);
    await filter.getByRole("checkbox", { name: "warn" }).uncheck();
    await filter.getByRole("checkbox", { name: "error" }).uncheck();
    await expect(s.getByRole("heading", { level: 2 })).toHaveText("Logs 0 of 3");
    await expect(s.getByTestId("log-none")).toHaveText("No logs at the chosen levels.");
    await expect(page.getByTestId("idx-logs")).toHaveText("Logs 3");
    for (const l of ["info", "warn", "error"]) await filter.getByRole("checkbox", { name: l }).check();
    await expect(s.getByRole("heading", { level: 2 })).toHaveText("Logs 3");

    // A log's span link reveals and selects its span.
    await lines.nth(1).getByRole("button", { name: "Show span pg.query" }).click();
    const insert = page.locator(`#sp-${o.spans[3]!.spanId}`);
    await expect(insert).toBeFocused();
    await expect(insert).toHaveAttribute("aria-selected", "true");
    await expect(insert).toHaveClass(/flash/);
    await expect(page.getByTestId("attrs-name")).toHaveText("pg.query");
  });

  test("AC-3: levels compare lower-cased (warning is warn, critical fatal, none reads log, another word is always shown); sources name their logger; a message over 20 lines shows its first 20 until Show all", async ({ page }) => {
    core = await startCore();
    const h = http({ path: "/api/levels", durMs: 50 });
    await send(core.otlp, [h]);
    const root = h.spans[0]!;
    const rec = (i: number, level: string, message: string) => ({ traceId: h.traceId, spanId: root.spanId, at: root.start + ms(1 + i), level, message });
    const long = Array.from({ length: 45 }, (_, i) => `line ${i + 1}`).join("\n");
    await post(core.otlp, "/v1/logs", logs(h.service, [rec(0, "TRACE", "t"), rec(1, "DEBUG", "d"), rec(2, "warning", "w"), rec(3, "CRITICAL", "c"), rec(4, "", "none"), rec(5, "notice", "n")], "console"));
    await post(core.otlp, "/v1/logs", logs(h.service, [rec(6, "INFO", long)], ""));
    await post(core.otlp, "/v1/logs", logs(h.service, [rec(7, "ERROR", "from winston")], "winston"));
    await openDetail(page, short(h));
    const lines = sec(page, "logs").getByTestId("log");
    await expect(lines).toHaveCount(8);
    await expect(lines.locator(".lvl")).toHaveText(["trace", "debug", "warn", "fatal", "log", "notice", "info", "error"]);
    await expect(lines.locator(".src")).toHaveText(["console", "console", "console", "console", "console", "console", "otel", "winston"]);
    const filter = page.getByRole("group", { name: "Log levels" });
    await filter.getByRole("checkbox", { name: "warn" }).uncheck();
    await filter.getByRole("checkbox", { name: "fatal" }).uncheck();
    await expect(lines.locator(".lvl")).toHaveText(["trace", "debug", "log", "notice", "info", "error"]);
    await expect(sec(page, "logs").getByRole("heading", { level: 2 })).toHaveText("Logs 6 of 8");
    await filter.getByRole("checkbox", { name: "warn" }).check();
    await filter.getByRole("checkbox", { name: "fatal" }).check();

    const longLine = lines.nth(6);
    const text = () => longLine.locator(".msg").evaluate((el) => el.firstChild?.textContent ?? "");
    expect((await text()).split("\n")).toHaveLength(20);
    const more = longLine.getByRole("button", { name: "Show all 45 lines" });
    await expect(more).toHaveAttribute("aria-expanded", "false");
    await more.click();
    expect(await text()).toBe(long);
    await longLine.getByRole("button", { name: "Show first 20 lines" }).click();
    expect((await text()).split("\n")).toHaveLength(20);
    await expectAxeClean(page, "logs of every level");
  });
});

test.describe("AC-4: Exceptions", () => {
  test("AC-4: an exception shows its type, message and full stack with its frames told apart, links to its span, copies its stack; Show evidence reaches its card", async ({ page, context }) => {
    core = await startCore();
    await allowClipboard(context);
    const o = ordersFailed();
    await send(core.otlp, [o]);
    await openDetail(page, short(o));
    const want = show(short(o)).exceptions ?? [];
    expect(want).toHaveLength(1);
    const e = want[0]!;
    const s = sec(page, "exceptions");
    await expect(s.getByRole("heading", { level: 2 })).toHaveText("Exceptions 1");
    const card = s.getByTestId("exc");
    await expect(card.locator(".exc-type")).toHaveText(e.type!);
    await expect(card.locator(".exc-msg")).toHaveText(e.message);
    await expect(card.locator(".exc-x")).toHaveCount(0);
    expect(await card.locator("pre.stack").textContent()).toBe(e.stack);
    await expect(card.locator("pre.stack span")).toHaveCount(3);
    await expect(card.locator("pre.stack .fr-app")).toHaveText(["    at OrdersService.create (src/orders/service.ts:41:13)", "    at async handler (src/orders/routes.ts:18:5)"]);
    await expect(card.getByTestId("exc-lines")).toHaveText("3 lines");
    await expect(card.getByTestId("det-stack-showall")).toHaveCount(0);
    await card.getByRole("button", { name: "Copy stack" }).click();
    expect(await clipboard(page)).toBe(e.stack);
    await expectAxeClean(page, "the exception of POST /api/orders", [TOAST]);

    // Show evidence on the exception problem reaches the card itself.
    const i = diagnose(short(o)).findIndex((p) => p.type === "exception");
    await page.getByTestId("prob").nth(i).getByRole("button", { name: "Show evidence" }).click();
    await expect(card).toBeFocused();
    await expect(card).toHaveClass(/flash/);
    await expect(card).toBeInViewport();

    // Its span link reveals and selects the span it was recorded on.
    await page.getByTestId("det-collapse-all").click();
    await card.getByRole("button", { name: "pg.query" }).click();
    const insert = page.locator(`#sp-${e.span_id}`);
    await expect(insert).toBeFocused();
    await expect(insert).toHaveAttribute("aria-selected", "true");
    await expect(page.getByTestId("attrs-name")).toHaveText("pg.query");
  });

  test("AC-4: a stack over 30 lines shows its first 30 until Show all, which shows every line; libraries' frames are faint", async ({ page }) => {
    core = await startCore();
    const frames = Array.from({ length: 44 }, (_, i) => (i % 3 === 0 ? `    at Layer.handle (/app/node_modules/express/lib/router/layer.js:${95 + i}:5)` : `    at step${i} (src/report/build.ts:${10 + i}:3)`));
    const stack = ["RangeError: report window too large", ...frames].join("\n");
    const h = http({ path: "/api/report", status: 500, durMs: 30 });
    h.spans[0]!.exception = { type: "RangeError", message: "report window too large", stack, at: h.spans[0]!.end - ms(1) };
    await send(core.otlp, [h]);
    await openDetail(page, short(h));
    const card = sec(page, "exceptions").getByTestId("exc");
    const lines = card.locator("pre.stack > span");
    await expect(lines).toHaveCount(30);
    await expect(card.getByTestId("exc-lines")).toHaveText("45 lines");
    const toggle = card.getByRole("button", { name: "Show all 45 lines" });
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await toggle.click();
    await expect(lines).toHaveCount(45);
    expect(await card.locator("pre.stack").textContent()).toBe(stack);
    await expect(card.locator("pre.stack .fr-lib")).toHaveCount(15);
    await expect(card.locator("pre.stack .fr-app")).toHaveCount(29);
    await expect(card.getByRole("button", { name: "Show first 30 lines" })).toHaveAttribute("aria-expanded", "true");
    await card.getByRole("button", { name: "Show first 30 lines" }).click();
    await expect(lines).toHaveCount(30);
    await expectAxeClean(page, "a long stack");
  });
});

test.describe("AC-5: Request and Response", () => {
  test("AC-5: headers sorted by key with redactions as the chip and a copy for every other value; a JSON body pretty with its numbers and key order exact, a raw view, and a copy of the raw body; the response's headers, and its body not captured", async ({ page, context }) => {
    core = await startCore();
    await allowClipboard(context);
    const o = ordersFailed();
    await send(core.otlp, [o]);
    await openDetail(page, short(o));
    const want = show(short(o));
    const req = sec(page, "request");
    const keys = Object.keys(want.request!.headers!).sort();
    await expect(req.getByRole("heading", { level: 2 })).toHaveText(`Request ${keys.length}`);
    await expect(req.locator(".pay-sub").first()).toHaveText(`Headers · ${keys.length}`);
    const rows = page.getByTestId("request-headers").locator("tr");
    await expect(rows.locator("th")).toHaveText(keys);
    for (const [i, k] of keys.entries()) {
      const v = want.request!.headers![k]!;
      const row = rows.nth(i);
      await expect(row.locator("td").first()).toHaveText(v);
      if (v === "[redacted]") {
        await expect(row.locator(".redacted")).toHaveAttribute("title", "Redacted before it reached disk — the value existed and is hidden");
        await expect(row.getByRole("button")).toHaveCount(0);
      } else await expect(row.getByRole("button", { name: `Copy ${k} value` })).toBeVisible();
    }
    expect(keys.filter((k) => want.request!.headers![k] === "[redacted]")).toEqual(["authorization", "cookie"]);
    await rows.filter({ hasText: "x-request-id" }).getByRole("button", { name: "Copy x-request-id value" }).click();
    expect(await clipboard(page)).toBe("req-7f3a9c");

    const body = want.request!.body!;
    expect(body).toContain('"order_ref":12345678901234567890');
    expect(body).toContain('"card_number":"[redacted]"');
    const pre = page.getByTestId("request-body");
    await expect(page.getByRole("button", { name: "Pretty JSON" })).toHaveAttribute("aria-pressed", "true");
    const pretty = (await pre.textContent())!;
    expect(pretty.startsWith('{\n  "user_id": 7,\n  "order_ref": 12345678901234567890,\n  "items": [\n    {\n      "sku": "A-1",')).toBe(true);
    expect(pretty.replace(/\s+/g, "")).toBe(body.replace(/\s+/g, ""));
    await expect(pre.locator(".redacted")).toHaveText("[redacted]");
    await expect(req.locator(".pay-sub").filter({ hasText: "Body ·" })).toContainText(`Body · ${(new TextEncoder().encode(body).length / 1024).toFixed(1)} KB`);
    await page.getByRole("button", { name: "Raw", exact: true }).click();
    await expect(page.getByRole("button", { name: "Raw", exact: true })).toHaveAttribute("aria-pressed", "true");
    await expect(pre).toHaveText(body);
    await req.getByRole("button", { name: "Copy body" }).click();
    expect(await clipboard(page)).toBe(body);

    const res = sec(page, "response");
    const resKeys = Object.keys(want.response!.headers!).sort();
    await expect(res.getByRole("heading", { level: 2 })).toHaveText(`Response ${resKeys.length}`);
    await expect(page.getByTestId("response-headers").locator("th")).toHaveText(resKeys);
    await expect(page.getByTestId("response-headers").locator("tr").filter({ hasText: "set-cookie" }).locator(".redacted")).toHaveText("[redacted]");
    await expect(page.getByTestId("response-no-body")).toHaveText("Body not captured. Response bodies are not captured in this release — rewynd records response headers only.");
    await expect(page.getByTestId("response-no-body").locator("strong")).toHaveText("Body not captured.");
    await expectAxeClean(page, "the request and response of POST /api/orders", [TOAST]);
  });

  test("AC-5: a body the shim cut at 16 KB is shown raw with 'truncated at 16 KB by the capture shim', scrollable from the keyboard, with no JSON view", async ({ page }) => {
    core = await startCore();
    const c = checkoutDist();
    await send(core.otlp, c.stories);
    await openDetail(page, short(c.stories[0]));
    const body = show(short(c.stories[0])).request!.body!;
    expect(body.endsWith("...[truncated]")).toBe(true);
    await expect(page.getByTestId("request-trunc")).toHaveText("truncated at 16 KB by the capture shim — shown raw, because it no longer parses as JSON");
    await expect(sec(page, "request").locator(".pay-sub").filter({ hasText: "Body ·" })).toContainText("Body · 16.0 KB");
    const pre = page.getByTestId("request-body");
    await expect(pre).toHaveClass(/is-trunc/);
    await expect(pre).toHaveText(body);
    await expect(pre).toHaveAttribute("tabindex", "0");
    await expect(page.getByRole("button", { name: "Pretty JSON" })).toHaveCount(0);
    expect(await pre.evaluate((el) => el.scrollHeight > el.clientHeight)).toBe(true);
    await expectAxeClean(page, "a truncated body");
  });

  test("AC-5: Not captured and Not applicable say why: an SDK without the shim, a job, a GET with no body; recorded query parameters show sorted", async ({ page }) => {
    core = await startCore();
    const t0 = BigInt(Date.now() - 20_000) * 1_000_000n;
    const p = pay502(at(t0, 1));
    const j = emailJob(at(t0, 2));
    const u = usersN1(at(t0, 3));
    await send(core.otlp, [p, j, u]);

    await openDetail(page, short(p));
    for (const side of ["request", "response"]) {
      await expect(page.getByTestId(`${side}-none`)).toHaveText("Not captured. This trace came through an OpenTelemetry SDK that does not send rewynd's header and body attributes.");
      await expect(page.getByTestId(`${side}-none`).locator("strong")).toHaveText("Not captured.");
    }

    await openDetail(page, short(j));
    await expect(page.getByTestId("request-na")).toHaveText("Not applicable. A job has no HTTP request — its context is the consumer span's messaging attributes (select the span above).");
    await expect(page.getByTestId("response-na")).toHaveText("Not applicable. A job has no HTTP response — its context is the consumer span's messaging attributes (select the span above).");
    await expectAxeClean(page, "a job's payloads");

    // The core records no query parameters yet (ingest never fills request.query): a later core's answer carries them.
    await page.route(`**/api/v1/requests/${short(u)}`, async (route) => {
      const res = await route.fetch();
      const answer = (await res.json()) as { request: { request?: { query?: Record<string, string> } } };
      answer.request.request = { ...answer.request.request, query: { page: "2", q: "a b", limit: "10" } };
      await route.fulfill({ response: res, json: answer });
    });
    await openDetail(page, short(u));
    await expect(page.getByTestId("request-no-body")).toHaveText("No body was sent with this GET.");
    await expect(sec(page, "request").locator(".pay-sub").nth(1)).toHaveText("Query parameters");
    await expect(page.getByTestId("request-query").locator("th")).toHaveText(["limit", "page", "q"]);
    await expect(page.getByTestId("request-query").locator("td:nth-child(2)")).toHaveText(["10", "2", "a b"]);
    await expect(page.getByTestId("response-no-body")).toContainText("Body not captured.");
  });
});

test.describe("AC-6: recorded data is text", () => {
  test("AC-6: the XSS fixture's markup in path, header, body, log, SQL, parameter, exception, outbound URL and span name renders literally; no dialog opens and no CSP violation is reported", async ({ page }) => {
    core = await startCore();
    const x = xss();
    await send(core.otlp, [x]);
    await post(core.otlp, "/v1/logs", xssLogs(x));
    let dialogs = 0;
    page.on("dialog", (d) => {
      dialogs++;
      void d.dismiss();
    });
    await page.addInitScript(() => {
      const w = window as unknown as { __csp: string[] };
      w.__csp = [];
      document.addEventListener("securitypolicyviolation", (e) => w.__csp.push(`${e.violatedDirective} ${e.blockedURI}`));
    });
    await openDetail(page, short(x));
    await expect(page.getByTestId("det-header").getByRole("heading", { level: 1 })).toContainText(`/api/x${XSS}`);
    await expect(page.getByTestId("wf").locator('[role="treeitem"]').nth(1).locator(".wf-label")).toHaveText(XSS);
    await expect(page.getByTestId("request-headers").locator("tr").filter({ hasText: "x-note" }).locator("td").first()).toHaveText(XSS);
    await expect(page.getByTestId("request-headers").locator("th").filter({ hasText: "<img" })).toHaveText(XSS);
    await expect(page.getByTestId("response-headers").locator("td").first()).toHaveText(XSS);
    await expect(page.getByTestId("request-body")).toHaveText(`note=${XSS}`);
    await expect(sec(page, "logs").locator(".msg").first()).toContainText(`rendering ${XSS}`);
    await expect(sec(page, "queries").locator(".q-stmt")).toHaveText(`SELECT '${XSS}'`);
    await expect(sec(page, "queries").locator(".q-param")).toHaveText(`$1 ${XSS}`);
    await expect(sec(page, "exceptions").locator(".exc-msg")).toHaveText(XSS);
    await expect(sec(page, "exceptions").locator("pre.stack")).toContainText(XSS);
    await expect(page.getByTestId("out-row").locator(".out-url")).toHaveText(`http://x.test/${XSS}`);
    expect(await page.locator("img, script:not([src]), iframe, object, embed").count()).toBe(0);
    expect(await page.locator(".det-scroll a[href]").count()).toBe(0);
    await expect(page.getByRole("button", { name: "Pretty JSON" })).toHaveCount(0); // a body that is not JSON has no JSON view
    await page.waitForTimeout(500);
    expect(dialogs).toBe(0);
    expect(await page.evaluate(() => (window as unknown as { __csp: string[] }).__csp)).toEqual([]);
    await expectAxeClean(page, "the XSS fixture");
  });
});

test.describe("AC-7: find and the service filter on the sections", () => {
  test("AC-7: find hides the queries, calls, logs and exceptions that do not match and clearing restores them; Only billing dims the others' items with their words at the faint token and full opacity", async ({ page }) => {
    core = await startCore();
    const c = checkoutDist();
    await send(core.otlp, c.stories);
    for (const l of c.logs) await post(core.otlp, "/v1/logs", l);
    await openDetail(page, short(c.stories[0]));
    const q = sec(page, "queries").getByTestId("q");
    const out = page.getByTestId("out-row");
    const lg = sec(page, "logs").getByTestId("log");
    await expect(q).toHaveCount(1);
    await expect(out).toHaveCount(1);
    await expect(lg).toHaveCount(2);
    await expect(lg.locator(".src")).toHaveText(["console · gateway", "winston · billing"]);

    // Only billing: billing's query and log at full strength, gateway's call and log dimmed.
    await page.getByLabel("Show one service").selectOption({ label: "Only billing" });
    await expect(q).not.toHaveClass(/is-dim/);
    await expect(out).toHaveClass(/is-dim/);
    await expect(lg.nth(0)).toHaveClass(/is-dim/);
    await expect(lg.nth(1)).not.toHaveClass(/is-dim/);
    const faint = await page.evaluate(() => {
      const probe = document.createElement("span");
      probe.style.color = "var(--faint)";
      document.body.append(probe);
      const c = getComputedStyle(probe).color;
      probe.remove();
      return c;
    });
    for (const el of [out.locator(".out-url"), lg.nth(0).locator(".msg"), lg.nth(0).locator(".off")]) {
      await expect(el).toHaveCSS("color", faint);
      expect(await el.evaluate((e) => getComputedStyle(e).opacity)).toBe("1");
    }
    expect(await out.evaluate((e) => getComputedStyle(e).opacity)).toBe("1");
    await expectAxeClean(page, "the sections dimmed to billing");
    await page.getByLabel("Show one service").selectOption({ label: "All services" });
    await expect(page.locator(".is-dim")).toHaveCount(0);

    // Find: only what holds the term stays.
    const findBox = page.getByTestId("det-find");
    await findBox.fill("ord_8812");
    await expect(lg.nth(1)).toBeVisible();
    await expect(lg.nth(0)).toBeHidden();
    await expect(q).toBeHidden();
    await expect(out).toBeHidden();
    await findBox.fill("charges");
    await expect(q).toBeVisible();
    await expect(lg.nth(0)).toBeHidden();
    await findBox.fill("3001/CHARGE");
    await expect(out).toBeVisible();
    await expect(q).toBeHidden();
    await findBox.press("Escape");
    for (const el of [q, out, lg.nth(0), lg.nth(1)]) await expect(el).toBeVisible();
    await expect(page.locator(".is-hidden")).toHaveCount(0);
  });

  test("AC-7: find on exceptions and on a run of repeated queries: a run stays while any execution matches", async ({ page }) => {
    core = await startCore();
    const t0 = BigInt(Date.now() - 20_000) * 1_000_000n;
    const o = ordersFailed(at(t0, 1));
    const u = usersN1(at(t0, 2));
    await send(core.otlp, [o, u]);
    await openDetail(page, short(o));
    const card = sec(page, "exceptions").getByTestId("exc");
    await page.getByTestId("det-find").fill("service.ts:41");
    await expect(card).toBeVisible();
    await page.getByTestId("det-find").fill("no-such-text");
    await expect(card).toBeHidden();
    await page.getByTestId("det-find").press("Escape");
    await expect(card).toBeVisible();

    await openDetail(page, short(u));
    const run = sec(page, "queries").getByTestId("q").filter({ has: page.locator(".x") });
    const list = sec(page, "queries").getByTestId("q").filter({ hasText: "ORDER BY" });
    await page.getByTestId("det-find").fill("$1 = 7");
    await expect(run).toBeVisible();
    await expect(list).toBeHidden();
  });
});

test.describe("AC-8: o, the next outbound call", () => {
  test("AC-8: o reveals and selects the next outbound call's span, failed calls first, then the rest, wrapping; with no calls it says so; Help lists it", async ({ page }) => {
    core = await startCore();
    const t0 = BigInt(Date.now() - 20_000) * 1_000_000n;
    const m = http({ path: "/api/fanout", durMs: 120, outbound: [{ url: "http://a.test/ok", status: 200 }, { url: "http://a.test/down", status: 500 }, { url: "http://a.test/missing", status: 404 }, { url: "http://a.test/made", status: 201 }], start: at(t0, 1) });
    const f = feedOk(at(t0, 2));
    await send(core.otlp, [m, f]);
    await openDetail(page, short(m));
    const calls = m.spans.slice(1);
    const order = [calls[1]!, calls[2]!, calls[0]!, calls[3]!, calls[1]!];
    await page.getByTestId("det-scroll").focus();
    for (const s of order) {
      await page.keyboard.press("o");
      const row = page.locator(`#sp-${s.spanId}`);
      await expect(row).toBeFocused();
      await expect(row).toHaveAttribute("aria-selected", "true");
      await expect(page.getByTestId("attrs-name")).toHaveText("POST");
      await expect(page.getByTestId("attrs-span")).toContainText(s.spanId);
    }
    // In the find field, o is a letter, not a shortcut.
    await page.getByTestId("det-find").focus();
    await page.keyboard.press("o");
    await expect(page.getByTestId("det-find")).toHaveValue("o");
    await page.getByTestId("det-find").press("Escape");

    await page.keyboard.press("?");
    await expect(page.getByRole("dialog", { name: "Keyboard" }).locator("tr").filter({ hasText: "Jump to the next outbound call (failed first)" })).toHaveText("oJump to the next outbound call (failed first)");
    await page.keyboard.press("Escape");

    await openDetail(page, short(f));
    await page.getByTestId("det-scroll").focus();
    await page.keyboard.press("o");
    await expect(page.getByTestId("toast")).toHaveText("No outbound calls in this trace");
    await expect(page.getByTestId("det-attrs")).toHaveCount(0);
  });
});

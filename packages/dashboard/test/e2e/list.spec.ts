// The live request list in Chromium against a real core fed through OTLP (REQ-010 to REQ-012,
// NFR-005, NFR-014): requests and jobs appearing, rows updating in place, arrivals held while
// scrolled away or with a detail open, pause, the row's content, clears and evictions, the tape,
// the grid semantics with the 5,000-row cap, the throttled announcements, recorded markup staying
// text, and axe on each state in both themes.

import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { startCore, type Core } from "./core.ts";
import { http, job, logs, ms, newSpanId, post, seed, send, traces, SpanKind } from "./otlp.ts";

let core: Core;

test.afterEach(async () => {
  await core?.stop();
});

/** open loads the list and fails the test on any dialog or CSP violation the page reports. */
async function open(page: Page, theme?: "dark" | "light"): Promise<void> {
  page.on("dialog", (d) => {
    throw new Error(`a dialog opened: ${d.message()}`);
  });
  await page.addInitScript((t) => {
    (window as unknown as { __csp: string[] }).__csp = [];
    addEventListener("securitypolicyviolation", (e) => (window as unknown as { __csp: string[] }).__csp.push(`${e.violatedDirective} ${e.blockedURI}`));
    if (t) localStorage.setItem("rewynd.theme", t);
  }, theme);
  await page.goto(core.url);
}

const grid = (page: Page) => page.getByRole("grid", { name: "Recorded requests, newest first" });
const row = (page: Page, id: string) => page.locator(`[role="row"][data-id="${id}"]`);
const firstRow = (page: Page) => page.locator('[role="row"][aria-rowindex="1"]');
const cspViolations = (page: Page) => page.evaluate(() => (window as unknown as { __csp: string[] }).__csp);

async function expectAxeClean(page: Page, what: string): Promise<void> {
  const result = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  const bad = result.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
  expect(bad.map((v) => `${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(" ")).join(", ")})`), what).toEqual([]);
}

test("AC-1: the first paint loads 200 rows, and a request and a job posted through OTLP appear at the top within 1 s", async ({ page }) => {
  core = await startCore();
  await seed(core.otlp, 260);
  await open(page);
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "200");
  await expect(page.getByTestId("list-count")).toHaveText("260 recorded");

  // Each story starts when it is sent, so each is the newest when it arrives.
  for (const make of [() => http({ method: "POST", path: "/api/orders", route: "/api/orders", status: 201, durMs: 31 }), () => job({ queue: "email.send", durMs: 120 })]) {
    const story = make();
    await send(core.otlp, [story]);
    const committed = Date.now();
    await expect(firstRow(page)).toHaveAttribute("data-id", story.traceId, { timeout: 1000 });
    test.info().annotations.push({ type: "commit-to-visible", description: `${story.spans[0]!.name}: ${Date.now() - committed} ms` });
  }
  await expect(firstRow(page).locator(".badge-job")).toHaveText("JOB");
  await expect(row(page, (await firstRow(page).getAttribute("data-id"))!).locator(".c-st")).toHaveText("ok");
});

test("AC-2: later batches update a shown row in place, and an earlier-starting entry span replaces its root, with no duplicate row", async ({ page }) => {
  core = await startCore();
  await seed(core.otlp, 5);
  await open(page);
  // billing's span arrives first: the row is billing's.
  const t0 = BigInt(Date.now()) * 1_000_000n;
  const billing = http({ service: "billing", method: "POST", path: "/charge", route: "/charge", start: t0 + ms(20), durMs: 60 });
  const traceId = billing.traceId;
  await send(core.otlp, [billing]);
  const r = row(page, traceId);
  await expect(r.locator(".c-req .p")).toHaveText("/charge");
  await expect(r.locator(".c-svc")).toHaveText("billing");
  await expect(r.locator(".c-cnt")).toHaveText("0 · 0 · 0 · 0");

  // The gateway's earlier entry span replaces the root; later batches add a query, a log and an exception.
  const gatewayRoot = newSpanId();
  await post(
    core.otlp,
    "/v1/traces",
    traces([
      {
        service: "gateway",
        spans: [
          {
            traceId,
            spanId: gatewayRoot,
            name: "POST /api/checkout",
            kind: SpanKind.server,
            start: t0,
            end: t0 + ms(1240),
            error: true,
            attrs: { "http.request.method": "POST", "url.path": "/api/checkout", "http.route": "/api/checkout", "http.response.status_code": 502 },
            exception: { type: "UpstreamError", message: "billing answered 500", at: t0 + ms(1200) },
          },
          { traceId, spanId: newSpanId(), parentSpanId: gatewayRoot, name: "q", kind: SpanKind.client, start: t0 + ms(2), end: t0 + ms(9), attrs: { "db.system": "postgresql", "db.statement": "SELECT 1" } },
        ],
      },
    ]),
  );
  await post(core.otlp, "/v1/logs", logs("gateway", [{ traceId, spanId: gatewayRoot, at: t0 + ms(5), level: "ERROR", message: "checkout failed" }]));

  await expect(r.locator(".c-req .p")).toHaveText("/api/checkout");
  await expect(r.locator(".c-svc")).toHaveText("gateway");
  await expect(r.locator(".c-st")).toHaveText("502");
  await expect(r.locator(".c-dur")).toHaveText("1.24s");
  await expect(r.locator(".c-cnt")).toHaveText("1 · 0 · 1 · 1");
  await expect(r.locator(".flag")).toHaveText(["error", "slow"]);
  await expect(page.locator(`[role="row"][data-id="${traceId}"]`)).toHaveCount(1);
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "6");
});

test("AC-3: scrolled away, arrivals do not move the row under the pointer; the indicator shows them and scrolls to the top", async ({ page }) => {
  core = await startCore();
  await seed(core.otlp, 300);
  await open(page);
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "200");
  const list = page.getByTestId("list-main");
  await list.evaluate((el) => (el.scrollTop = 40 * 32));
  await page.mouse.move(640, 400);
  const under = async () => page.evaluate(() => document.elementFromPoint(640, 400)?.closest('[role="row"]')?.getAttribute("data-id"));
  const before = await under();
  expect(before).toBeTruthy();

  const fresh = [http({ path: "/a" }), http({ path: "/b" }), http({ path: "/c", status: 500 }), job({ queue: "q" })];
  await send(core.otlp, fresh);
  await expect(page.getByTestId("new-pill")).toHaveText("4 new requests ↑");
  expect(await under(), "the row under the pointer stays").toBe(before);
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "200");

  await page.getByTestId("new-pill").click();
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "204");
  expect(await list.evaluate((el) => el.scrollTop)).toBe(0);
  await expect(firstRow(page)).toHaveClass(/is-sel/);
  await expect(firstRow(page).locator(".req")).toBeFocused();
  await expect(page.getByTestId("new-pill")).toHaveCount(0);
});

test("AC-3: with another request's detail open, arrivals wait behind the indicator", async ({ page }) => {
  core = await startCore();
  await seed(core.otlp, 20);
  await open(page);
  const top = await firstRow(page).getAttribute("data-id");
  await firstRow(page).locator(".req").click();
  await expect(page).toHaveURL(/\/requests\/[0-9a-f]{8,}$/);
  await send(core.otlp, [http({ path: "/while-away" }), http({ path: "/while-away-2" })]);
  await page.waitForTimeout(1200); // two head ticks while the detail is open
  await page.goBack();
  await expect(page.getByTestId("new-pill")).toHaveText("2 new requests ↑");
  await expect(firstRow(page)).toHaveAttribute("data-id", top!);
  await page.getByTestId("new-pill").click();
  await expect(firstRow(page).locator(".c-req .p")).toHaveText(/\/while-away/);
});

test("AC-4: pause freezes the list and counts arrivals; the tag reads PAUSED; resuming applies them", async ({ page }) => {
  core = await startCore();
  await seed(core.otlp, 30);
  await open(page);
  await expect(page.getByTestId("conn-tag")).toHaveText("LIVE");
  const top = await firstRow(page).getAttribute("data-id");
  const pause = page.getByTestId("req-pause");
  await pause.click();
  await expect(pause).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByTestId("conn-tag")).toHaveText("PAUSED");
  await expect(page.getByTestId("live-region")).toHaveText("Live paused. New requests are counted, not shown.");

  const seven = Array.from({ length: 7 }, (_, i) => http({ path: `/held/${i}` }));
  await send(core.otlp, seven);
  await expect(pause).toHaveText("Resume live · 7 new");
  await expect(firstRow(page)).toHaveAttribute("data-id", top!);
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "30");
  await expect(page.getByTestId("new-pill")).toHaveCount(0);

  await page.keyboard.press("p");
  await expect(pause).toHaveAttribute("aria-pressed", "false");
  await expect(pause).toHaveText("Pause live");
  await expect(page.getByTestId("conn-tag")).toHaveText("LIVE");
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "37");
  await expect(page.getByTestId("live-region")).toHaveText("Live resumed.");
});

test("AC-5: a row shows id, JOB badge, method or operation, path or label, status, duration, service, counts, flags and a live relative time", async ({ page }) => {
  core = await startCore();
  const t = BigInt(Date.now()) * 1_000_000n;
  const users = http({ method: "GET", path: "/api/users/42", route: "/api/users/:id", queries: 10, sameQuery: true, durMs: 15, start: t - ms(3000) });
  const orders = http({ method: "POST", path: "/api/orders", route: "/api/orders", status: 500, durMs: 1240, queries: 2, outbound: [{ url: "http://x/y", status: 200 }], exception: { type: "TypeError", message: "boom" }, start: t - ms(2000) });
  const notFound = http({ method: "GET", path: "/api/items/9", route: "/api/items/:id", status: 404, durMs: 6, start: t - ms(1000) });
  const email = job({ op: "process", queue: "email.send", failed: true, durMs: 97, start: t });
  await send(core.otlp, [users, orders, notFound, email]);
  await open(page);

  const shortOf = async (id: string) => (await row(page, id).locator(".c-id").textContent())!;
  expect(await shortOf(users.traceId)).toBe(users.traceId.slice(0, 8));

  const u = row(page, users.traceId);
  await expect(u.locator(".c-req .m")).toHaveText("GET");
  await expect(u.locator(".c-req .p")).toHaveText("/api/users/42");
  await expect(u.locator(".c-req")).toHaveAttribute("title", "route /api/users/:id");
  await expect(u.locator(".c-st")).toHaveText("200");
  await expect(u.locator(".c-dur")).toHaveText("15ms");
  await expect(u.locator(".c-svc")).toHaveText("api");
  await expect(u.locator(".c-cnt")).toHaveText("10 · 0 · 0 · 0");
  await expect(u.locator(".flag")).toHaveText(["N+1"]);

  const o = row(page, orders.traceId);
  await expect(o.locator(".c-st")).toHaveText("500");
  await expect(o.locator(".c-dur")).toHaveText("1.24s");
  await expect(o.locator(".c-cnt")).toHaveText("2 · 1 · 0 · 1");
  await expect(o.locator(".c-cnt .e")).toHaveText("1");
  await expect(o.locator(".flag")).toHaveText(["error", "slow"]);
  await expect(o).toHaveClass(/s-err/);

  await expect(row(page, notFound.traceId)).toHaveClass(/s-warn/);
  await expect(row(page, notFound.traceId).locator(".flag")).toHaveCount(0);

  const e = row(page, email.traceId);
  await expect(e.locator(".badge-job")).toHaveText("JOB");
  await expect(e.locator(".c-req .m")).toHaveText("process");
  await expect(e.locator(".c-req .p")).toHaveText("email.send");
  await expect(e.locator(".c-st")).toHaveText("fail");
  await expect(e.locator(".c-svc")).toHaveText("worker");
  await expect(e.locator(".flag")).toHaveText(["error"]);
  await expect(e.locator(".req")).toHaveAttribute("aria-label", /^Job process email\.send, fail, 97ms, worker, flagged error, \d+s ago$/);

  // Status colours are the export's: 2xx green, 4xx yellow, 5xx and a failed job red.
  const colour = (sel: string) => page.locator(sel).first().evaluate((el) => getComputedStyle(el).color);
  const token = (name: string) => page.evaluate((n) => {
    const probe = document.createElement("span");
    probe.style.color = `var(${n})`;
    document.body.append(probe);
    const c = getComputedStyle(probe).color;
    probe.remove();
    return c;
  }, name);
  expect(await colour(`[data-id="${users.traceId}"] .c-st`)).toBe(await token("--ok"));
  expect(await colour(`[data-id="${notFound.traceId}"] .c-st`)).toBe(await token("--warn"));
  expect(await colour(`[data-id="${orders.traceId}"] .c-st`)).toBe(await token("--err"));
  expect(await colour(`[data-id="${email.traceId}"] .c-st`)).toBe(await token("--err"));

  // The relative time updates; the absolute local time with milliseconds is its title.
  const ago = u.locator(".c-ago");
  await expect(ago).toHaveAttribute("title", /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\.\d{3}$/);
  const first = await ago.textContent();
  await expect(ago).not.toHaveText(first!, { timeout: 2500 });
  await expect(ago).toHaveText(/^\d+s ago$/);

  // On keyboard focus the selected row shows its start time and route.
  await page.keyboard.press("g");
  await page.keyboard.press("j");
  await page.keyboard.press("j");
  await page.keyboard.press("j");
  const focused = row(page, users.traceId);
  await expect(focused.locator(".req")).toBeFocused();
  await expect(focused.locator(".row-tip")).toBeVisible();
  await expect(focused.locator(".row-tip")).toHaveText(/^started \d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\.\d{3} · route \/api\/users\/:id$/);
  await expect(focused.locator(".req")).toHaveAccessibleDescription(/route \/api\/users\/:id/);
});

test("AC-6: rewynd clear and the MCP clear tool empty the open list within 2 s, and the count follows", async ({ page }) => {
  core = await startCore();
  await seed(core.otlp, 40);
  await open(page);
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "40");

  expect(core.cli(["clear"]).code).toBe(0);
  const cleared = Date.now();
  await expect(page.getByTestId("onb-cleared").getByRole("heading", { level: 1 })).toHaveText("Buffer cleared — waiting for the next request", { timeout: 2000 });
  await expect(page.getByTestId("list-count")).toHaveText("0 recorded", { timeout: 2000 - (Date.now() - cleared) });

  await seed(core.otlp, 12);
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "12");
  await expect(page.getByTestId("list-count")).toHaveText("12 recorded", { timeout: 2000 });

  const mcp = [
    { jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "e2e", version: "1" } } },
    { jsonrpc: "2.0", method: "notifications/initialized" },
    { jsonrpc: "2.0", id: 2, method: "tools/call", params: { name: "clear", arguments: {} } },
  ];
  const answer = await core.mcp(mcp, 2);
  const reply = answer as { error?: unknown; result?: { isError?: boolean } };
  expect(reply.error, "the clear tool answered").toBeUndefined();
  expect(reply.result?.isError ?? false).toBe(false);
  await expect(page.getByTestId("onb-cleared")).toBeVisible({ timeout: 2000 });
  await expect(page.getByTestId("list-count")).toHaveText("0 recorded", { timeout: 2000 });
});

test("AC-6: rows the prune loop evicts leave the list within 2 s of the prune", async ({ page }) => {
  core = await startCore({ maxRequests: 20 });
  await seed(core.otlp, 45);
  await open(page);
  await expect(page.getByTestId("list-count")).toHaveText(/^(45|20) recorded$/);
  // The prune loop runs every 15 s; the count drops to 20 when it has.
  await expect(page.getByTestId("list-count")).toHaveText("20 recorded", { timeout: 20_000 });
  const pruned = Date.now();
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "20", { timeout: 2000 });
  test.info().annotations.push({ type: "prune-to-list", description: `${Date.now() - pruned} ms after the count changed` });
});

test("AC-7: the tape draws one tick per flow with the design language's encoding, and a click selects and centres its request", async ({ page }) => {
  core = await startCore();
  await seed(core.otlp, 240);
  await open(page);
  const tape = page.getByTestId("tape");
  await expect(tape.locator("i")).toHaveCount(200); // the 200 rows held, up to 220
  await expect(tape).toHaveAttribute("aria-label", /^Tape of the last 200 recorded flows: \d+ errors, \d+ with N\+1 in the buffer\. Each tick is one flow, taller is slower, newest on the right\.$/);

  const ticks = await tape.locator("i").evaluateAll((els) => els.map((el) => ({ id: el.getAttribute("data-id")!, cls: el.className, h: el.getBoundingClientRect().height })));
  const rows = await page.evaluate(async () => {
    const res = await fetch("/api/v1/requests?limit=200");
    return ((await res.json()) as { items: { request: { id: string; status_code: number; error: boolean; kind?: string; duration_ms: number; detections?: { type: string }[] } }[] }).items.map((i) => i.request);
  });
  expect(ticks.at(-1)!.id, "newest on the right").toBe(rows[0]!.id);
  expect(ticks[0]!.id, "oldest on the left").toBe(rows.at(-1)!.id);
  for (const tk of ticks) {
    const r = rows.find((x) => x.id === tk.id)!;
    const err = r.error || r.status_code >= 500;
    const n1 = (r.detections ?? []).some((d) => d.type === "n_plus_one");
    expect(tk.cls.includes("t-5xx"), `${tk.id} t-5xx`).toBe(err);
    expect(tk.cls.includes("t-n1"), `${tk.id} t-n1`).toBe(!err && n1);
    expect(tk.cls.includes("t-4xx"), `${tk.id} t-4xx`).toBe(!err && !n1 && r.kind !== "job" && r.status_code >= 400);
    expect(tk.cls.includes("t-job"), `${tk.id} t-job`).toBe(r.kind === "job");
    expect(tk.cls.includes("is-out"), "no filters: nothing faded").toBe(false);
    const want = 4 + (22 * Math.min(1, Math.log10(r.duration_ms + 1) / Math.log10(1241)));
    expect(Math.abs(tk.h - want), `${tk.id} height`).toBeLessThan(0.6);
  }

  // A tick from far down the list: its row is selected and scrolled to the middle.
  const target = ticks[20]!.id;
  await tape.locator(`i[data-id="${target}"]`).click();
  const picked = row(page, target);
  await expect(picked).toHaveClass(/is-sel/);
  await expect(tape.locator(`i[data-id="${target}"]`)).toHaveClass(/is-sel/);
  const list = await page.getByTestId("list-main").boundingBox();
  const box = await picked.boundingBox();
  const rowsTop = list!.y + 28;
  expect(Math.abs(box!.y + box!.height / 2 - (rowsTop + (list!.height - 28) / 2))).toBeLessThan(20);
});

test("AC-8: rows are virtualized with grid semantics, the page holds at most 5,000 rows and ends with load older", async ({ page }) => {
  core = await startCore({ maxRequests: 6000 });
  await seed(core.otlp, 5400, 30 * 60_000);
  await open(page);
  const g = grid(page);
  await expect(g).toHaveAttribute("aria-rowcount", "200");
  const rendered = await page.locator('[role="row"]').count();
  expect(rendered, "only the rows in view and the overscan are in the DOM").toBeLessThan(60);
  const indexes = await page.locator('[role="row"]').evaluateAll((els) => els.map((el) => Number(el.getAttribute("aria-rowindex"))));
  expect(indexes[0]).toBe(1);
  expect(indexes).toEqual([...indexes].sort((a, b) => a - b));

  // Scrolling to the end loads the next 200 each time, until the page holds 5,000.
  const list = page.getByTestId("list-main");
  for (let n = 200; n < 5000; n += 200) {
    await list.evaluate((el) => (el.scrollTop = el.scrollHeight));
    await expect(g).toHaveAttribute("aria-rowcount", String(n + 200));
  }
  await list.evaluate((el) => (el.scrollTop = el.scrollHeight));
  await page.waitForTimeout(700);
  await expect(g).toHaveAttribute("aria-rowcount", "5000");
  const lastIndex = await page.locator('[role="row"]').evaluateAll((els) => Math.max(...els.map((el) => Number(el.getAttribute("aria-rowindex")))));
  expect(lastIndex).toBe(5000);

  // At the cap, load older slides the window down: still 5,000 rows, no longer the newest.
  const newest = await page.evaluate(async () => ((await (await fetch("/api/v1/requests?limit=1")).json()) as { items: { request: { id: string } }[] }).items[0]!.request.id);
  await page.getByTestId("load-older").click();
  await list.evaluate((el) => (el.scrollTop = 0));
  await expect(firstRow(page)).not.toHaveAttribute("data-id", newest);
  await expect(g).toHaveAttribute("aria-rowcount", "5000");
  // A new arrival waits; showing it goes back to the newest page.
  await send(core.otlp, [http({ path: "/after-the-slide" })]);
  await expect(page.getByTestId("new-pill")).toHaveText("1 new request ↑");
  await page.getByTestId("new-pill").click();
  await expect(firstRow(page).locator(".c-req .p")).toHaveText("/after-the-slide");
  await expect(g).toHaveAttribute("aria-rowcount", "200");
});

test("AC-8: new arrivals are announced as one polite summary at most every 5 s", async ({ page }) => {
  core = await startCore();
  await seed(core.otlp, 10);
  await open(page);
  await page.evaluate(() => {
    const seen: { at: number; text: string }[] = [];
    (window as unknown as { __said: typeof seen }).__said = seen;
    const region = document.querySelector('[data-testid="live-region"]')!;
    new MutationObserver(() => seen.push({ at: Date.now(), text: region.textContent ?? "" })).observe(region, { childList: true, subtree: true, characterData: true });
  });
  await expect(page.getByTestId("live-region")).toHaveAttribute("aria-live", "polite");
  const end = Date.now() + 12_500;
  let n = 0;
  while (Date.now() < end) {
    await send(core.otlp, [http({ path: `/burst/${n++}`, status: n % 5 === 0 ? 500 : 200 })]);
    await page.waitForTimeout(250);
  }
  await page.waitForTimeout(5500);
  const said = (await page.evaluate(() => (window as unknown as { __said: { at: number; text: string }[] }).__said)).filter((s) => s.text !== "");
  expect(said.length).toBeGreaterThanOrEqual(2);
  for (const s of said) expect(s.text).toMatch(/^\d+ new requests?(, \d+ errors?)?$/);
  for (let i = 1; i < said.length; i++) expect(said[i]!.at - said[i - 1]!.at, `announcement ${i}`).toBeGreaterThanOrEqual(4900);
  const total = said.reduce((sum, s) => sum + Number(/^(\d+)/.exec(s.text)![1]), 0);
  expect(total, "every arrival is in a summary").toBe(n);
});

test("NFR-005: recorded markup in a path renders as text; no dialog opens and no CSP violation is reported", async ({ page }) => {
  core = await startCore();
  const hostile = [
    http({ path: "/<img src=x onerror=alert(1)>", route: '/"><script>alert(1)</script>' }),
    http({ service: "<b>svc</b>", method: "GET", path: '/"><script>alert(2)</script>' }),
  ];
  await send(core.otlp, hostile);
  await open(page);
  await expect(row(page, hostile[0]!.traceId).locator(".c-req .p")).toHaveText("/<img src=x onerror=alert(1)>");
  await expect(row(page, hostile[0]!.traceId).locator(".c-req")).toHaveAttribute("title", 'route /"><script>alert(1)</script>');
  await expect(row(page, hostile[1]!.traceId).locator(".c-req .p")).toHaveText('/"><script>alert(2)</script>');
  await expect(row(page, hostile[1]!.traceId).locator(".c-svc")).toHaveText("<b>svc</b>");
  expect(await page.locator(".rows img, .rows script, .rows b:not(.c-cnt b)").count()).toBe(0);
  await page.waitForTimeout(1500);
  expect(await cspViolations(page)).toEqual([]);
});

for (const theme of ["dark", "light"] as const) {
  test(`NFR-014: axe finds no serious or critical violation on the live, new-arrivals and paused list (${theme === "dark" ? "Mocha" : "Latte"})`, async ({ page }) => {
    core = await startCore();
    await seed(core.otlp, 120);
    await open(page, theme);
    await expect(grid(page)).toHaveAttribute("aria-rowcount", "120");
    await expectAxeClean(page, "live");
    await page.getByTestId("list-main").evaluate((el) => (el.scrollTop = 600));
    await send(core.otlp, [http({ path: "/x" }), http({ path: "/y" })]);
    await expect(page.getByTestId("new-pill")).toBeVisible();
    await expectAxeClean(page, "new arrivals");
    await page.getByTestId("req-pause").click();
    await send(core.otlp, [http({ path: "/z" })]);
    await expect(page.getByTestId("req-pause")).toHaveText(/Resume live · \d+ new/);
    await expectAxeClean(page, "paused");
    await page.keyboard.press("?");
    await expect(page.getByRole("dialog", { name: "Keyboard" })).toContainText("Pause / resume live");
  });
}

test("NFR-014: axe finds no serious or critical violation on the first-load skeleton", async ({ page }) => {
  core = await startCore();
  await seed(core.otlp, 20);
  let release = () => {};
  const held = new Promise<void>((r) => (release = r));
  await page.route("**/api/v1/head", async (route) => {
    await held;
    await route.continue().catch(() => undefined);
  });
  await open(page);
  await expect(page.getByRole("status", { name: "Connecting to the rewynd core" })).toBeVisible();
  await expectAxeClean(page, "loading");
  release();
  await expect(grid(page)).toHaveAttribute("aria-rowcount", "20");
});

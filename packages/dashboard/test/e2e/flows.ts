// Journeys A to D of the requirements (§4) and the prototype's six other flows, driven in Chromium
// against a real core: eval-seed's dashboard fixtures, arrivals and late data posted through OTLP,
// clears from the dashboard and from `rewynd clear`, and the core killed, started again and
// replaced by another build, where the prototype has its sim- controls. journeys.spec.ts runs them
// with a screenshot of each state, security.spec.ts with every non-loopback request aborted, and
// a11y.spec.ts with axe on each state. Each flow tells reach every prototype state it reaches, with
// the action that reached it and what was observed; per-card details stay in the per-card specs.

import { expect, type BrowserContext, type Locator, type Page } from "@playwright/test";
import { buildVersion, evalSeed, startCore, type Core } from "./core.ts";
import { FIXTURE_COUNT, FIXTURES, short } from "./fixtures.ts";
import { checkoutOrphan, http, ms, ordersFailed, ordersLogs, post, send } from "./otlp.ts";

/** reach is told each prototype state a flow reaches: its id, the action that reached it, and what was observed. */
export type Reach = (state: string, action: string, observed: string) => Promise<void>;

export type FlowRun = { page: Page; context: BrowserContext; core: Core; reach: Reach };

export type Flow = {
  /** The prototype's flow id. */
  id: string;
  title: string;
  /** What the core holds when the flow starts: eval-seed's dashboard fixtures, or nothing (first run). */
  seed: "fixtures" | "empty";
  run(f: FlowRun): Promise<void>;
};

/** startFlowCore starts a core holding what flow starts from. */
export async function startFlowCore(flow: Flow): Promise<Core> {
  const core = await startCore();
  if (flow.seed === "fixtures") evalSeed(core, "dashboard");
  return core;
}

// ---- helpers ------------------------------------------------------------------------------------

export const grid = (page: Page): Locator => page.locator('[role="grid"]');
export const rowOf = (page: Page, id: string): Locator => page.locator(`[role="grid"] [data-id="${id}"]`);
export const listCount = (page: Page): Locator => page.getByTestId("list-count");
export const searchBox = (page: Page): Locator => page.getByRole("searchbox", { name: "Search path or request id" });
const wfRows = (page: Page) => page.getByTestId("wf").locator('[role="treeitem"]');
const wfRow = (page: Page, name: string | RegExp) => wfRows(page).filter({ has: page.locator(".wf-label", { hasText: name }) });
/** wfRowAbout is the waterfall row whose second line (a query's statement, a call's URL) holds text. */
const wfRowAbout = (page: Page, text: string) => wfRows(page).filter({ has: page.locator(".wf-sub", { hasText: text }) });

export async function allowClipboard(context: BrowserContext, core: Core): Promise<void> {
  await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin: core.url });
}

export const clipboard = (page: Page): Promise<string> => page.evaluate(() => navigator.clipboard.readText());

/** openList opens the dashboard on its live list of n recorded flows. */
export async function openList(page: Page, core: Core, n: number): Promise<void> {
  await page.goto(core.url);
  await expect(listCount(page)).toHaveText(`${n} recorded`);
}

/**
 * appearsWithin waits, frame by frame, until the list's top row is id, and returns how long after
 * the core committed it (the post's answer) that was. It fails past deadlineMs: the one assertion
 * here that polls with a deadline ("appears within 1 s", REQ-010, REQ-070).
 */
export async function appearsWithin(page: Page, id: string, committedAt: number, deadlineMs: number): Promise<number> {
  const left = deadlineMs - (Date.now() - committedAt);
  await page.waitForFunction((want) => document.querySelector('[role="grid"] [role="row"]')?.getAttribute("data-id") === want, id, {
    polling: "raf",
    timeout: Math.max(1, left),
  });
  return Date.now() - committedAt;
}

/** markPage marks the document, so stillSamePage can tell that nothing reloaded it. */
const markPage = (page: Page) => page.evaluate(() => ((window as unknown as { __e2eSamePage: boolean }).__e2eSamePage = true));
const stillSamePage = (page: Page) => page.evaluate(() => (window as unknown as { __e2eSamePage?: boolean }).__e2eSamePage === true);

/**
 * endpointRow is the load view's row of an endpoint ("GET /api/users"), found by its Requests
 * button, whose name starts with the endpoint's service while the scope holds several; p95Of and
 * maxOf are its cells.
 */
const endpointRow = (page: Page, what: string) =>
  page.getByTestId("load-row").filter({ has: page.getByRole("button", { name: new RegExp(`^Requests of (\\S+ )?${what.replace(/[.*+?^${}()|[\]\\/]/g, "\\$&")}$`) }) });
const p95Of = (row: Locator) => row.locator("td").nth(3);
const maxOf = (row: Locator) => row.locator("td").nth(4);

/** problem is the Problems block's nth item. */
const problem = (page: Page, n: number) => page.getByTestId("det-problems").getByTestId("prob").nth(n);

/** The prompt Copy for agent copies (REQ-053 criterion 3). */
const agentPrompt = (id: string, what: string) => `Use rewynd to debug request ${id} (${what}). Call the rewynd MCP tool diagnose with id "${id}", then get_request for the full trace.`;

/** mcpCall runs one tool through a `rewynd mcp` session on core's database, as a coding agent does, and returns its structured output. */
export async function mcpCall(core: Core, name: string, args: object): Promise<Record<string, unknown>> {
  const answer = (await core.mcp(
    [
      { jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "e2e-agent", version: "1" } } },
      { jsonrpc: "2.0", method: "notifications/initialized" },
      { jsonrpc: "2.0", id: 2, method: "tools/call", params: { name, arguments: args } },
    ],
    2,
  )) as { error?: unknown; result?: { isError?: boolean; structuredContent?: Record<string, unknown> } };
  expect(answer.error, `${name} answered`).toBeUndefined();
  expect(answer.result?.isError ?? false, `${name} succeeded`).toBe(false);
  return answer.result!.structuredContent!;
}

/** usersRequests are GET /api/users as the app serves it: count requests of durMs, a second apart from start, each with queries queries (an N+1 when same). */
function usersRequests(count: number, durMs: number, queries: number, start: bigint) {
  return Array.from({ length: count }, (_, k) => http({ method: "GET", path: "/api/users", route: "/api/users", queries, sameQuery: queries > 1, durMs, start: start + ms(k * 1000) }));
}

const nowNs = () => BigInt(Date.now()) * 1_000_000n;

// ---- the flows ----------------------------------------------------------------------------------

/** Journey A, "the endpoint just broke, show me why": open-detail-orders-500 → det-problem-evidence → det-copy-agent. */
const journeyA: Flow = {
  id: "journey-a-endpoint-broke",
  title: "Journey A: the failing POST /api/orders arrives, its detail opens on the exception and the failed INSERT, and goes to the agent",
  seed: "fixtures",
  async run({ page, context, core, reach }) {
    await allowClipboard(context, core);
    await openList(page, core, FIXTURE_COUNT);

    // The developer clicks the button in their own frontend: the app exports its failing request.
    const failing = ordersFailed();
    await send(core.otlp, [failing]);
    const took = await appearsWithin(page, failing.traceId, Date.now(), 1000);
    await post(core.otlp, "/v1/logs", ordersLogs(failing));
    const top = grid(page).locator('[role="row"]').first();
    await expect(top.locator(".flag-err")).toHaveText("error");
    await expect(top.locator(".c-st")).toHaveText("500");
    await reach("requests-live", "OTLP/HTTP export of the app's failing POST /api/orders", `appeared at the top of the live list ${took} ms after the core committed it, status 500 and flagged error`);

    await top.click();
    await expect(page.getByTestId("det-header")).toContainText("/api/orders");
    await expect(problem(page, 0)).toContainText("QueryFailedError");
    await expect(problem(page, 0)).toContainText('null value in column "total"');
    // The failed query, with its parameters, under the service call under the handler span.
    const insert = page.getByTestId("q").filter({ hasText: "INSERT INTO orders" });
    await expect(insert.getByTestId("q-params")).toHaveText(/^\$1\s*7\s*\$2\s*null$/);
    await expect(wfRowAbout(page, "INSERT INTO orders")).toHaveAttribute("aria-level", "3");
    await expect(wfRowAbout(page, "INSERT INTO orders").locator(".err-word")).toHaveText("error");
    await reach("detail-orders-500", "open-detail-orders-500: the row clicked", "the detail opened on its header and Problems: the QueryFailedError with its message first, then the failed INSERT, listed with its parameters $1 7 and $2 null and nested under OrdersService.create under the handler span");

    await problem(page, 0).getByTestId("det-problem-evidence").click();
    const card = page.getByTestId("exc").first();
    await expect(card).toBeFocused();
    await expect(card).toContainText("at OrdersService.create (src/orders/service.ts:41:13)");
    await reach("detail-orders-500", "det-problem-evidence: Show evidence on the exception", "the QueryFailedError card scrolled into view, highlighted and focused, its stack's top frame at OrdersService.create (src/orders/service.ts:41:13)");

    const id = short(failing.traceId);
    await page.getByRole("button", { name: "Copy for agent" }).click();
    await expect(page.locator("#det-copy-agent")).toHaveText("Copied for agent");
    expect(await clipboard(page)).toBe(agentPrompt(id, "POST /api/orders → 500"));
    await reach("detail-orders-500", "det-copy-agent: Copy for agent", `"Copied for agent"; the clipboard holds the prompt naming ${id} and the diagnose and get_request tools`);
  },
};

/** Journey B, "it's slow, is it N+1?": open-detail-users-n1 → det-toggle-group → det-nav-load → load-save-baseline → load-save-submit → load-compare → load-match-scope. */
const journeyB: Flow = {
  id: "journey-b-n-plus-one",
  title: "Journey B: GET /api/users's N+1 is one ×10 row, a baseline saved before the fix compares p95 340ms → 120ms after it",
  seed: "fixtures",
  async run({ page, core, reach }) {
    // Before the fix: the app's GET /api/users runs ten identical queries and takes 340 ms.
    await send(core.otlp, usersRequests(20, 340, 10, nowNs() - ms(60_000)));
    const total = FIXTURE_COUNT + 20;
    await openList(page, core, total);
    await searchBox(page).fill("/api/users");
    await expect(listCount(page)).toHaveText(`Showing 21 of ${total} recorded`);
    await reach("requests-live", "req-search: /api/users", "21 of the recorded flows match, each flagged N+1");

    await rowOf(page, FIXTURES.users).click();
    const group = page.getByTestId("wf-group");
    await expect(group.locator(".x")).toHaveText("×10");
    await expect(group.locator(".wf-label")).toHaveText("SELECT id, title FROM posts WHERE user_id = ?");
    await expect(group.locator(".flag-n1")).toHaveText("N+1");
    await reach("detail-users-n1", "open-detail-users-n1: the N+1 row clicked", "the ten identical SELECT … WHERE user_id = ? are one ×10 row marked N+1 in the waterfall");

    await group.getByRole("button", { name: "Expand 10 repeated queries" }).click();
    const execs = page.getByTestId("wf").locator(".wf-exec");
    await expect(execs.locator(".wf-sub")).toHaveText(Array.from({ length: 10 }, (_, k) => `$1 = ${k + 1}`));
    await reach("detail-users-n1-expanded", "det-toggle-group: Expand 10 repeated queries", "the ten executions in order, each with its parameter, $1 = 1 to $1 = 10");

    await page.getByTestId("req-nav-load").click();
    await expect(page).toHaveURL(/\/load$/);
    const users = endpointRow(page, "GET /api/users");
    await expect(p95Of(users)).toHaveText("340ms");
    await reach("load-all", "det-nav-load: Load", "the whole buffer's figures; GET /api/users has p95 340ms");

    // The baseline covers the requests before the fix: the last 20 flows.
    await page.getByTestId("load-scope-last").fill("20");
    await page.getByTestId("load-scope-last").press("Enter");
    await expect(page.getByTestId("scope-sum")).toContainText("20");
    await page.getByTestId("load-save-baseline").click();
    await expect(page.getByTestId("save-name")).toBeFocused();
    await page.getByTestId("save-name").fill("before");
    await reach("load-all", "load-save-baseline: Save baseline…, scoped to the last 20 flows", "the dialog names the file snapshots/before.json and the scope it saves");
    await page.getByTestId("save-submit").click();
    await expect(page.getByTestId("ov-save")).toBeHidden();
    await expect(page.getByTestId("toast")).toContainText("before");
    expect(core.cli(["stats", "--baseline", "before", "--last", "20", "--json"]).code, "the CLI reads the dashboard's baseline").toBe(0);

    // The fix: one query per request, 120 ms.
    await send(core.otlp, usersRequests(20, 120, 1, nowNs()));
    await expect(p95Of(users)).toHaveText("120ms");
    await page.getByTestId("load-base").selectOption("before");
    const cmp = page.getByTestId("cmp-row").filter({ hasText: "GET /api/users" });
    await expect(cmp).toContainText("340ms");
    await expect(cmp).toContainText("120ms");
    await expect(cmp).toContainText("better");
    await reach("load-compare", "load-compare: Compare with before", "GET /api/users p95 340ms → 120ms, marked better, over the same last 20 flows");

    // Widened to the whole buffer, the comparison is no longer like for like.
    await page.getByTestId("load-scope-last").fill("");
    await page.getByTestId("load-scope-last").press("Enter");
    await expect(page.getByTestId("load-mismatch")).toBeVisible();
    await reach("load-scope-mismatch", "Last cleared: the whole buffer", "a warning names both scopes, the baseline's last 20 flows and the whole buffer");

    await page.getByTestId("load-match-scope").click();
    await expect(page.getByTestId("load-mismatch")).toHaveCount(0);
    await expect(page.getByTestId("load-scope-last")).toHaveValue("20");
    await expect(cmp).toContainText("better");
    await reach("load-compare", "load-match-scope: Use the baseline's scope", "the warning is gone, the scope is the last 20 flows again and p95 reads 340ms → 120ms");
  },
};

/** Journey C, human and agent together: req-row-agent → agent-copy, then the agent's MCP diagnose. */
const journeyC: Flow = {
  id: "journey-c-hand-to-agent",
  title: "Journey C: the 500's prompt copied from its row is answered by MCP diagnose, and the agent's dashboard_url opens the same request",
  seed: "fixtures",
  async run({ page, context, core, reach }) {
    await allowClipboard(context, core);
    await openList(page, core, FIXTURE_COUNT);
    const row = rowOf(page, FIXTURES.orders);
    await row.hover();
    await row.getByRole("button", { name: `Hand ${short(FIXTURES.orders)} to your agent` }).click();
    const menu = page.getByRole("dialog", { name: `Hand ${short(FIXTURES.orders)} to your agent` });
    await expect(menu).toBeVisible();
    await reach("requests-live", "req-row-agent: Hand to your agent on POST /api/orders → 500", "the menu offers the short id, the full id, the show, diagnose and export commands, the agent prompt and the link");

    await menu.getByRole("button", { name: "Copy for agent" }).click();
    await expect(page.getByTestId("toast")).toContainText("For your agent: Use rewynd to debug request");
    const prompt = await clipboard(page);
    const id = /^Use rewynd to debug request ([0-9a-f]{8,32}) \(POST \/api\/orders → 500\)\. Call the rewynd MCP tool diagnose with id "\1"/.exec(prompt)?.[1];
    expect(id, `the prompt names the request: ${prompt}`).toBe(short(FIXTURES.orders));
    await reach("requests-live", "agent-copy: Copy for agent", `the clipboard holds: ${prompt}`);

    // The developer pastes the prompt into their agent, which calls diagnose, then get_request.
    const diagnosis = await mcpCall(core, "diagnose", { id });
    expect(diagnosis.request_id).toBe(FIXTURES.orders);
    expect(diagnosis.status_code).toBe(500);
    const problems = diagnosis.problems as { type: string; summary: string }[];
    expect(problems.map((p) => p.type)).toContain("exception");
    expect(problems.find((p) => p.type === "exception")?.summary).toContain("QueryFailedError");
    const full = await mcpCall(core, "get_request", { id });
    expect((full.request as { id: string }).id).toBe(FIXTURES.orders);
    const link = `${core.url}requests/${id}`;
    expect(diagnosis.dashboard_url).toBe(link);

    // The agent's answer links to the same request, so the human can check its reading of the trace.
    await page.goto(diagnosis.dashboard_url as string);
    await expect(page.getByTestId("det-header")).toContainText("/api/orders");
    await expect(problem(page, 0)).toContainText(problems[0]!.summary.split(":")[0]!);
    await reach("detail-orders-500", "the agent's dashboard_url opened", `MCP diagnose answered for ${id} with ${problems.length} problems led by the QueryFailedError, and its dashboard_url ${link} opened the same POST /api/orders → 500`);
  },
};

/** Journey D, first run: onb-tab → onb-copy → the first request arrives (sim-first-request). */
const journeyD: Flow = {
  id: "journey-d-first-run",
  title: "Journey D: a fresh core teaches the Python command, and the first OTLP request replaces onboarding within a second",
  seed: "empty",
  async run({ page, context, core, reach }) {
    await allowClipboard(context, core);
    await page.goto(core.url);
    await expect(page.getByRole("heading", { level: 1, name: "Nothing recorded yet." })).toBeVisible();
    await markPage(page);
    await reach("onboarding-first-run", "rewynd ui on a core that has recorded nothing", "onboarding: what rewynd records, the core's listeners, and the Node.js tab's commands");

    await page.getByRole("tab", { name: "Python" }).click();
    const panel = page.getByRole("tabpanel");
    await expect(page.getByRole("tab", { name: "Python" })).toHaveAttribute("aria-selected", "true");
    const cmd = (await panel.locator(".cmd code").first().textContent())!;
    expect(cmd).toBe("pip install rewynd");
    await reach("onboarding-first-run", "onb-tab: Python", "the Python tab: pip install rewynd, then rewynd-run uvicorn app:app");

    await panel.getByRole("button", { name: `Copy ${cmd}`, exact: true }).click();
    await expect(panel.getByRole("button", { name: `Copied ${cmd}`, exact: true })).toHaveText("Copied");
    expect(await clipboard(page)).toBe(cmd);
    await reach("onboarding-first-run", "onb-copy: Copy pip install rewynd", "the control reads Copied and the clipboard holds pip install rewynd");

    // The app, now instrumented, exports its first request.
    const first = http({ service: "fastapi-app", method: "GET", path: "/items/1", route: "/items/{item_id}" });
    await send(core.otlp, [first]);
    const took = await appearsWithin(page, first.traceId, Date.now(), 1000);
    expect(await stillSamePage(page), "no reload").toBe(true);
    await expect(listCount(page)).toHaveText("1 recorded");
    await reach("requests-live", "the first OTLP request committed", `the live list replaced onboarding ${took} ms after the commit, without a reload`);
  },
};

/** upstream-502: open-detail-pay-502 → det-problem-evidence → det-outbound-select. */
const upstream502: Flow = {
  id: "upstream-502",
  title: "upstream-502: POST /api/pay's Problems name the failed call to the payment API first, and its span is shown",
  seed: "fixtures",
  async run({ page, core, reach }) {
    await openList(page, core, FIXTURE_COUNT);
    await rowOf(page, FIXTURES.pay).click();
    await expect(page.getByTestId("det-header")).toContainText("502");
    await expect(problem(page, 0)).toContainText("http://127.0.0.1:9090/charge");
    await expect(problem(page, 0)).toContainText("500");
    await reach("detail-pay-502", "open-detail-pay-502: the row clicked", "Problems names the failed outbound POST http://127.0.0.1:9090/charge → 500 first");

    await problem(page, 0).getByTestId("det-problem-evidence").click();
    await expect(wfRowAbout(page, "http://127.0.0.1:9090/charge")).toBeFocused();
    await reach("detail-pay-502", "det-problem-evidence: Show evidence on the failed call", "the call's span in the waterfall is highlighted and focused");

    await page.getByTestId("out-row").first().getByTestId("det-outbound-select").click();
    await expect(page.getByTestId("det-attrs")).toContainText("http://127.0.0.1:9090/charge");
    await reach("detail-pay-502", "det-outbound-select: Show in waterfall on the outbound call", "the span is selected and its attributes, url.full and the 500, open beside the waterfall");
  },
};

/** failed-job: the Jobs filter → open-detail-email-job → det-problem-evidence. */
const failedJob: Flow = {
  id: "failed-job",
  title: "failed-job: the Jobs filter leaves the failed email.send job, whose detail shows JOB, its operation, label and fail, and the SMTP exception",
  seed: "fixtures",
  async run({ page, core, reach }) {
    await openList(page, core, FIXTURE_COUNT);
    await page.getByRole("radio", { name: "Jobs" }).check();
    await expect(listCount(page)).toHaveText(`Showing 1 of ${FIXTURE_COUNT} recorded`);
    await expect(rowOf(page, FIXTURES.job)).toContainText("JOB");
    await reach("requests-live", "req-filter-kind: Jobs", "only the JOB process email.send row remains, status fail");

    await rowOf(page, FIXTURES.job).click();
    const header = page.getByTestId("det-header");
    await expect(header).toContainText("JOB");
    await expect(header).toContainText("email.send");
    await expect(page.getByTestId("det-status")).toContainText("fail");
    await expect(problem(page, 0)).toContainText("SMTPConnectError");
    await reach("detail-email-job", "open-detail-email-job: the row clicked", "the header shows JOB, process, email.send and fail; Problems leads with SMTPConnectError");

    await problem(page, 0).getByTestId("det-problem-evidence").click();
    await expect(page.getByTestId("exc").first()).toBeFocused();
    await reach("detail-email-job", "det-problem-evidence: Show evidence on the exception", "the SMTPConnectError card is highlighted and focused");
  },
};

/** distributed-trace: the billing service filter → open the checkout → its late batch arrives → det-service-filter. */
const distributedTrace: Flow = {
  id: "distributed-trace",
  title: "distributed-trace: a gateway → billing checkout found by the billing filter shows its orphan span until the late batch moves it under its parent",
  seed: "fixtures",
  async run({ page, core, reach }) {
    await openList(page, core, FIXTURE_COUNT);
    // A new checkout arrives, but gateway's call to billing is still in the exporter's next batch.
    const c = checkoutOrphan();
    await send(core.otlp, c.now);
    await expect(listCount(page)).toHaveText(`${FIXTURE_COUNT + 1} recorded`);
    await page.getByTestId("req-filter-service").click();
    await page.getByRole("checkbox", { name: "billing" }).check();
    await page.keyboard.press("Escape");
    await expect(listCount(page)).toHaveText(`Showing 2 of ${FIXTURE_COUNT + 1} recorded`);
    await reach("requests-live", "req-filter-service: billing", "both gateway checkouts that reached billing are listed, though gateway is their entry service");

    await rowOf(page, c.later.traceId).click();
    await expect(page.getByTestId("wf-orphans")).toBeVisible();
    await expect(wfRow(page, "POST /charge")).toHaveAttribute("aria-level", "1");
    await reach("detail-checkout-dist-orphan", "open-detail-checkout-dist: the new checkout clicked", "billing's POST /charge is at the top level, marked orphan: its parent call has not been exported yet");

    await send(core.otlp, [c.later]);
    await expect(page.getByTestId("wf-orphans")).toHaveCount(0, { timeout: 2000 });
    await expect(wfRow(page, "POST /charge")).toHaveAttribute("aria-level", "3");
    await expect(page.getByTestId("det-services")).toHaveText("gateway → billing");
    await expect(page.getByTestId("det-updated")).toBeVisible();
    await reach("detail-checkout-dist", "OTLP export of gateway's late call span", "within 2 s the orphan moved under gateway's call, the header reads gateway → billing and Updated shows");

    await page.getByLabel("Show one service").selectOption({ label: "Only billing" });
    await expect(wfRow(page, "POST /charge")).not.toHaveClass(/is-dim/);
    await expect(wfRowAbout(page, "INSERT INTO charges")).not.toHaveClass(/is-dim/);
    await expect(wfRow(page, "POST /api/checkout")).not.toHaveClass(/is-dim/);
    await reach("detail-checkout-dist-billing", "det-service-filter: Only billing", "billing's spans and query at full strength, gateway's ancestors kept for context");
  },
};

/** clear-buffer: req-clear-all → a new arrival → `rewynd clear` from the CLI (sim-cli-clear) → onb-show-setup. */
const clearBuffer: Flow = {
  id: "clear-buffer",
  title: "clear-buffer: Clear all and `rewynd clear` from the CLI each empty the list to the short cleared state",
  seed: "fixtures",
  async run({ page, core, reach }) {
    await openList(page, core, FIXTURE_COUNT);
    await page.getByRole("button", { name: `Clear all (${FIXTURE_COUNT})` }).click();
    await expect(page.getByTestId("onb-cleared")).toBeVisible({ timeout: 1000 });
    expect(JSON.parse(core.cli(["ls", "--json"]).stdout) ?? []).toEqual([]);
    await reach("onboarding-cleared", "req-clear-all: Clear all (9)", "within 1 s: Buffer cleared — waiting for the next request; rewynd ls lists nothing");

    const next = http({ method: "GET", path: "/api/feed", route: "/api/feed", queries: 2 });
    await send(core.otlp, [next]);
    const took = await appearsWithin(page, next.traceId, Date.now(), 1000);
    await reach("requests-live", "OTLP export of the next request", `the list came back with it ${took} ms after the commit`);

    expect(core.cli(["clear"]).code).toBe(0);
    await expect(page.getByTestId("onb-cleared")).toBeVisible({ timeout: 2000 });
    await reach("onboarding-cleared", "rewynd clear from the CLI", "within 2 s the open list emptied to the cleared state");

    await page.getByTestId("onb-show-setup").click();
    await expect(page.getByRole("tablist", { name: "Your stack" })).toBeVisible();
    await reach("onboarding-cleared", "onb-show-setup: Show setup instructions", "the full instructions, one tab per language, are back below the cleared notice");
  },
};

/** core-lost: core.kill() (sim-stop-core) → req-copy-start-cmd → core.start() (sim-start-core) → core.start(otherBin) (sim-update-core) → req-reload. */
const coreLost: Flow = {
  id: "core-lost",
  title: "core-lost: the core killed shows the banner with stale data, the same build back recovers by itself, another build asks for a reload",
  seed: "fixtures",
  async run({ page, context, core, reach }) {
    const next = buildVersion("0.3.1-e2e");
    await allowClipboard(context, core);
    await openList(page, core, FIXTURE_COUNT);
    await markPage(page);

    await core.kill();
    const killed = Date.now();
    const offline = page.getByTestId("banner-offline");
    await expect(offline).toBeVisible({ timeout: 3000 });
    await expect(page.getByTestId("list-main")).toHaveClass(/\bis-stale\b/);
    await reach("requests-disconnected", "core.kill(): the core stopped", `the banner said the core is not running ${Date.now() - killed} ms later; the list stays, marked stale, with a retry countdown`);

    await offline.getByRole("button", { name: "Copy rewynd ui" }).click();
    await expect(offline.getByRole("button", { name: "Copied rewynd ui" })).toBeVisible();
    expect(await clipboard(page)).toBe("rewynd ui");
    await reach("requests-disconnected", "req-copy-start-cmd: Copy rewynd ui", "the clipboard holds rewynd ui");

    await core.start();
    await expect(offline).toHaveCount(0, { timeout: 12_000 });
    await expect(page.getByTestId("conn-tag")).toHaveText("LIVE");
    const later = http({ method: "GET", path: "/api/feed", route: "/api/feed" });
    await send(core.otlp, [later]);
    await appearsWithin(page, later.traceId, Date.now(), 1000);
    expect(await stillSamePage(page), "no reload").toBe(true);
    await reach("requests-live", "core.start(): the same build back", "the banner went, the list refreshed and a new request arrived, all without a reload");

    await core.kill();
    await expect(offline).toBeVisible({ timeout: 3000 });
    await core.start(next);
    const banner = page.getByTestId("banner-version");
    await expect(banner).toBeVisible({ timeout: 12_000 });
    await expect(banner).toContainText("rewynd was updated to 0.3.1-e2e — reload");
    await expect(rowOf(page, later.traceId)).toBeVisible();
    await reach("requests-version-changed", "core.start(<this checkout stamped 0.3.1-e2e>): another build", "the banner asks for a reload to use 0.3.1-e2e and the stale list stays");

    await banner.getByRole("button", { name: "Reload" }).click();
    await expect(page.getByTestId("sb-version")).toHaveText("rewynd 0.3.1-e2e");
    await expect(page.getByTestId("conn-tag")).toHaveText("LIVE");
    await expect(listCount(page)).toHaveText(`${FIXTURE_COUNT + 1} recorded`);
    await reach("requests-live", "req-reload: Reload", "the page reloaded on 0.3.1-e2e, live, with every recorded flow");
  },
};

/** endpoint-drilldown: load-open-endpoint → req-remove-endpoint → load-open-slowest. */
const endpointDrilldown: Flow = {
  id: "endpoint-drilldown",
  title: "endpoint-drilldown: from the load view to GET /api/users's requests behind a removable chip, and to its slowest request",
  seed: "fixtures",
  async run({ page, core, reach }) {
    // Three more GET /api/users, each the N+1 of ten queries; the slowest takes 230 ms.
    const t = nowNs() - ms(30_000);
    const more = [40, 95, 230].map((durMs, k) => usersRequests(1, durMs, 10, t + ms(k * 1000))[0]!);
    const slowest = more[2]!;
    await send(core.otlp, more);
    const total = FIXTURE_COUNT + 3;
    await openList(page, core, total);
    await page.getByTestId("req-nav-load").click();
    const users = endpointRow(page, "GET /api/users");
    await expect(maxOf(users)).toHaveText("230ms");
    await reach("load-all", "req-nav-load: Load", "every endpoint of the whole buffer, worst first; GET /api/users has 4 requests, max 230ms");

    await users.getByTestId("load-open-endpoint").click();
    await expect(page.getByTestId("endpoint-chip")).toContainText("GET /api/users");
    await expect(listCount(page)).toHaveText(`Showing 4 of ${total} recorded`);
    await reach("requests-endpoint-filter", "load-open-endpoint: Requests of GET /api/users", "the list shows exactly its 4 requests behind a removable endpoint chip");

    await page.getByTestId("req-remove-endpoint").click();
    await expect(page.getByTestId("endpoint-chip")).toHaveCount(0);
    await expect(listCount(page)).toHaveText(`${total} recorded`);
    await reach("requests-live", "req-remove-endpoint: the chip removed", "the whole list is back");

    await page.getByTestId("req-nav-load").click();
    await users.getByTestId("load-open-slowest").click();
    await expect(page).toHaveURL(new RegExp(`/requests/${short(slowest.traceId)}`));
    await expect(page.getByTestId("det-dur")).toHaveText("230ms");
    await expect(page.getByTestId("wf-group").locator(".flag-n1")).toHaveText("N+1");
    await reach("detail-users-n1", "load-open-slowest: Slowest GET /api/users request", "the detail of the request whose duration is the endpoint's max, 230ms, its N+1 one ×10 row");
  },
};

/** Every flow, in the prototype's order. */
export const FLOWS: Flow[] = [journeyA, journeyB, journeyC, journeyD, upstream502, failedJob, distributedTrace, clearBuffer, coreLost, endpointDrilldown];

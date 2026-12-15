// The dashboard's browser security rules, proven in Chromium against real cores (REWYND-030 AC-3;
// threats T2, T4, T5 and T6; NFR-003, NFR-005, NFR-006 and NFR-007): a page served from another
// loopback port cannot read the API with fetch, XMLHttpRequest or a WebSocket; a page that frames
// the dashboard shows nothing; a browser-originated OTLP/HTTP post is refused and stores nothing;
// eval-seed's XSS fixture renders as text in every view, with dialog and securitypolicyviolation
// listeners attached; and with every non-loopback request aborted every journey of flows.ts still
// completes, the page having asked nothing of any host but 127.0.0.1. The core-side refusals are
// proven by the Go handler tests; these are the browser's side of them.

import { expect, test, type Page } from "@playwright/test";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { evalSeed, startCore, type Core } from "./core.ts";
import { FIXTURE_SECRETS, FIXTURES, short } from "./fixtures.ts";
import { FLOWS, rowOf, startFlowCore } from "./flows.ts";
import { http, post, traces, XSS } from "./otlp.ts";

let core: Core | undefined;
let closeOther: (() => Promise<void>) | undefined;
test.afterEach(async () => {
  await closeOther?.();
  closeOther = undefined;
  await core?.stop();
  core = undefined;
});

/** otherOrigin serves html on a free loopback port of its own, as any other local web app would. */
async function otherOrigin(html: string): Promise<string> {
  const srv = createServer((_req, res) => {
    res.writeHead(200, { "Content-Type": "text/html; charset=utf-8" });
    res.end(html);
  });
  await new Promise<void>((ok) => srv.listen(0, "127.0.0.1", ok));
  closeOther = () => new Promise((ok) => srv.close(() => ok()));
  return `http://127.0.0.1:${(srv.address() as AddressInfo).port}/`;
}

/** coreAnswers collects the status of every answer the core gives the page, and whether it granted cross-origin access. */
async function coreAnswers(page: Page, core: Core): Promise<{ status: number; allowOrigin: boolean }[]> {
  const out: { status: number; allowOrigin: boolean }[] = [];
  const urls = new Map<string, string>();
  const ours = (id: string) => urls.get(id)?.startsWith(core.url) ?? false;
  const answer = (status: number, headers: Record<string, string>) =>
    out.push({ status, allowOrigin: Object.keys(headers).some((h) => h.toLowerCase().startsWith("access-control-allow-")) });
  const cdp = await page.context().newCDPSession(page);
  cdp.on("Network.requestWillBeSent", (e) => urls.set(e.requestId, e.request.url));
  cdp.on("Network.webSocketCreated", (e) => urls.set(e.requestId, e.url.replace(/^ws/, "http")));
  cdp.on("Network.responseReceivedExtraInfo", (e) => ours(e.requestId) && answer(e.statusCode, e.headers));
  // A refused handshake is reported only as an error naming the core's status.
  cdp.on("Network.webSocketFrameError", (e) => {
    const code = /Unexpected response code: (\d+)/.exec(e.errorMessage)?.[1];
    if (ours(e.requestId) && code) answer(Number(code), {});
  });
  await cdp.send("Network.enable");
  return out;
}

/** recorded is whether the core holds a request with this id, as `rewynd ls --json` lists them. */
const recorded = (id: string) => ((JSON.parse(core!.cli(["ls", "--json"]).stdout) ?? []) as { id: string }[]).some((r) => r.id === id);

test("AC-3: a page served from another loopback port cannot read the API with fetch, XMLHttpRequest or a WebSocket, while the dashboard's own page can", async ({ page }) => {
  core = await startCore();
  evalSeed(core, "dashboard");
  const api = `${core.url}api/v1/requests?limit=5`;
  // What the core answered, read from Chromium's network events: a page never sees an answer CORS
  // withholds, and Playwright reports none either.
  const answers = await coreAnswers(page, core);

  await page.goto(await otherOrigin("<!doctype html><title>another local app</title><p>another local app</p>"));
  const tried = await page.evaluate(async (api) => {
    const out: Record<string, string> = {};
    try {
      const r = await fetch(api, { credentials: "include" });
      out.fetch = `read ${r.status}: ${await r.text()}`;
    } catch (e) {
      out.fetch = `refused: ${(e as Error).name}`;
    }
    // Not even an opaque answer: Cross-Origin-Resource-Policy same-origin blocks a no-cors read too.
    try {
      const r = await fetch(api, { mode: "no-cors" });
      out.noCors = `${r.type} ${r.status} ${JSON.stringify(await r.text())}`;
    } catch (e) {
      out.noCors = `refused: ${(e as Error).name}`;
    }
    out.xhr = await new Promise<string>((done) => {
      const x = new XMLHttpRequest();
      x.open("GET", api);
      x.onload = () => done(`read ${x.status}: ${x.responseText}`);
      x.onerror = () => done(`refused: status ${x.status}, ${JSON.stringify(x.responseText)}`);
      x.send();
    });
    out.ws = await new Promise<string>((done) => {
      const w = new WebSocket(api.replace(/^http/, "ws"));
      w.onopen = () => done("open");
      w.onerror = () => done("refused");
    });
    return out;
  }, api);
  expect(tried).toEqual({ fetch: "refused: TypeError", noCors: "refused: TypeError", xhr: 'refused: status 0, ""', ws: "refused" });
  // The core itself refused all four, the WebSocket's handshake too, and granted no cross-origin access.
  await expect.poll(() => answers.length).toBe(4);
  expect(answers, JSON.stringify(answers)).toEqual(Array.from({ length: 4 }, () => ({ status: 403, allowOrigin: false })));

  // The same read from the dashboard's own page succeeds: the refusal is the origin's.
  await page.goto(core.url);
  const own = await page.evaluate(async (api) => {
    const r = await fetch(api);
    return { status: r.status, items: ((await r.json()) as { items: unknown[] }).items.length };
  }, api);
  expect(own).toEqual({ status: 200, items: 5 });
});

test("AC-3: a page that frames the dashboard shows nothing: frame-ancestors 'none' and X-Frame-Options DENY block it", async ({ page }) => {
  core = await startCore();
  evalSeed(core, "dashboard");
  const framer = await otherOrigin(`<!doctype html><title>framing page</title><iframe id="f" title="dashboard" src="${core.url}" width="1200" height="700"></iframe>`);
  const shell = page.waitForResponse((r) => r.url() === core!.url);
  await page.goto(framer);
  const headers = (await shell).headers();
  expect(headers["content-security-policy"]).toContain("frame-ancestors 'none'");
  expect(headers["x-frame-options"]).toBe("DENY");
  const frame = page.frames().find((f) => f !== page.mainFrame())!;
  await expect.poll(() => frame.url()).not.toBe(core.url);
  expect(frame.url()).toMatch(/^(chrome-error:|about:blank)/);
  await expect(frame.locator('[data-testid="topbar"], [role="grid"], button')).toHaveCount(0);
  // The fixtures are there for any page that may show them: the framed copy did not.
  expect(recorded(FIXTURES.orders)).toBe(true);
});

test("AC-3: a browser-originated POST to OTLP/HTTP is refused with 403 and stores nothing; the same bytes from a server-side exporter are stored", async ({ page }) => {
  core = await startCore();
  const story = http({ method: "POST", path: "/api/injected", status: 200 });
  const body = traces([{ service: "attacker", spans: story.spans }]);
  const url = `${core.otlp}v1/traces`;
  const answers: number[] = [];
  page.on("response", (r) => {
    if (r.url() === url) answers.push(r.status());
  });

  await page.goto(await otherOrigin("<!doctype html><title>a web page the developer visits</title>"));
  const sent = await page.evaluate(
    async ({ url, bytes }) => {
      const out: string[] = [];
      // A simple request: sent with Origin, its answer opaque.
      await fetch(url, { method: "POST", mode: "no-cors", body: new Uint8Array(bytes) }).then(
        (r) => out.push(`no-cors ${r.type}`),
        (e: Error) => out.push(`no-cors refused: ${e.name}`),
      );
      // A protobuf post as a browser SDK sends it: its preflight is refused, so the POST never leaves.
      await fetch(url, { method: "POST", headers: { "Content-Type": "application/x-protobuf" }, body: new Uint8Array(bytes) }).then(
        (r) => out.push(`cors ${r.status}`),
        (e: Error) => out.push(`cors refused: ${e.name}`),
      );
      return out;
    },
    { url, bytes: [...body] },
  );
  expect(sent).toEqual(["no-cors opaque", "cors refused: TypeError"]);
  expect(answers).toContain(403);
  expect(answers.every((s) => s === 403), `the core answered ${answers.join(", ")}`).toBe(true);
  expect(recorded(story.traceId), "nothing stored from the browser").toBe(false);

  await post(core.otlp, "/v1/traces", body);
  expect(recorded(story.traceId), "the exporter's post is stored").toBe(true);
});

/** The paths the dashboard's page may ask for: the shell's routes, its hashed assets and the API. */
const OWN_PATH = /^\/(|load|requests\/[0-9a-f]{4,32}|assets\/[A-Za-z0-9._-]+|api\/v1\/.*)$/;

/** watchPage records every request the page makes, dialog it opens and CSP violation it reports. */
async function watchPage(page: Page): Promise<{ requests: string[]; dialogs: string[]; violations: () => Promise<string[]> }> {
  const requests: string[] = [];
  const dialogs: string[] = [];
  page.on("request", (r) => requests.push(r.url()));
  page.on("dialog", (d) => {
    dialogs.push(d.message());
    void d.dismiss();
  });
  await page.addInitScript(() => {
    const w = window as unknown as { __violations: string[] };
    w.__violations = [];
    document.addEventListener("securitypolicyviolation", (e) => w.__violations.push(`${e.violatedDirective} ${e.blockedURI} ${e.sample}`));
  });
  const violations = () => page.evaluate(() => (window as unknown as { __violations: string[] }).__violations);
  return { requests, dialogs, violations };
}

test("AC-3: eval-seed's XSS fixture renders as text in the list, every detail section, the agent menu and the load view: no dialog, no CSP violation, no element or request it names", async ({ page }) => {
  core = await startCore();
  evalSeed(core, "dashboard");
  const watch = await watchPage(page);
  const checked: string[] = [];
  const inert = async (where: string) => {
    expect(await page.locator("img, script:not([src]), iframe, object, embed").count(), `${where}: an element from the markup`).toBe(0);
    expect(await page.locator("script[src]").evaluateAll((ss) => ss.every((s) => new URL((s as HTMLScriptElement).src).pathname.startsWith("/assets/"))), `${where}: a script`).toBe(true);
    expect(await watch.violations(), `${where}: CSP violations`).toEqual([]);
    expect(watch.dialogs, `${where}: dialogs`).toEqual([]);
    checked.push(where);
  };

  await page.goto(core.url);
  const row = rowOf(page, FIXTURES.xss);
  await expect(row.locator(".p")).toHaveText(`/api/x${XSS}`);
  await inert("the list");

  await row.click();
  await expect(page.getByTestId("det-header")).toContainText(`/api/x${XSS}`);
  await expect(page.getByTestId("wf").locator(".wf-label").nth(1)).toHaveText(XSS);
  await expect(page.getByTestId("q")).toContainText(`SELECT '${XSS}'`);
  await expect(page.getByTestId("q").getByTestId("q-params")).toContainText(XSS);
  await expect(page.getByTestId("exc").first()).toContainText(XSS);
  await expect(page.getByTestId("out-row").first()).toContainText(`http://x.test/${XSS}`);
  await expect(page.getByTestId("log").first()).toContainText(`rendering ${XSS}`);
  await expect(page.getByTestId("request-headers")).toContainText(XSS);
  await expect(page.getByTestId("request-headers")).toContainText("header named with markup");
  await expect(page.getByTestId("request-body")).toContainText(`note=${XSS}`);
  await expect(page.getByTestId("response-headers")).toContainText(XSS);
  await page.getByTestId("wf").locator('[role="treeitem"]').first().locator(".wf-label").click();
  await expect(page.getByTestId("attrs-list")).toContainText(XSS);
  await inert("the detail: header, span names, statement, parameter, exception, outbound URL, log, headers, body and attributes");

  await page.getByRole("button", { name: "Copy id, command or link…" }).click();
  await expect(page.getByTestId("ag-prompt")).toContainText(`/api/x${XSS}`);
  await inert("the agent menu");
  await page.keyboard.press("Escape");

  await page.getByTestId("req-nav-load").click();
  await expect(page.getByRole("button", { name: `Requests of api GET /api/x${XSS}` })).toBeVisible();
  await inert("the load view");

  // The markup as a search, from the address: shown as the search's text, matching the request.
  await page.goto(`${core.url}?q=${encodeURIComponent(XSS)}`);
  await expect(page.getByRole("searchbox", { name: "Search path or request id" })).toHaveValue(XSS);
  await inert("a search for the markup");

  const foreign = watch.requests.filter((u) => {
    const url = new URL(u);
    return url.origin !== new URL(core!.url).origin || !OWN_PATH.test(url.pathname);
  });
  expect(foreign, "a request the markup made").toEqual([]);
  test.info().annotations.push({ type: "checked", description: `${checked.join("; ")} — ${watch.requests.length} requests, all the dashboard's own` });
});

test("REQ-041: eval-seed's secret-bearing parameters reach the page only as redaction markers; no secret is in the detail, its API answers or the copied JSON", async ({ page, context }) => {
  core = await startCore();
  evalSeed(core, "dashboard");
  await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin: core.url });
  const api = `${core.url}api/v1/requests/${FIXTURES.login}`;
  const answers = (await Promise.all([api, `${api}?format=cli`].map(async (u) => (await fetch(u)).text()))).join("\n");
  expect(answers).toContain("[redacted]");
  await page.goto(`${core.url}requests/${short(FIXTURES.login)}`);
  const params = page.getByTestId("q").getByTestId("q-params");
  await expect(params).toHaveCount(6);
  await expect(params.locator(".redacted")).toHaveCount(6);
  await page.getByRole("button", { name: "Copy JSON" }).click();
  // The JSON is fetched inside the click, so the clipboard holds it only once the button says so.
  await expect(page.getByRole("button", { name: "Copied JSON" })).toBeVisible();
  const copied = await page.evaluate(() => navigator.clipboard.readText());
  expect(copied).toContain('"value": "[redacted]"');
  const html = await page.content();
  for (const secret of FIXTURE_SECRETS) {
    expect(html, "the page").not.toContain(secret);
    expect(copied, "the copied JSON").not.toContain(secret);
    expect(answers, "the API's answers").not.toContain(secret);
  }
});

// NFR-007: the dashboard loads nothing from outside the core. Every request off loopback is
// aborted, as on a machine with no network; each journey must still complete, and the page must
// have asked for nothing but 127.0.0.1 (requests are recorded before routing, aborted ones too).
for (const flow of FLOWS) {
  test(`AC-3: offline, ${flow.id} completes with every non-loopback request aborted, and the page asked nothing of any host but 127.0.0.1`, async ({ page, context }) => {
    test.setTimeout(120_000);
    core = await startFlowCore(flow);
    const asked: string[] = [];
    context.on("request", (r) => asked.push(r.url()));
    await context.route((url) => url.hostname !== "127.0.0.1", (route) => route.abort("internetdisconnected"));
    await page.setViewportSize({ width: 1280, height: 800 });
    await flow.run({ page, context, core, reach: async () => {} });
    const hosts = [...new Set(asked.map((u) => new URL(u).hostname))];
    expect(hosts).toEqual(["127.0.0.1"]);
    test.info().annotations.push({ type: "requests", description: `${asked.length} requests, every one to 127.0.0.1` });
  });
}

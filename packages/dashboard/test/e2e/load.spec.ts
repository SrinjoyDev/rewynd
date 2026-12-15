// REWYND-024 in the browser: the load view against a real core seeded through OTLP with the load
// buffer (otlp.ts loadMix: examples/distributed's gateway → billing checkouts, GET /health served
// by both gateway and billing, every status class, jobs, N+1 and slow flows, and the prototype's
// mixed stories). Every figure the page received and every tile and endpoint row it shows are
// compared with the real `rewynd stats --json` (whole buffer, --service, two services, --last 100)
// over the same database (AC-1, AC-2); then the empty state (AC-3), the refresh (AC-4), and the
// Requests and Slowest links (AC-5). Axe runs on every state.

import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page, type Request } from "@playwright/test";
import { dur, fixed, plural } from "../../src/logic/format.ts";
import { startCore, type Core } from "./core.ts";
import { EXPRESS, flowsIn, http, loadMix, send } from "./otlp.ts";

type Endpoint = { service?: string; method: string; route: string; count: number; errors: number; error_rate: number; p95_ms: number; max_ms: number; n_plus_one?: boolean };
type Stats = {
  total: number;
  window_ms: number;
  req_per_sec: number;
  errors: number;
  error_rate: number;
  server_errors_5xx: number;
  client_errors_4xx: number;
  failed_jobs: number;
  n_plus_one: number;
  slow: number;
  latency: { p50_ms: number; p95_ms: number; p99_ms: number; max_ms: number };
  endpoints: Endpoint[];
};
type Api = {
  scope: { services?: string[]; last?: number };
  split_by_service: boolean;
  compute_ms: number;
  stats: Stats;
  latency_histogram: { buckets: number[]; p95_bucket: number };
  max_request_ids: { service?: string; method: string; route: string; id: string }[];
};
type Row = { id: string; service: string; method: string; path: string; route?: string; status_code: number; error: boolean; duration_ms: number; detections?: { type: string }[] };

let core: Core;
let flows: number;

test.beforeAll(async () => {
  core = await startCore();
  const stories = loadMix(0n);
  flows = flowsIn(stories);
  await send(core.otlp, loadMix((BigInt(Date.now()) - BigInt(flows * 1000)) * 1_000_000n));
  expect(stats().total).toBe(flows);
});

test.afterAll(async () => {
  await core?.stop();
});

/** stats is `rewynd stats --json` with flags over the test core's database, without the scope it adds for --service. */
function stats(...flags: string[]): Stats {
  const run = core.cli(["stats", "--json", ...flags]);
  expect(run.code, run.out).toBe(0);
  const out = JSON.parse(run.out) as Stats & { scope?: unknown };
  delete out.scope;
  return out;
}

function ls(...flags: string[]): Row[] {
  const run = core.cli(["ls", "--json", ...flags]);
  expect(run.code, run.out).toBe(0);
  return (JSON.parse(run.out) as Row[] | null) ?? [];
}

const isStats = (query: string) => (r: { url(): string; request(): Request }) => {
  const u = new URL(r.url());
  return u.pathname === "/api/v1/stats" && u.search === (query === "" ? "" : `?${query}`) && r.request().method() === "GET";
};

/** figuresAfter does act and resolves with the figures the page then fetched for query. */
async function figuresAfter(page: Page, query: string, act: () => Promise<unknown>): Promise<Api> {
  const answer = page.waitForResponse(isStats(query));
  await act();
  const res = await answer;
  expect(res.status(), query).toBe(200);
  return (await res.json()) as Api;
}

async function openLoad(page: Page, path = "/load", query = "", theme: "dark" | "light" = "dark"): Promise<Api> {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
  page.on("dialog", (d) => {
    throw new Error(`a dialog opened: ${d.message()}`);
  });
  const api = await figuresAfter(page, query, () => page.goto(new URL(path, core.url).href));
  await expect(page.getByTestId("load-tiles")).toBeVisible();
  return api;
}

async function expectAxeClean(page: Page, what: string): Promise<void> {
  const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  const bad = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
  expect(bad.map((v) => `${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(" ")).join(", ")})`), what).toEqual([]);
}

const topLevel = (s: Stats) => ({ ...s, endpoints: undefined });
const keyOf = (e: Pick<Endpoint, "service" | "method" | "route">) => `${e.service ?? ""} ${e.method} ${e.route}`;
const byKey = (es: Endpoint[]) => new Map(es.map((e) => [keyOf(e), e]));
const pct = (rate: number, digits: number) => `${fixed(rate * 100, digits)}%`;

/** The tiles as rewynd stats' figures read in the CLI's formats. */
function tilesOf(s: Stats): Record<string, [string, string]> {
  const l = s.latency;
  return {
    flows: [String(s.total), `over ${dur(s.window_ms)} · ${fixed(s.req_per_sec, 2)} req/s`],
    p50: [dur(l.p50_ms), "median"],
    p95: [dur(l.p95_ms), "95% of flows faster"],
    p99: [dur(l.p99_ms), `max ${dur(l.max_ms)}`],
    "error-rate": [pct(s.error_rate, 1), `${plural(s.errors, "error")} · 5xx ${s.server_errors_5xx} · 4xx ${s.client_errors_4xx} · failed jobs ${s.failed_jobs}`],
    n1: [String(s.n_plus_one), "flows with an N+1 detection"],
    slow: [String(s.slow), "flows ≥ 1000 ms (slow_request)"],
  };
}

const rowOf = (e: Endpoint, split: boolean) => [
  split ? (e.service ?? "") : "",
  e.method,
  e.route,
  String(e.count),
  `${pct(e.error_rate, 0)} (${e.errors})`,
  dur(e.p95_ms),
  dur(e.max_ms),
  e.n_plus_one ? "N+1" : "",
];

function shownTiles(page: Page): Promise<Record<string, [string, string]>> {
  return page.getByTestId("load-tiles").evaluate((el) => {
    const out: Record<string, [string, string]> = {};
    for (const t of el.querySelectorAll<HTMLElement>(".tile[data-testid]")) {
      const id = t.dataset.testid!.replace(/^tile-/, "");
      if (id !== "spread") out[id] = [t.querySelector(".tile-v")!.textContent!, t.querySelector(".tile-s")!.textContent!];
    }
    return out;
  });
}

function shownRows(page: Page): Promise<string[][]> {
  return page.locator('#load-table tbody tr[data-testid="load-row"]').evaluateAll((trs) =>
    trs.map((tr) => {
      const c = tr.querySelectorAll("td");
      const name = tr.querySelector(".ep-name")!;
      return [
        name.querySelector(".svc-tag")?.textContent ?? "",
        name.querySelector(".m")!.textContent!,
        name.querySelector(".p")!.textContent!,
        c[1]!.textContent!,
        c[2]!.textContent!,
        c[3]!.textContent!,
        c[4]!.textContent!,
        c[5]!.textContent!,
      ];
    }),
  );
}

/** expectShown waits until the tiles and every endpoint row read the figures api, in its order. */
async function expectShown(page: Page, api: Api, what: string): Promise<void> {
  await expect.poll(() => shownTiles(page), { message: `${what}: tiles` }).toEqual(tilesOf(api.stats));
  await expect.poll(() => shownRows(page), { message: `${what}: rows` }).toEqual(api.stats.endpoints.map((e) => rowOf(e, api.split_by_service)));
  await expect(page.locator("#h-ep .num")).toHaveText(String(api.stats.endpoints.length));
  await expect(page.locator(".hist i")).toHaveCount(28);
  await expect(page.locator(".hist i.p95")).toHaveCount(1);
  expect(await page.locator(".hist i").nth(api.latency_histogram.p95_bucket).getAttribute("class")).toBe("p95");
}

/**
 * expectSplitRowsEqualCli: each split row of service S is exactly the endpoint of `rewynd stats
 * --service S --json` (whole buffer: the flows S served), and every endpoint of each is a row.
 */
function expectSplitRowsEqualCli(api: Api, what: string): void {
  expect(api.split_by_service, what).toBe(true);
  const svcs = [...new Set(api.stats.endpoints.map((e) => e.service!))].sort();
  expect(svcs.length, what).toBeGreaterThan(1);
  for (const s of svcs) {
    const mine = api.stats.endpoints.filter((e) => e.service === s).map((e) => ({ ...e, service: undefined }));
    const cli = stats("--service", s).endpoints;
    expect(byKey(mine), `${what}: ${s}'s rows equal rewynd stats --service ${s}`).toEqual(byKey(cli));
  }
}

/** aggregated is rewynd stats' split rollup of some flows, done here from `rewynd ls --json`: count, errors, rate, p95 (nearest rank), max, N+1. */
function aggregated(rows: Row[]): Map<string, Endpoint> {
  const groups = new Map<string, Row[]>();
  for (const r of rows) {
    const k = keyOf({ service: r.service, method: r.method, route: r.route || r.path });
    groups.set(k, [...(groups.get(k) ?? []), r]);
  }
  const out = new Map<string, Endpoint>();
  for (const [k, rs] of groups) {
    const durs = rs.map((r) => r.duration_ms).sort((a, b) => a - b);
    const errors = rs.filter((r) => r.error || r.status_code >= 500).length;
    const e: Endpoint = {
      service: rs[0]!.service,
      method: rs[0]!.method,
      route: rs[0]!.route || rs[0]!.path,
      count: rs.length,
      errors,
      error_rate: errors / rs.length,
      p95_ms: durs[Math.min(Math.floor(0.95 * durs.length), durs.length - 1)]!,
      max_ms: durs.at(-1)!,
    };
    if (rs.some((r) => (r.detections ?? []).some((d) => d.type === "n_plus_one"))) e.n_plus_one = true;
    out.set(k, e);
  }
  return out;
}

const checkbox = (page: Page, name: string) => page.locator("#load-svc").getByRole("checkbox", { name, exact: true });
const lastField = (page: Page) => page.getByRole("textbox", { name: "Last" });

async function chooseService(page: Page, name: string, on: boolean): Promise<void> {
  if (!(await page.locator("#load-svc").evaluate((d: HTMLDetailsElement) => d.open))) await page.getByTestId("load-scope-service").click();
  if (on) await checkbox(page, name).check();
  else await checkbox(page, name).uncheck();
}

test.describe("AC-1: the whole buffer equals rewynd stats --json", () => {
  test("AC-1: with the whole buffer and all services, every figure equals rewynd stats --json, and every endpoint is a row (split by entry service, each equal to rewynd stats --service)", async ({ page }) => {
    const api = await openLoad(page);
    const cli = stats();
    expect(topLevel(api.stats), "every top-level figure").toEqual(topLevel(cli));
    expect(api.scope).toEqual({});
    expectSplitRowsEqualCli(api, "whole buffer");
    // Summed over services, the rows are the CLI's endpoints.
    const summed = new Map<string, { count: number; errors: number; max_ms: number }>();
    for (const e of api.stats.endpoints) {
      const k = `${e.method} ${e.route}`;
      const s = summed.get(k) ?? { count: 0, errors: 0, max_ms: 0 };
      summed.set(k, { count: s.count + e.count, errors: s.errors + e.errors, max_ms: Math.max(s.max_ms, e.max_ms) });
    }
    expect(summed).toEqual(new Map(cli.endpoints.map((e) => [`${e.method} ${e.route}`, { count: e.count, errors: e.errors, max_ms: e.max_ms }])));
    expect(api.stats.endpoints.length, "more endpoints than the CLI's 15").toBeGreaterThan(15);
    expect(api.latency_histogram.buckets.reduce((a, b) => a + b, 0)).toBe(cli.total);
    await expectShown(page, api, "whole buffer");
    await expect(page.getByTestId("scope-sum")).toHaveText(`Whole buffer · all services · ${flows} flows`);
    await expect(page.getByTestId("load-scope-service")).toHaveText("Entry services: all");
    await expect(page.locator(".tile.t-err .tile-v.is-err")).toHaveText(pct(cli.error_rate, 1));
    await expectAxeClean(page, "load-all");
  });

  test("AC-1: worst first by default (Errors descending), sortable by any column, each direction set on aria-sort and announced", async ({ page }) => {
    const api = await openLoad(page);
    const sorts = () => page.locator("#load-table thead th[aria-sort]").evaluateAll((ths) => ths.map((th) => `${th.textContent}:${th.getAttribute("aria-sort")}`));
    expect(await sorts()).toEqual(["Endpoint:none", "Count:none", "Errors:descending", "p95:none", "Max:none"]);
    const order = (es: Endpoint[]) => es.map((e) => rowOf(e, true));
    await expect.poll(() => shownRows(page)).toEqual(order(api.stats.endpoints));
    const col = { endpoint: 0, count: 1, errors: 2, p95: 3, max: 4 } as const;
    // Each column's values, compared in order: the cell's words for Endpoint, error rate then p95 for Errors.
    const value: Record<keyof typeof col, (e: Endpoint) => (number | string)[]> = {
      endpoint: (e) => [e.service ?? "", e.method, e.route],
      count: (e) => [e.count],
      errors: (e) => [e.error_rate, e.p95_ms],
      p95: (e) => [e.p95_ms],
      max: (e) => [e.max_ms],
    };
    const cmp = (x: (number | string)[], y: (number | string)[]) => {
      for (let i = 0; i < x.length; i++) if (x[i] !== y[i]) return x[i]! < y[i]! ? -1 : 1;
      return 0;
    };
    for (const [c, label] of [["count", "Count"], ["p95", "p95"], ["max", "Max"], ["endpoint", "Endpoint"], ["errors", "Errors"]] as const) {
      const first = c === "endpoint" ? "ascending" : "descending";
      for (const dir of [first, first === "ascending" ? "descending" : "ascending"] as const) {
        await page.getByTestId(`load-sort-${c}`).click();
        await expect(page.locator("#load-table thead th").nth(col[c])).toHaveAttribute("aria-sort", dir);
        await expect(page.getByTestId("load-sort-said")).toContainText(`Sorted by ${label}, ${dir}`);
        // Stable: ties keep the server's order.
        const want = api.stats.endpoints
          .map((e, i) => [e, i] as const)
          .sort(([a, i], [b, j]) => (dir === "ascending" ? 1 : -1) * cmp(value[c](a), value[c](b)) || i - j)
          .map(([e]) => e);
        await expect.poll(() => shownRows(page), { message: `${c} ${dir}` }).toEqual(order(want));
        for (const [i, th] of (await sorts()).entries()) if (i !== col[c]) expect(th).toMatch(/:none$/);
      }
    }
    await page.getByTestId("load-sort-errors").click();
    await expect(page.getByTestId("load-sort-said")).toHaveText("Sorted by Errors, descending: worst first");
    await expect.poll(() => shownRows(page), { message: "back to worst first" }).toEqual(order(api.stats.endpoints));
    await expectAxeClean(page, "sorted");
  });
});

test.describe("AC-2: scoped by entry service and recency", () => {
  test("AC-2: with billing alone, every figure is over billing's flows and equals rewynd stats --service billing --json; the scope is in the address", async ({ page }) => {
    await openLoad(page);
    const api = await figuresAfter(page, "service=billing", () => chooseService(page, "billing", true));
    await expect(page).toHaveURL(`${core.url}load?service=billing`);
    expect(api.split_by_service).toBe(false);
    expect(api.scope).toEqual({ services: ["billing"] });
    expect(api.stats, "every figure and every endpoint, in order").toEqual(stats("--service", "billing"));
    await expectShown(page, api, "billing");
    await expect(page.getByTestId("scope-sum")).toHaveText(`Whole buffer · billing · ${api.stats.total} flows`);
    await expect(page.getByTestId("load-scope-service")).toHaveText("Entry services: billing");
    await expect(page.locator(".svc-tag")).toHaveCount(0);
    await expectAxeClean(page, "load-billing with the services open");
  });

  test("AC-2: with gateway and billing, each endpoint row shows its service: gateway GET /health and billing GET /health are separate rows, each with its own figures", async ({ page }) => {
    await openLoad(page);
    await figuresAfter(page, "service=billing", () => chooseService(page, "billing", true));
    const api = await figuresAfter(page, "service=billing&service=gateway", () => chooseService(page, "gateway", true));
    await expect(page).toHaveURL(`${core.url}load?service=billing&service=gateway`);
    expect(topLevel(api.stats)).toEqual(topLevel(stats("--service", "gateway,billing")));
    expectSplitRowsEqualCli(api, "two services");
    const health = api.stats.endpoints.filter((e) => e.method === "GET" && e.route === "/health");
    expect(health.map((e) => [e.service, e.count])).toEqual(
      expect.arrayContaining([
        ["billing", stats("--service", "billing").endpoints.find((e) => e.route === "/health")!.count],
        ["gateway", stats("--service", "gateway").endpoints.find((e) => e.route === "/health")!.count],
      ]),
    );
    expect(health).toHaveLength(2);
    await expectShown(page, api, "two services");
    for (const svc of ["billing", "gateway"]) {
      await expect(page.locator('#load-table tbody tr[data-testid="load-row"]').filter({ has: page.locator(".svc-tag", { hasText: svc }) }).filter({ hasText: "/health" })).toHaveCount(1);
    }
    await expect(page.getByTestId("load-scope-service")).toHaveText("Entry services: billing, gateway");
    await expectAxeClean(page, "two services");
  });

  test("AC-2: Last 100 equals rewynd stats --last 100, each split row equals those 100 flows' own figures", async ({ page }) => {
    await openLoad(page);
    const api = await figuresAfter(page, "last=100", async () => {
      await lastField(page).fill("100");
      await lastField(page).press("Enter");
    });
    await expect(page).toHaveURL(`${core.url}load?last=100`);
    expect(topLevel(api.stats)).toEqual(topLevel(stats("--last", "100")));
    expect(api.stats.total).toBe(100);
    expect(flows).toBeGreaterThan(100);
    expect(byKey(api.stats.endpoints)).toEqual(aggregated(ls("--last", "100")));
    await expectShown(page, api, "last 100");
    await expect(page.getByTestId("scope-sum")).toHaveText("last 100 flows · all services · 100 flows");
  });

  test("AC-2: an invalid Last N is refused inline: the field is marked, the previous figures stay, and nothing is fetched", async ({ page }) => {
    await openLoad(page);
    const api = await figuresAfter(page, "last=100", async () => {
      await lastField(page).fill("100");
      await lastField(page).press("Enter");
    });
    await expectShown(page, api, "last 100");
    const fetched: string[] = [];
    page.on("request", (r) => new URL(r.url()).pathname === "/api/v1/stats" && fetched.push(r.url()));
    for (const bad of ["0", "1001", "abc", "-5", "1.5"]) {
      await lastField(page).fill(bad);
      await lastField(page).press("Enter");
      await expect(page.getByTestId("load-last-err")).toHaveText("Last N must be a whole number from 1 to 1000, or empty for the whole buffer.");
      await expect(lastField(page)).toHaveAttribute("aria-invalid", "true");
      await expect(lastField(page)).toHaveAttribute("aria-describedby", "load-last-err");
    }
    await page.waitForTimeout(500);
    expect(fetched, "nothing is fetched for an invalid N").toEqual([]);
    await expectShown(page, api, "the previous figures stay");
    await expect(page).toHaveURL(`${core.url}load?last=100`);
    await expect(page.getByTestId("scope-sum")).toHaveText("last 100 flows · all services · 100 flows");
    await expectAxeClean(page, "invalid Last N");
    await figuresAfter(page, "", () => lastField(page).fill(""));
    await expect(page.getByTestId("load-last-err")).toHaveText("");
    await expect(lastField(page)).not.toHaveAttribute("aria-invalid", /.*/);
  });

  test("AC-2: the scope is part of the URL: opening it restores the scope, scope changes replace the history entry, and invalid values are dropped with the quiet notice", async ({ page }) => {
    let api = await openLoad(page, "/load?service=gateway&service=billing&last=50", "service=billing&service=gateway&last=50");
    expect(topLevel(api.stats)).toEqual(topLevel(stats("--service", "gateway,billing", "--last", "50")));
    await expect(page).toHaveURL(`${core.url}load?service=billing&service=gateway&last=50`);
    await expect(lastField(page)).toHaveValue("50");
    await expect(page.getByTestId("load-scope-service")).toHaveText("Entry services: billing, gateway");
    // The last 50 of the scope's own flows: gateway and billing served fewer than 50.
    expect(api.stats.total).toBeLessThan(50);
    await expect(page.getByTestId("scope-sum")).toHaveText(`last 50 flows · billing, gateway · ${api.stats.total} flows`);
    const depth = await page.evaluate(() => history.length);
    await figuresAfter(page, "service=billing&service=gateway", () => lastField(page).fill(""));
    await figuresAfter(page, "service=billing", () => chooseService(page, "gateway", false));
    expect(await page.evaluate(() => history.length), "scope changes add no history entry").toBe(depth);
    await page.reload();
    await expect(page.getByTestId("scope-sum")).toHaveText(/^Whole buffer · billing · \d+ flows$/);

    api = await openLoad(page, `/load?last=0&service=nosuch&baseline=before&foo=1&service=${encodeURIComponent(EXPRESS)}`, `service=${encodeURIComponent(EXPRESS)}`);
    // Since REWYND-025 a baseline the core does not list is dropped and named too.
    await expect(page.getByTestId("load-url-notice")).toHaveText(
      "Ignored 4 filter parameters in the address: last=0, service=nosuch, foo=1, baseline=before. Showing the figures without them.",
    );
    await expect(page).toHaveURL(`${core.url}load?service=${EXPRESS}`);
    expect(api.stats).toEqual(stats("--service", EXPRESS));
    await expectAxeClean(page, "address notice");
    await page.getByTestId("load-dismiss-notice").click();
    await expect(page.getByTestId("load-url-notice")).toHaveCount(0);
    await expect(lastField(page)).toBeFocused();
  });
});

test.describe("AC-3: nothing recorded", () => {
  test("AC-3: with nothing recorded the view shows the designed empty state, never a table of zeros, and it goes to how to start", async ({ page }) => {
    const fresh = await startCore();
    try {
      await page.addInitScript(() => localStorage.setItem("rewynd.theme", "dark"));
      await page.goto(new URL("/load", fresh.url).href);
      const empty = page.getByTestId("load-empty");
      await expect(empty).toBeVisible();
      await expect(empty.getByRole("heading", { level: 1 })).toHaveText("Nothing to measure yet");
      await expect(empty.locator(".empty-body")).toHaveText(
        "The load view summarises what is in the buffer — throughput, p50/p95/p99, errors and the worst endpoints. Record a few requests and the figures appear here.",
      );
      await expect(page.getByTestId("scope-sum")).toHaveText("Nothing recorded");
      await expect(page.locator("#load-table")).toHaveCount(0);
      await expect(page.locator("#load-tiles")).toHaveCount(0);
      await expectAxeClean(page, "load-empty");
      // The first flow brings the figures, with no reload.
      await send(fresh.otlp, [http({ path: "/api/feed", route: "/api/feed", durMs: 42 })]);
      await expect(page.getByTestId("tile-flows-v")).toHaveText("1");
      await expect(page.getByTestId("load-empty")).toHaveCount(0);
      // A clear from the CLI brings it back.
      expect(fresh.cli(["clear"]).code).toBe(0);
      await expect(page.getByTestId("load-empty")).toBeVisible();
      await page.getByRole("button", { name: "See how to start recording" }).click();
      await expect(page).toHaveURL(fresh.url);
    } finally {
      await fresh.stop();
    }
  });
});

test.describe("AC-4: the figures refresh as data arrives", () => {
  /**
   * feed records a GET /api/feed every 250 ms until stop is called. Its 42 ms is that endpoint's p95
   * already, so the rows keep their places while the counts move.
   */
  function feed(): () => Promise<void> {
    let on = true;
    const loop = (async () => {
      while (on) {
        await send(core.otlp, [http({ path: "/api/feed", route: "/api/feed", durMs: 42 })]);
        await new Promise((r) => setTimeout(r, 250));
      }
    })();
    return async () => {
      on = false;
      await loop;
    };
  }

  /** watch records when the page starts each stats fetch, and whether the tiles ever leave the page. */
  async function watch(page: Page): Promise<number[]> {
    const starts: number[] = [];
    page.on("request", (r) => new URL(r.url()).pathname === "/api/v1/stats" && starts.push(Date.now()));
    await page.evaluate(() => {
      const w = window as unknown as { tilesLeft: number };
      w.tilesLeft = 0;
      new MutationObserver(() => {
        if (!document.getElementById("load-tiles")) w.tilesLeft++;
      }).observe(document.body, { childList: true, subtree: true });
    });
    return starts;
  }

  const gaps = (t: number[]) => t.slice(1).map((x, i) => x - t[i]!);

  test("AC-4: while open, figures refresh as data arrives at most once every 2 s, never flash, and keep the sort and the scroll position", async ({ page }) => {
    await openLoad(page);
    await page.getByTestId("load-sort-p95").click();
    await page.getByTestId("load-sort-p95").click();
    await expect(page.locator("#load-table thead th").nth(3)).toHaveAttribute("aria-sort", "ascending");
    const scroller = page.getByTestId("load-main");
    await scroller.evaluate((el) => (el.scrollTop = 420));
    const top = await scroller.evaluate((el) => el.scrollTop);
    expect(top).toBeGreaterThan(300);
    const before = Number(await page.getByTestId("tile-flows-v").textContent());
    const starts = await watch(page);
    const stop = feed();
    await page.waitForTimeout(7000);
    await stop();
    await expect.poll(async () => Number(await page.getByTestId("tile-flows-v").textContent()), { timeout: 5000 }).toBeGreaterThan(before);
    expect(starts.length, `refreshes at ${starts}`).toBeGreaterThanOrEqual(3);
    for (const g of gaps(starts)) expect(g, `gaps ${gaps(starts)}`).toBeGreaterThanOrEqual(1950);
    expect(await page.evaluate(() => (window as unknown as { tilesLeft: number }).tilesLeft), "the figures never left the page").toBe(0);
    await expect(page.locator("#load-table thead th").nth(3)).toHaveAttribute("aria-sort", "ascending");
    const p95s = await page.locator('#load-table tbody tr[data-testid="load-row"] td:nth-child(4)').allTextContents();
    const ms = p95s.map((t) => (t.endsWith("ms") ? Number(t.slice(0, -2)) : Number(t.slice(0, -1)) * 1000));
    expect(ms).toEqual([...ms].sort((a, b) => a - b));
    expect(await scroller.evaluate((el) => el.scrollTop), "the scroll position").toBe(top);
  });

  test("AC-4: a slow computation backs the refresh off to 5 × compute_ms (stubbed at 1,000 ms: every 5 s)", async ({ page }) => {
    await page.route("**/api/v1/stats*", async (route) => {
      const res = await route.fetch();
      const body = (await res.json()) as Api;
      await route.fulfill({ response: res, json: { ...body, compute_ms: 1000 } });
    });
    await openLoad(page);
    const starts = await watch(page);
    const stop = feed();
    await page.waitForTimeout(16_000);
    await stop();
    expect(starts.length, `refreshes at ${starts}`).toBeGreaterThanOrEqual(2);
    for (const g of gaps(starts)) expect(g, `gaps ${gaps(starts)}`).toBeGreaterThanOrEqual(4950);
  });
});

test.describe("AC-5: from an endpoint to its requests", () => {
  test("AC-5: Requests on billing GET /health opens the list filtered to its method, route and service with a removable chip", async ({ page }) => {
    await openLoad(page);
    const row = page.locator('#load-table tbody tr[data-testid="load-row"]').filter({ has: page.locator(".svc-tag", { hasText: /^billing$/ }) }).filter({ hasText: "/health" });
    await row.getByRole("button", { name: /^Requests/ }).click();
    await expect(page).toHaveURL(`${core.url}?method=GET&route=/health&entry_service=billing`);
    await expect(page.getByTestId("endpoint-chip")).toHaveText("EndpointGET /health · billing");
    const want = ls("--last", "1000").filter((r) => r.service === "billing" && r.method === "GET" && (r.route || r.path) === "/health");
    expect(want.length).toBeGreaterThan(1);
    await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", String(want.length));
    await expectAxeClean(page, "requests-endpoint-filter");
    await page.getByTestId("req-remove-endpoint").click();
    await expect(page.getByTestId("endpoint-chip")).toHaveCount(0);
    await expect(page).toHaveURL(core.url);
  });

  test("AC-5: with billing alone in scope a row's Requests carries billing; the list's last is never carried", async ({ page }) => {
    await openLoad(page, "/load?service=billing&last=100", "service=billing&last=100");
    await page.locator('#load-table tbody tr[data-testid="load-row"]').filter({ hasText: "/charge" }).click({ position: { x: 20, y: 10 } });
    await expect(page).toHaveURL(`${core.url}?method=POST&route=/charge&entry_service=billing`);
    await expect(page.getByTestId("endpoint-chip")).toHaveText("EndpointPOST /charge · billing");
  });

  test("AC-5: Slowest opens the detail of the request whose duration equals the endpoint's max, for every endpoint", async ({ page }) => {
    const api = await openLoad(page);
    expect(api.max_request_ids.map((m) => keyOf(m))).toEqual(api.stats.endpoints.map((e) => keyOf(e)));
    for (const [i, e] of api.stats.endpoints.entries()) {
      const m = api.max_request_ids[i]!;
      const run = core.cli(["show", m.id, "--json"]);
      expect(run.code, run.out).toBe(0);
      const r = JSON.parse(run.out) as Row;
      expect([r.service, r.method, r.route || r.path, r.duration_ms], keyOf(e)).toEqual([e.service, e.method, e.route, e.max_ms]);
    }
    for (const i of [0, 7, api.stats.endpoints.length - 1]) {
      const e = api.stats.endpoints[i]!;
      const button = page.locator('#load-table tbody tr[data-testid="load-row"]').nth(i).getByRole("button", { name: /^Slowest/ });
      await expect(button).toHaveAttribute("title", `Open the ${dur(e.max_ms)} request`);
      await button.click();
      // The detail (REWYND-021) reads the request's short id in the address, and its trace id in full.
      const id = api.max_request_ids[i]!.id;
      await expect(page).toHaveURL(new RegExp(`/requests/${id.slice(0, 8)}[0-9a-f]*$`));
      expect(id.startsWith(new URL(page.url()).pathname.slice("/requests/".length))).toBe(true);
      await expect(page.getByTestId("det-trace")).toContainText(id);
      await figuresAfter(page, "", () => page.goBack());
    }
  });

  test("AC-5: with the whole buffer and one recorded service, a row's Requests names no service", async ({ page }) => {
    const one = await startCore();
    try {
      await send(one.otlp, [http({ path: "/api/feed", route: "/api/feed", durMs: 42 }), http({ path: "/api/feed", route: "/api/feed", durMs: 17 })]);
      await page.goto(new URL("/load", one.url).href);
      await expect(page.getByTestId("tile-flows-v")).toHaveText("2");
      await page.locator("#load-table").getByRole("button", { name: /^Requests/ }).click();
      await expect(page).toHaveURL(`${one.url}?method=GET&route=/api/feed`);
      await expect(page.getByTestId("endpoint-chip")).toHaveText("EndpointGET /api/feed");
    } finally {
      await one.stop();
    }
  });
});

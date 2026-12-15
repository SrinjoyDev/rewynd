// The load view's state (REWYND-024): the endpoint table's sort (AC-1), the scope in the address
// and the figures' words (AC-2), the Requests link (AC-5), and the adaptive refresh (AC-4): at most
// once every max(2 s, 5 × compute_ms) as head moves, one fetch at a time, a rescope at once and
// aborting the fetch in flight, the figures and the sort kept across refreshes.
//
// REWYND-025 adds the baseline compared with: in the address (its AC-6), checked against the
// baselines the core lists, and compared within the same refresh, after the figures, never faster
// and never two at once (its checklist), ending when the baseline is gone.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { afterEach, beforeEach, describe, test } from "node:test";
import { fileURLToPath } from "node:url";
import { ApiError } from "../../src/api/client.ts";
import {
  decodeBaselines,
  decodeCompareResponse,
  decodeStatsResponse,
  type BaselineInfo,
  type CompareResponse,
  type Endpoint,
  type Head,
  type StatsResponse,
} from "../../src/api/types.ts";
import { decodeLoadAddress, listPath, loadPath, NO_FILTERS, noticeText, scopeQuery, WHOLE_SCOPE } from "../../src/logic/filtersUrl.ts";
import { capacity, connection, head, reconnectEpoch } from "../../src/state/connection.ts";
import { services } from "../../src/state/list.ts";
import {
  baselines,
  baselineScope,
  checkScopeLast,
  comparison,
  dataVersion,
  figures,
  lastDraft,
  lastError,
  leaveLoad,
  MIN_REFRESH_MS,
  nextSort,
  openScopeAddress,
  readBaselines,
  refreshDue,
  refreshEvery,
  requestsFilter,
  scope,
  scopeLastMessage,
  scopeIgnored,
  scopeRead,
  scopeSummary,
  selectBaseline,
  selected,
  sentence,
  servicesSummary,
  setScope,
  shownComparison,
  slowestIds,
  sort,
  sortEndpoints,
  startLoad,
  toggleService,
  typeScopeLast,
  WORST_FIRST,
  type LoadDeps,
} from "../../src/state/load.ts";
import { barHeight, pct } from "../../src/views/Load/Tiles.tsx";

const testdata = resolve(fileURLToPath(import.meta.url), "../../../../../core/internal/ui/testdata");
const golden = (name: string): StatsResponse => decodeStatsResponse(JSON.parse(readFileSync(resolve(testdata, name), "utf8")));

const ep = (o: Partial<Endpoint> & Pick<Endpoint, "route">): Endpoint => ({
  method: "GET",
  count: 1,
  errors: 0,
  error_rate: 0,
  p95_ms: 10,
  max_ms: 10,
  ...o,
});

const keys = (es: Endpoint[]) => es.map((e) => `${e.service ?? ""} ${e.method} ${e.route}`);

describe("the endpoint table's sort (AC-1)", () => {
  test("worst first is the default, shown on Errors, and is exactly the server's order", () => {
    assert.deepEqual(WORST_FIRST, { column: "errors", dir: "descending" });
    const g = golden("stats.json").stats.endpoints;
    assert.deepEqual(sortEndpoints(g, WORST_FIRST), g);
    // The server's order is error rate, then p95, both descending.
    for (let i = 1; i < g.length; i++) {
      const [a, b] = [g[i - 1]!, g[i]!];
      assert.ok(a.error_rate > b.error_rate || (a.error_rate === b.error_rate && a.p95_ms >= b.p95_ms), `${i}`);
    }
  });

  test("the same column flips; a new one starts ascending for Endpoint and descending for the figures", () => {
    assert.deepEqual(nextSort(WORST_FIRST, "errors"), { column: "errors", dir: "ascending" });
    assert.deepEqual(nextSort({ column: "errors", dir: "ascending" }, "errors"), WORST_FIRST);
    assert.deepEqual(nextSort(WORST_FIRST, "endpoint"), { column: "endpoint", dir: "ascending" });
    for (const c of ["count", "p95", "max"] as const) assert.deepEqual(nextSort({ column: "endpoint", dir: "ascending" }, c), { column: c, dir: "descending" });
    assert.deepEqual(nextSort({ column: "p95", dir: "descending" }, "p95"), { column: "p95", dir: "ascending" });
  });

  test("each column sorts by its figure, and ties keep the server's order", () => {
    const es = [
      ep({ route: "/b", count: 5, errors: 1, error_rate: 0.2, p95_ms: 30, max_ms: 90 }),
      ep({ route: "/a", count: 5, errors: 0, error_rate: 0, p95_ms: 80, max_ms: 80 }),
      ep({ service: "gateway", route: "/a", count: 2, errors: 0, error_rate: 0, p95_ms: 5, max_ms: 400 }),
      ep({ method: "POST", route: "/a", count: 9, errors: 0, error_rate: 0, p95_ms: 5, max_ms: 5 }),
    ];
    assert.deepEqual(keys(sortEndpoints(es, { column: "count", dir: "descending" })), [" POST /a", " GET /b", " GET /a", "gateway GET /a"]);
    assert.deepEqual(keys(sortEndpoints(es, { column: "count", dir: "ascending" })), ["gateway GET /a", " GET /b", " GET /a", " POST /a"]);
    assert.deepEqual(keys(sortEndpoints(es, { column: "max", dir: "descending" })), ["gateway GET /a", " GET /b", " GET /a", " POST /a"]);
    assert.deepEqual(keys(sortEndpoints(es, { column: "p95", dir: "ascending" })), ["gateway GET /a", " POST /a", " GET /b", " GET /a"]);
    // Errors is error rate, then p95: what worst first means.
    assert.deepEqual(keys(sortEndpoints(es, { column: "errors", dir: "ascending" })), ["gateway GET /a", " POST /a", " GET /a", " GET /b"]);
    // Endpoint is what the cell reads: service (when split), method, route.
    assert.deepEqual(keys(sortEndpoints(es, { column: "endpoint", dir: "ascending" })), [" GET /a", " GET /b", " POST /a", "gateway GET /a"]);
    assert.deepEqual(keys(sortEndpoints(es, { column: "endpoint", dir: "descending" })), ["gateway GET /a", " POST /a", " GET /b", " GET /a"]);
    assert.equal(es[0]!.route, "/b", "sorting never reorders the figures it was given");
  });

  test("each endpoint finds its slowest request by service, method and route", () => {
    const g = golden("stats.json");
    const ids = slowestIds(g.max_request_ids);
    for (const e of g.stats.endpoints) assert.ok(ids.get(`${e.service ?? ""}\u0000${e.method} ${e.route}`), `${e.service} ${e.method} ${e.route}`);
    assert.equal(ids.size, g.stats.endpoints.length);
  });
});

describe("the scope in the address (AC-2)", () => {
  const ctx = { capacity: 1000, services: new Set(["billing", "gateway", "@rewynd/example-express-postgres"]) };

  test("the address uses the API's names, the services sorted and given once", () => {
    assert.equal(loadPath(WHOLE_SCOPE), "/load");
    assert.equal(loadPath({ services: ["billing", "gateway"], last: 100 }), "/load?service=billing&service=gateway&last=100");
    assert.equal(loadPath({ services: ["@rewynd/example-express-postgres"], last: null }), "/load?service=@rewynd/example-express-postgres");
    assert.equal(loadPath({ services: ["a&b c"], last: null }), "/load?service=a%26b%20c");
    const d = decodeLoadAddress("?service=gateway&service=billing&service=gateway&last=100", ctx);
    assert.deepEqual(d, { scope: { services: ["billing", "gateway"], last: 100 }, baseline: null, dropped: [] });
    assert.equal(loadPath(d.scope), "/load?service=billing&service=gateway&last=100");
    assert.deepEqual(decodeLoadAddress(loadPath({ services: ["@rewynd/example-express-postgres"], last: 7 }).slice(5), ctx).scope, {
      services: ["@rewynd/example-express-postgres"],
      last: 7,
    });
  });

  test("an invalid or unrecorded value is dropped and named; baseline is read for the baselines to check", () => {
    const d = decodeLoadAddress("?last=0&service=nosuch&baseline=before&foo=1&service=billing&last=abc", ctx);
    assert.deepEqual(d.scope, { services: ["billing"], last: null });
    assert.equal(d.baseline, "before");
    assert.deepEqual(d.dropped, ["last=0", "service=nosuch", "foo=1", "last=abc"]);
    for (const bad of ["last=-1", "last=1001", "last=1.5", "last=+5", "last=", "service=", "service=a%00b"]) {
      assert.equal(decodeLoadAddress(`?${bad}`, ctx).dropped.length, 1, bad);
      assert.deepEqual(decodeLoadAddress(`?${bad}`, ctx).scope, WHOLE_SCOPE, bad);
    }
    assert.deepEqual(decodeLoadAddress("?last=5&last=6", ctx), { scope: { services: [], last: 5 }, baseline: null, dropped: ["last=6"] });
    assert.deepEqual(decodeLoadAddress("?%zz=1", ctx).dropped, ["%zz=1"]);
    assert.deepEqual(decodeLoadAddress("?baseline=before", ctx), { scope: WHOLE_SCOPE, baseline: "before", dropped: [] });
    assert.deepEqual(noticeText(3, "the figures"), { lead: "Ignored 3 filter parameters in the address: ", tail: ". Showing the figures without them." });
    assert.deepEqual(noticeText(1, "the figures"), { lead: "Ignored 1 filter parameter in the address: ", tail: ". Showing the figures without it." });
    assert.deepEqual(noticeText(1), { lead: "Ignored 1 filter parameter in the address: ", tail: ". Showing the list without it." });
  });

  test("the baseline compared with is in the address after the scope, encoded, and given once (REWYND-025 AC-6)", () => {
    assert.equal(loadPath(WHOLE_SCOPE, "before"), "/load?baseline=before");
    assert.equal(loadPath({ services: ["billing"], last: 100 }, "before"), "/load?service=billing&last=100&baseline=before");
    assert.equal(loadPath(WHOLE_SCOPE, "Nightly run"), "/load?baseline=Nightly%20run");
    assert.equal(loadPath(WHOLE_SCOPE, "a&b=c#d"), "/load?baseline=a%26b%3Dc%23d");
    assert.equal(loadPath(WHOLE_SCOPE, null), "/load");
    for (const name of ["before", "Nightly run", "a&b=c#d", "x+y", "50%"]) assert.equal(decodeLoadAddress(loadPath(WHOLE_SCOPE, name).slice(5), ctx).baseline, name, name);
    assert.deepEqual(decodeLoadAddress("?baseline=a&baseline=b", ctx), { scope: WHOLE_SCOPE, baseline: "a", dropped: ["baseline=b"] });
    assert.deepEqual(decodeLoadAddress("?baseline=", ctx), { scope: WHOLE_SCOPE, baseline: null, dropped: ["baseline="] });
    assert.deepEqual(decodeLoadAddress(`?baseline=${"x".repeat(251)}`, ctx).baseline, null);
    assert.deepEqual(decodeLoadAddress(`?baseline=${"x".repeat(250)}`, ctx).baseline, "x".repeat(250));
  });

  test("the API query is fully encoded; a chosen service the buffer no longer holds is left out, and none left is never sent", () => {
    assert.deepEqual(scopeQuery(WHOLE_SCOPE), { query: "", nothing: false });
    assert.deepEqual(scopeQuery({ services: ["@rewynd/x", "billing"], last: 100 }), { query: "service=%40rewynd%2Fx&service=billing&last=100", nothing: false });
    assert.deepEqual(scopeQuery({ services: ["billing", "gone"], last: null }, new Set(["billing"])), { query: "service=billing", nothing: false });
    assert.deepEqual(scopeQuery({ services: ["gone"], last: 5 }, new Set(["billing"])), { query: "last=5", nothing: true });
  });

  test("Last N is a whole number from 1 to the capacity, or empty for the whole buffer, with the scope's own message", () => {
    assert.equal(scopeLastMessage(1000), "Last N must be a whole number from 1 to 1000, or empty for the whole buffer.");
    assert.deepEqual(checkScopeLast("", 1000), { ok: true, value: null });
    assert.deepEqual(checkScopeLast(" 100 ", 1000), { ok: true, value: 100 });
    assert.deepEqual(checkScopeLast("1000", 1000), { ok: true, value: 1000 });
    for (const bad of ["0", "1001", "-1", "abc", "1.5", "+5"]) assert.deepEqual(checkScopeLast(bad, 1000), { ok: false, message: scopeLastMessage(1000) }, bad);
  });

  test("the summary says what the figures shown cover, and the services control what is chosen", () => {
    assert.equal(scopeSummary({ scope: {}, stats: { ...golden("stats.json").stats, total: 312 } }), "Whole buffer · all services · 312 flows");
    assert.equal(scopeSummary({ scope: { services: ["billing"], last: 100 }, stats: { ...golden("stats.json").stats, total: 100 } }), "last 100 flows · billing · 100 flows");
    assert.equal(scopeSummary({ scope: { services: ["billing", "gateway"] }, stats: { ...golden("stats.json").stats, total: 7 } }), "Whole buffer · billing, gateway · 7 flows");
    // One is singular (the plural fix carried from REWYND-024's review).
    assert.equal(scopeSummary({ scope: { last: 1 }, stats: { ...golden("stats.json").stats, total: 1 } }), "last 1 flow · all services · 1 flow");
    assert.equal(servicesSummary([]), "Entry services: all");
    assert.equal(servicesSummary(["billing", "gateway"]), "Entry services: billing, gateway");
  });

  test("figures read as rewynd stats prints them, and the spread's bars as designed", () => {
    assert.equal(pct(0.3333333333333333, 1), "33.3%");
    assert.equal(pct(0.2, 0), "20%");
    assert.equal(pct(0, 1), "0.0%");
    assert.equal(barHeight(0, 10), 2);
    assert.equal(barHeight(1, 100), 6);
    assert.equal(barHeight(50, 100), 50);
    assert.equal(barHeight(100, 100), 100);
  });
});

describe("an endpoint's Requests link (AC-5)", () => {
  const link = (e: Endpoint, s?: string[]) => listPath({ ...NO_FILTERS, ...requestsFilter(e, s) });

  test("names the row's own service when the figures are split", () => {
    assert.equal(link(ep({ service: "billing", route: "/health" }), undefined), "/?method=GET&route=/health&entry_service=billing");
    assert.equal(link(ep({ service: "billing", route: "/health" }), ["billing", "gateway"]), "/?method=GET&route=/health&entry_service=billing");
  });

  test("names the scope's service when it names exactly one, and none for the whole buffer; last is never carried", () => {
    assert.equal(link(ep({ method: "POST", route: "/charge" }), ["billing"]), "/?method=POST&route=/charge&entry_service=billing");
    assert.equal(link(ep({ route: "/api/users/:id" }), undefined), "/?method=GET&route=/api/users/:id");
    assert.equal(link(ep({ route: "/api/users/:id" }), []), "/?method=GET&route=/api/users/:id");
  });
});

// ---- the refresh (AC-4) ---------------------------------------------------------------------------

describe("the refresh rule (AC-4)", () => {
  test("at most once every max(2 s, 5 × compute_ms)", () => {
    assert.equal(MIN_REFRESH_MS, 2000);
    assert.equal(refreshEvery(0), 2000);
    assert.equal(refreshEvery(1.5), 2000);
    assert.equal(refreshEvery(400), 2000);
    assert.equal(refreshEvery(401), 2005);
    assert.equal(refreshEvery(1400), 7000);
  });

  test("a fetch is due only when head moved past the figures, never while one is in flight", () => {
    const st = { inFlight: false, lastStart: null, computeMs: 0, version: null };
    assert.equal(refreshDue(st, "v1", 0), 0);
    assert.equal(refreshDue({ ...st, inFlight: true }, "v1", 0), null);
    assert.equal(refreshDue({ ...st, lastStart: 1000, version: "v1" }, "v1", 9e9), null);
    assert.equal(refreshDue({ ...st, lastStart: 1000, version: "v1" }, "v2", 1500), 1500);
    assert.equal(refreshDue({ ...st, lastStart: 1000, version: "v1", computeMs: 1000 }, "v2", 1500), 4500);
    assert.equal(refreshDue({ ...st, lastStart: 1000, version: "v1" }, "v2", 3500), 0);
  });

  test("the data version is the database, ingest_seq, clear_epoch and count", () => {
    const h = { db_id: "d", ingest_seq: 3, clear_epoch: 1, count: 9 };
    assert.notEqual(dataVersion(h), dataVersion({ ...h, ingest_seq: 4 }));
    assert.notEqual(dataVersion(h), dataVersion({ ...h, clear_epoch: 2 }));
    assert.notEqual(dataVersion(h), dataVersion({ ...h, count: 8 }));
    assert.notEqual(dataVersion(h), dataVersion({ ...h, db_id: "e" }));
  });
});

const HEAD: Head = {
  api_version: 1,
  build_id: "b",
  db_id: "a1b2c3d4e5f60718",
  ingest_seq: 1,
  clear_epoch: 0,
  count: 12,
  capacity: 1000,
  oldest_started_at: 1,
  newest_started_at: 2,
  cursor: "rc1.a1b2c3d4e5f60718.1",
};

type Pending = { query: string; signal: AbortSignal; resolve: (r: StatsResponse) => void; reject: (e: unknown) => void; at: number };
type PendingCompare = { name: string; query: string; signal: AbortSignal; resolve: (r: CompareResponse) => void; reject: (e: unknown) => void; at: number };

const LISTED: BaselineInfo[] = decodeBaselines(JSON.parse(readFileSync(resolve(testdata, "baselines.json"), "utf8"))).baselines;
const compareGolden = (): CompareResponse => decodeCompareResponse(JSON.parse(readFileSync(resolve(testdata, "baseline-compare.json"), "utf8")));

// A fake clock and stats endpoint: each fetch waits until the test answers it.
class Harness {
  now = 0;
  timers = new Map<number, { fn: () => void; at: number }>();
  nextID = 1;
  visible = true;
  fetches: Pending[] = [];
  compares: PendingCompare[] = [];
  /** What GET /api/v1/baselines answers: the golden's before, billing-only and broken (unreadable). */
  listed: BaselineInfo[] | Error = LISTED;
  listReads = 0;

  deps(): Partial<LoadDeps> {
    return {
      fetchCompare: (name, query, signal) =>
        new Promise((resolve, reject) => {
          this.compares.push({ name, query, signal, resolve, reject, at: this.now });
          signal.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
        }),
      fetchBaselines: () => {
        this.listReads++;
        const l = this.listed;
        return l instanceof Error ? Promise.reject(l) : Promise.resolve(l);
      },
      fetchStats: (query, signal) =>
        new Promise((resolve, reject) => {
          this.fetches.push({ query, signal, resolve, reject, at: this.now });
          signal.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")));
        }),
      now: () => this.now,
      setTimer: (fn, ms) => {
        const id = this.nextID++;
        this.timers.set(id, { fn, at: this.now + ms });
        return id;
      },
      clearTimer: (id) => void this.timers.delete(id as number),
      isVisible: () => this.visible,
    };
  }

  /** advance moves the clock on, running each timer that falls due, in order. */
  advance(ms: number): void {
    const end = this.now + ms;
    for (;;) {
      const due = [...this.timers].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
      if (!due) break;
      this.timers.delete(due[0]);
      this.now = due[1].at;
      due[1].fn();
    }
    this.now = end;
  }

  /** answer resolves the oldest open fetch with figures computed in computeMs, and lets the page take them. */
  async answer(computeMs = 1.5, total = 12): Promise<StatsResponse> {
    const f = this.fetches.find((x) => !x.signal.aborted && !(x as { done?: boolean }).done);
    assert.ok(f, "a fetch is open");
    (f as { done?: boolean }).done = true;
    const g = golden("stats.json");
    const r = { ...g, compute_ms: computeMs, stats: { ...g.stats, total } };
    f.resolve(r);
    await settle();
    return r;
  }

  open(): Pending[] {
    return this.fetches.filter((x) => !x.signal.aborted && !(x as { done?: boolean }).done);
  }

  openCompares(): PendingCompare[] {
    return this.compares.filter((x) => !x.signal.aborted && !(x as { done?: boolean }).done);
  }

  /** failCompare fails the open comparison with err. */
  async failCompare(err: unknown): Promise<void> {
    const c = this.openCompares()[0];
    assert.ok(c, "a comparison is open");
    (c as { done?: boolean }).done = true;
    c.reject(err);
    await settle();
  }

  /** compared resolves the open comparison with the golden's, as the baseline it asked for. */
  async compared(): Promise<CompareResponse> {
    const [c, ...more] = this.openCompares();
    assert.ok(c, "a comparison is open");
    assert.equal(more.length, 0, "never two comparisons at once");
    (c as { done?: boolean }).done = true;
    const g = compareGolden();
    const r = { ...g, baseline: { ...g.baseline, name: c.name } };
    c.resolve(r);
    await settle();
    return r;
  }
}

const settle = () => new Promise((r) => setTimeout(r, 0));

describe("the figures stay current while the view is open (AC-4)", () => {
  let h: Harness;
  let stop: () => void;

  beforeEach(() => {
    h = new Harness();
    capacity.value = 1000;
    services.value = ["billing", "gateway"];
    head.value = HEAD;
    scope.value = WHOLE_SCOPE;
    sort.value = WORST_FIRST;
    figures.value = null;
    lastDraft.value = "";
    lastError.value = "";
    selected.value = null;
    comparison.value = null;
    stop = startLoad(h.deps());
  });

  afterEach(() => {
    stop();
    leaveLoad();
  });

  test("nothing is fetched until the address is read; then the figures arrive", async () => {
    assert.equal(h.fetches.length, 0);
    await openScopeAddress("?last=100");
    assert.equal(scopeRead.value, true);
    assert.deepEqual(h.fetches.map((f) => f.query), ["last=100"]);
    const r = await h.answer();
    assert.equal(figures.value, r);
  });

  test("head moving refreshes no faster than every 2 s, one fetch at a time, and keeps the figures until the new ones arrive", async () => {
    await openScopeAddress("");
    const first = await h.answer(1.5);
    head.value = { ...HEAD, ingest_seq: 2 };
    assert.equal(h.fetches.length, 1, "not before 2 s since the last fetch began");
    h.advance(1999);
    assert.equal(h.fetches.length, 1);
    h.advance(1);
    assert.equal(h.fetches.length, 2);
    assert.equal(h.fetches[1]!.at, 2000);
    // While it is in flight, more data owes nothing more.
    head.value = { ...HEAD, ingest_seq: 3 };
    h.advance(10_000);
    assert.equal(h.open().length, 1);
    assert.equal(figures.value, first, "the figures shown stay while the next are fetched");
    await h.answer(1.5, 13);
    assert.equal(figures.value!.stats.total, 13);
    // Head moved during that fetch: the next is due 2 s after it began, which has passed.
    assert.equal(h.fetches.length, 3);
    assert.equal(h.fetches[2]!.at, 12_000);
  });

  test("an unchanged head owes no refresh", async () => {
    await openScopeAddress("");
    await h.answer();
    head.value = { ...HEAD };
    h.advance(60_000);
    assert.equal(h.fetches.length, 1);
  });

  test("a slow computation backs the refresh off to 5 × compute_ms", async () => {
    await openScopeAddress("");
    await h.answer(1400); // a 50,000-request buffer: refresh every 7 s
    head.value = { ...HEAD, ingest_seq: 2 };
    h.advance(6999);
    assert.equal(h.fetches.length, 1);
    h.advance(1);
    assert.equal(h.fetches.length, 2);
    await h.answer(1400);
    head.value = { ...HEAD, ingest_seq: 3 };
    h.advance(6999);
    assert.equal(h.fetches.length, 2);
    h.advance(1);
    assert.equal(h.fetches.length, 3);
    const starts = h.fetches.map((f) => f.at);
    for (let i = 1; i < starts.length; i++) assert.ok(starts[i]! - starts[i - 1]! >= 7000, `fetch ${i} ${starts}`);
  });

  test("a rescope fetches at once, aborts the fetch in flight, and a late answer for the old scope is never shown", async () => {
    await openScopeAddress("");
    const stale = h.fetches[0]!;
    toggleService("billing", true);
    assert.equal(stale.signal.aborted, true);
    assert.deepEqual(h.open().map((f) => f.query), ["service=billing"]);
    stale.resolve({ ...golden("stats.json"), compute_ms: 1 });
    await settle();
    assert.equal(figures.value, null);
    const r = await h.answer();
    assert.equal(figures.value, r);
    toggleService("gateway", true);
    assert.deepEqual(h.open().map((f) => f.query), ["service=billing&service=gateway"]);
    assert.equal(figures.value, r, "the previous figures stay until the rescoped ones arrive");
  });

  test("an invalid Last N is refused inline: nothing is fetched and the figures stay", async () => {
    await openScopeAddress("");
    const r = await h.answer();
    typeScopeLast("0", true);
    assert.equal(lastError.value, scopeLastMessage(1000));
    assert.equal(h.fetches.length, 1);
    assert.equal(figures.value, r);
    typeScopeLast("100", true);
    assert.equal(lastError.value, "");
    assert.deepEqual(scope.value, { services: [], last: 100 });
    assert.deepEqual(h.open().map((f) => f.query), ["last=100"]);
    typeScopeLast("", true);
    assert.deepEqual(scope.value, WHOLE_SCOPE);
  });

  test("the sort is the developer's across refreshes and rescopes", async () => {
    await openScopeAddress("");
    await h.answer();
    sort.value = { column: "p95", dir: "ascending" };
    head.value = { ...HEAD, ingest_seq: 2 };
    h.advance(2000);
    await h.answer();
    setScope({ services: ["billing"], last: null });
    await h.answer();
    assert.deepEqual(sort.value, { column: "p95", dir: "ascending" });
  });

  test("a failed fetch keeps the figures and is tried again after the interval", async () => {
    await openScopeAddress("");
    const r = await h.answer();
    head.value = { ...HEAD, ingest_seq: 2 };
    h.advance(2000);
    h.open()[0]!.reject(new ApiError("network", "offline"));
    await settle();
    assert.equal(figures.value, r);
    h.advance(1999);
    assert.equal(h.fetches.length, 2);
    h.advance(1);
    assert.equal(h.fetches.length, 3);
  });

  test("a hidden page fetches nothing; the next head once visible does", async () => {
    await openScopeAddress("");
    await h.answer();
    h.visible = false;
    head.value = { ...HEAD, ingest_seq: 2 };
    h.advance(10_000);
    assert.equal(h.fetches.length, 1);
    h.visible = true;
    head.value = { ...HEAD, ingest_seq: 3 };
    assert.equal(h.fetches.length, 2);
  });

  test("a scope whose every service has left the buffer shows empty figures without asking the API", async () => {
    await openScopeAddress("");
    await h.answer();
    services.value = ["gateway"];
    setScope({ services: ["billing"], last: null });
    await settle();
    assert.equal(h.open().length, 0);
    assert.equal(figures.value!.stats.total, 0);
    assert.deepEqual(figures.value!.scope, { services: ["billing"] });
  });

  test("REWYND-020 AC-4/AC-6: while the core does not answer, or is another build, nothing is fetched and the figures stay", async () => {
    await openScopeAddress("");
    const r = await h.answer();
    const reads = h.listReads;
    for (const state of ["offline", "stale", "store-error"] as const) {
      connection.value = state;
      head.value = { ...HEAD, ingest_seq: 9 };
      h.advance(30_000);
      setScope({ services: [], last: 50 });
      selectBaseline("before");
      await readBaselines();
      await settle();
      assert.equal(h.open().length, 0, `${state}: no figures fetched`);
      assert.equal(h.openCompares().length, 0, `${state}: no comparison fetched`);
      assert.equal(h.listReads, reads, `${state}: the baselines are not read`);
      assert.equal(figures.value, r, `${state}: the figures shown stay`);
      selectBaseline(null);
      setScope(WHOLE_SCOPE);
    }
    connection.value = "live";
  });

  test("REWYND-020 AC-5: when the same build answers again, the figures owed and the baselines are read at once", async () => {
    await openScopeAddress("");
    await h.answer();
    connection.value = "offline";
    setScope({ services: [], last: 50 });
    await settle();
    h.advance(5000); // the outage: nothing is armed meanwhile
    assert.equal(h.open().length, 0);
    const reads = h.listReads;
    connection.value = "live";
    reconnectEpoch.value++;
    head.value = { ...HEAD };
    await settle();
    assert.deepEqual(h.open().map((f) => f.query), ["last=50"], "the rescope made while offline is fetched now");
    assert.equal(h.listReads, reads + 1, "the baselines are read again");
    await h.answer();
    reconnectEpoch.value++;
    head.value = { ...HEAD };
    h.advance(2000);
    await settle();
    assert.equal(h.open().length, 1, "a reconnect refetches the figures even when the data version did not move");
  });

  test("stopping aborts the fetch in flight", async () => {
    await openScopeAddress("");
    const f = h.fetches[0]!;
    stop();
    assert.equal(f.signal.aborted, true);
    stop = () => {};
  });
});

// ---- the baseline compared with (REWYND-025) ------------------------------------------------------

describe("the baseline compared with (REWYND-025: AC-3, AC-6, the compare throttle)", () => {
  let h: Harness;
  let stop: () => void;

  beforeEach(() => {
    h = new Harness();
    capacity.value = 1000;
    services.value = ["billing", "gateway"];
    head.value = HEAD;
    scope.value = WHOLE_SCOPE;
    figures.value = null;
    selected.value = null;
    comparison.value = null;
    scopeIgnored.value = [];
    stop = startLoad(h.deps());
  });

  afterEach(() => {
    stop();
    leaveLoad();
  });

  test("the baselines are read when the view starts, for the list and the select", async () => {
    await settle();
    assert.equal(h.listReads, 1);
    assert.deepEqual(baselines.value, LISTED);
  });

  test("a baseline in the address is compared with once the core lists it as readable", async () => {
    await openScopeAddress("?last=100&baseline=before");
    assert.equal(selected.value, "before");
    assert.deepEqual(scopeIgnored.value, []);
    assert.deepEqual(h.open().map((f) => f.query), ["last=100"]);
    assert.equal(h.openCompares().length, 0, "the comparison waits for the figures");
    await h.answer();
    assert.deepEqual(h.openCompares().map((c) => [c.name, c.query]), [["before", "last=100"]]);
    const c = await h.compared();
    assert.equal(comparison.value, c);
    assert.equal(shownComparison.value, c);
  });

  test("a baseline the core does not list, or lists as unreadable, is dropped with the quiet notice, never an error", async () => {
    await openScopeAddress("?baseline=nosuch");
    assert.equal(selected.value, null);
    assert.deepEqual(scopeIgnored.value, ["baseline=nosuch"]);
    await h.answer();
    assert.equal(h.compares.length, 0);
    await openScopeAddress("?baseline=broken&last=5");
    assert.equal(selected.value, null);
    assert.deepEqual(scopeIgnored.value, ["baseline=broken"]);
  });

  test("the comparison rides the figures' refresh: no faster than max(2 s, 5 × compute_ms), after the figures, never two at once", async () => {
    await openScopeAddress("?baseline=before");
    await h.answer();
    await h.compared();
    head.value = { ...HEAD, ingest_seq: 2 };
    h.advance(1999);
    assert.equal(h.fetches.length, 1);
    assert.equal(h.compares.length, 1);
    h.advance(1);
    assert.equal(h.fetches.length, 2);
    assert.equal(h.openCompares().length, 0, "not beside the figures");
    await h.answer(1400); // at t = 2000, computed in 1.4 s
    assert.equal(h.openCompares().length, 1, "then the comparison");
    head.value = { ...HEAD, ingest_seq: 3 };
    h.advance(3000);
    assert.equal(h.fetches.length, 2, "nothing while the comparison is in flight");
    await h.compared();
    // 5 × 1.4 s = 7 s from the start of the last fetch (t = 2000): t = 9000.
    h.advance(3999);
    assert.equal(h.fetches.length, 2);
    h.advance(1);
    assert.equal(h.fetches.length, 3);
    assert.equal(h.fetches[2]!.at, 9000);
    assert.equal(h.compares.length, 2);
  });

  test("choosing a baseline compares at once, aborts the fetch in flight, and never shows another baseline's comparison", async () => {
    await openScopeAddress("");
    await h.answer();
    selectBaseline("before");
    assert.equal(selected.value, "before");
    await h.answer();
    const old = h.openCompares()[0]!;
    selectBaseline("billing-only");
    assert.equal(old.signal.aborted, true);
    assert.equal(shownComparison.value, null);
    await h.answer();
    assert.deepEqual(h.openCompares().map((c) => c.name), ["billing-only"]);
    const c = await h.compared();
    assert.equal(shownComparison.value, c);
    assert.equal(c.baseline.name, "billing-only");
  });

  test("Stop comparing ends the comparison and fetches no more of it", async () => {
    await openScopeAddress("?baseline=before");
    await h.answer();
    await h.compared();
    selectBaseline(null);
    assert.equal(selected.value, null);
    assert.equal(shownComparison.value, null);
    await h.answer();
    assert.equal(h.openCompares().length, 0);
    assert.equal(comparison.value, null);
  });

  test("a baseline deleted elsewhere ends the comparison and the list is read again; a network failure keeps it and retries", async () => {
    await openScopeAddress("?baseline=before");
    await h.answer();
    const first = await h.compared();
    head.value = { ...HEAD, ingest_seq: 2 };
    h.advance(2000);
    await h.answer();
    await h.failCompare(new ApiError("network", "offline"));
    assert.equal(shownComparison.value, first, "kept");
    h.advance(2000);
    assert.equal(h.fetches.length, 3, "tried again after the interval");
    await h.answer();
    const reads = h.listReads;
    h.listed = LISTED.filter((b) => b.name !== "before");
    await h.failCompare(new ApiError("http", "no baseline", 404));
    assert.equal(selected.value, null);
    assert.equal(shownComparison.value, null);
    assert.ok(h.listReads > reads);
    assert.deepEqual(baselines.value!.map((b) => b.name), ["billing-only", "broken"]);
  });

  test("a list read after another shows the newer answer, even when the older one comes later", async () => {
    let answerOld!: (l: BaselineInfo[]) => void;
    let answerNew!: (l: BaselineInfo[]) => void;
    const answers = [new Promise<BaselineInfo[]>((r) => (answerOld = r)), new Promise<BaselineInfo[]>((r) => (answerNew = r))];
    stop();
    stop = startLoad({ ...h.deps(), fetchBaselines: () => answers.shift()! }); // its first read takes the older answer
    const newer = readBaselines(); // as after a save
    answerNew([LISTED[0]!]);
    await newer;
    answerOld(LISTED);
    await settle();
    assert.deepEqual(baselines.value!.map((b) => b.name), ["before"]);
  });

  test("a list read that no longer holds the baseline compared with ends the comparison", async () => {
    await openScopeAddress("?baseline=before");
    await h.answer();
    await h.compared();
    h.listed = [];
    await readBaselines(); // as the select's focus does
    await settle();
    assert.equal(selected.value, null);
  });

  test("a scope that holds no flow is not compared", async () => {
    await openScopeAddress("?baseline=before");
    await h.answer();
    await h.compared();
    services.value = ["gateway"];
    setScope({ services: ["billing"], last: null });
    await settle();
    assert.equal(h.openCompares().length, 0);
    assert.equal(comparison.value, null);
  });

  test("the baseline's scope can be used unless the buffer cannot hold it", () => {
    assert.deepEqual(baselineScope({ scope: null }, 1000), WHOLE_SCOPE);
    assert.deepEqual(baselineScope({ scope: { services: ["gateway", "billing"], last: 100 } }, 1000), { services: ["billing", "gateway"], last: 100 });
    assert.equal(baselineScope({ scope: { last: 2000 } }, 1000), null);
  });

  test("a server's reason reads as a sentence", () => {
    assert.equal(sentence("the baseline could not be deleted: permission denied"), "The baseline could not be deleted: permission denied.");
    assert.equal(sentence("Done."), "Done.");
    assert.equal(sentence(""), "");
  });
});


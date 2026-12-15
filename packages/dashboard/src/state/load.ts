// The load view's state (REQ-033 to REQ-038, NFR-010, NFR-011; Technical Design §5.9 "Load view",
// TD-15): the scope, the figures GET /api/v1/stats answered for it, the endpoint table's sort, the
// saved baselines, the one compared with, and the refresh that keeps the figures and the
// comparison current.
//
// While the view is open and the page visible, the figures are fetched again when head's data
// version (ingest_seq, clear_epoch, count) moves past the one they were fetched at, at most once
// every max(2 s, 5 × the last compute_ms), so an open load view cannot occupy a CPU core; one fetch
// at a time. A rescope fetches at once and aborts the fetch in flight. Figures are replaced only
// when new ones arrive, so a refresh never empties the view, and the sort is the developer's until
// they change it. The scope lives in the address (logic/filtersUrl.ts loadPath and
// decodeLoadAddress); an invalid Last N stays in its field, explained, and is never fetched.
//
// The comparison with a baseline (GET /api/v1/baselines/{name}/compare over the current scope) is
// part of the same fetch: right after the figures, so it follows their throttle and never runs
// beside another, and the server answers it from the computation the figures just made. Choosing a
// baseline, or stopping, fetches at once like a rescope; the baseline is in the address too.
//
// While the core does not answer, cannot read its store or is another build, nothing is fetched
// (connection.ts callsAllowed): the figures shown stay, marked stale, and a rescope meanwhile is
// fetched once the core answers again. When the same build comes back (reconnectEpoch), the figures
// and the baselines are read again.

import { batch, computed, effect, signal } from "@preact/signals";
import { ApiError, del, get, post } from "../api/client.ts";
import {
  decodeBaselines,
  decodeCompareResponse,
  decodeSavedBaseline,
  decodeStatsResponse,
  HISTOGRAM_BUCKETS,
  type BaselineInfo,
  type CompareResponse,
  type Endpoint,
  type Head,
  type MaxRequestID,
  type StatsResponse,
} from "../api/types.ts";
import { NOTHING_WRITTEN } from "../logic/baselines.ts";
import { plural } from "../logic/format.ts";
import {
  BASELINE_PARAM,
  decodeLoadAddress,
  namesServices,
  quote,
  sameScope,
  scopeQuery,
  sortedServices,
  wholeNumber,
  WHOLE_SCOPE,
  type Checked,
  type LoadScope,
} from "../logic/filtersUrl.ts";
import { callsAllowed, capacity, count, head, reconnectEpoch } from "./connection.ts";
import { refreshServices, services, TYPE_DEBOUNCE_MS } from "./list.ts";

// ---- the refresh rule (pure) ---------------------------------------------------------------------

/** The figures are fetched again no more often than this, and than 5 × the server's computation time. */
export const MIN_REFRESH_MS = 2000;
export const COMPUTE_FACTOR = 5;
/** A fetch gives up after this long: the 50,000-request figures take about 1.5 s when not cached. */
export const STATS_TIMEOUT_MS = 15_000;

/** refreshEvery is the shortest time between two refreshes after a computation of computeMs. */
export function refreshEvery(computeMs: number): number {
  return Math.max(MIN_REFRESH_MS, COMPUTE_FACTOR * computeMs);
}

/** dataVersion is what head says about the buffer's contents: the figures are current while it holds. */
export function dataVersion(h: Pick<Head, "db_id" | "ingest_seq" | "clear_epoch" | "count">): string {
  return `${h.db_id}.${h.ingest_seq}.${h.clear_epoch}.${h.count}`;
}

export type RefreshState = {
  /** A fetch is in flight. */
  inFlight: boolean;
  /** When the last fetch started (ms), null before the first. */
  lastStart: number | null;
  /** The last figures' compute_ms. */
  computeMs: number;
  /** The data version the last fetch started at, null before the first. */
  version: string | null;
};

/**
 * refreshDue is how long to wait before fetching the figures again for a head at version: null
 * when no fetch is due (one is in flight, or the figures are of this version), else the time left
 * of refreshEvery since the last fetch started (0 for now).
 */
export function refreshDue(st: RefreshState, version: string, now: number): number | null {
  if (st.inFlight || st.version === version) return null;
  if (st.lastStart === null) return 0;
  return Math.max(0, st.lastStart + refreshEvery(st.computeMs) - now);
}

// ---- the sort (pure) -----------------------------------------------------------------------------

export type SortColumn = "endpoint" | "count" | "errors" | "p95" | "max";
export type SortDir = "ascending" | "descending";
export type Sort = { column: SortColumn; dir: SortDir };

/** The default: worst first, the server's order (error rate, then p95), shown on the Errors column. */
export const WORST_FIRST: Sort = { column: "errors", dir: "descending" };

/** nextSort is a header's click: the same column flips; a new one starts ascending for Endpoint, descending for the figures. */
export function nextSort(cur: Sort, column: SortColumn): Sort {
  if (cur.column === column) return { column, dir: cur.dir === "ascending" ? "descending" : "ascending" };
  return { column, dir: column === "endpoint" ? "ascending" : "descending" };
}

const text = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);

const compare: Record<SortColumn, (a: Endpoint, b: Endpoint) => number> = {
  // What the cell reads: the service (when split), the method, the route.
  endpoint: (a, b) => text(a.service ?? "", b.service ?? "") || text(a.method, b.method) || text(a.route, b.route),
  count: (a, b) => a.count - b.count,
  errors: (a, b) => a.error_rate - b.error_rate || a.p95_ms - b.p95_ms,
  p95: (a, b) => a.p95_ms - b.p95_ms,
  max: (a, b) => a.max_ms - b.max_ms,
};

/**
 * sortEndpoints orders the endpoints for the table. Worst first is the server's own order; any
 * other sort is stable, so endpoints that tie keep the server's (worst-first) order.
 */
export function sortEndpoints(endpoints: readonly Endpoint[], sort: Sort): Endpoint[] {
  if (sort.column === WORST_FIRST.column && sort.dir === WORST_FIRST.dir) return [...endpoints];
  const sign = sort.dir === "ascending" ? 1 : -1;
  return endpoints
    .map((e, i) => [e, i] as const)
    .sort(([a, i], [b, j]) => sign * compare[sort.column](a, b) || i - j)
    .map(([e]) => e);
}

/** endpointKey names an endpoint row: its service (when split), method and route. */
export const endpointKey = (e: Pick<Endpoint, "service" | "method" | "route">): string => `${e.service ?? ""}\u0000${e.method} ${e.route}`;

/** slowestIds maps each endpoint to the id of its slowest request (max_request_ids, matched on service, method and route). */
export function slowestIds(ids: readonly MaxRequestID[]): Map<string, string> {
  return new Map(ids.map((m) => [endpointKey(m), m.id]));
}

// ---- what the view says (pure) -------------------------------------------------------------------

/** The Last N field's message: the scope's own, since an empty field is the whole buffer. */
export function scopeLastMessage(capacity: number): string {
  return `Last N must be a whole number from 1 to ${capacity}, or empty for the whole buffer.`;
}

/** checkScopeLast reads the Last N field: empty is the whole buffer, else a whole number from 1 to the capacity. */
export function checkScopeLast(text: string, capacity: number): Checked<number | null> {
  const t = text.trim();
  if (t === "") return { ok: true, value: null };
  const n = wholeNumber(t, 1, capacity);
  return n === null ? { ok: false, message: scopeLastMessage(capacity) } : { ok: true, value: n };
}

/** servicesSummary is the entry services control's text: "Entry services: all", or the chosen names. */
export function servicesSummary(chosen: readonly string[]): string {
  return `Entry services: ${chosen.length === 0 ? "all" : chosen.join(", ")}`;
}

/** scopeSummary is what the figures shown cover: "Whole buffer · all services · 312 flows", "last 100 flows · billing · 1 flow". */
export function scopeSummary(r: Pick<StatsResponse, "scope" | "stats">): string {
  const recency = r.scope.last ? `last ${plural(r.scope.last, "flow")}` : "Whole buffer";
  const svcs = r.scope.services?.length ? r.scope.services.join(", ") : "all services";
  return `${recency} · ${svcs} · ${plural(r.stats.total, "flow")}`;
}

/**
 * requestsFilter is an endpoint row's Requests link's filter (REQ-035): its method and route, and
 * the entry service the row is of: its own when the figures are split, else the scope's when it
 * names exactly one. The list's last means its N newest matches, not this scope's, so it is not
 * carried.
 */
export function requestsFilter(e: Endpoint, scopeServices: readonly string[] | undefined): { method: string; route: string; entryService: string | null } {
  const svc = e.service ?? (scopeServices?.length === 1 ? scopeServices[0]! : null);
  return { method: e.method, route: e.route, entryService: svc };
}

// ---- state ---------------------------------------------------------------------------------------

/** The scope the developer chose: what the controls and the address show, and what is fetched. */
export const scope = signal<LoadScope>(WHOLE_SCOPE);
/** The figures shown: the last that arrived, kept until the next arrive. Null until the first. */
export const figures = signal<StatsResponse | null>(null);
/** The endpoint table's sort, kept across refreshes and rescopes. */
export const sort = signal<Sort>(WORST_FIRST);
/** The Last N field as typed, and its inline message ("" while valid). */
export const lastDraft = signal("");
export const lastError = signal("");
/** What the address held that the scope ignored, in the address's own words: the notice's items. */
export const scopeIgnored = signal<readonly string[]>([]);
/** The view has read its address; until then it writes nothing to it. */
export const scopeRead = signal(false);
/**
 * Nothing is recorded: head counts no flow, or the whole buffer's figures shown hold none (until the
 * figures of a first flow arrive). The view then shows its empty state, never figures of zeros.
 */
export const nothingRecorded = computed(() => {
  const f = figures.value;
  return count.value === 0 || (f !== null && f.stats.total === 0 && !f.scope.services?.length && !f.scope.last);
});

/** The saved baselines, newest first, as GET /api/v1/baselines last listed them; null until read. */
export const baselines = signal<readonly BaselineInfo[] | null>(null);
/** Why the baselines could not be read, "" when they were. */
export const baselinesError = signal("");
/** The baseline the figures are compared with (in the address), null for none. */
export const selected = signal<string | null>(null);
/** The comparison with the selected baseline over the scope, kept until the next arrives; null for none yet. */
export const comparison = signal<CompareResponse | null>(null);
/** The comparison shown: the one of the baseline selected, never another's. */
export const shownComparison = computed(() => {
  const c = comparison.value;
  return c !== null && c.baseline.name === selected.value ? c : null;
});

export type LoadDeps = {
  fetchStats: (query: string, signal: AbortSignal) => Promise<StatsResponse>;
  fetchCompare: (name: string, query: string, signal: AbortSignal) => Promise<CompareResponse>;
  fetchBaselines: () => Promise<readonly BaselineInfo[]>;
  now: () => number;
  setTimer: (fn: () => void, ms: number) => unknown;
  clearTimer: (id: unknown) => void;
  isVisible: () => boolean;
};

/** baselinePath is a baseline's API path: its name percent-encoded as one segment. */
const baselinePath = (name: string): string => `/api/v1/baselines/${encodeURIComponent(name)}`;

const browserDeps = (): LoadDeps => ({
  fetchStats: (query, signal) => get(`/api/v1/stats${query === "" ? "" : `?${query}`}`, decodeStatsResponse, { signal }),
  fetchCompare: (name, query, signal) => get(`${baselinePath(name)}/compare${query === "" ? "" : `?${query}`}`, decodeCompareResponse, { signal }),
  fetchBaselines: async () => (await get("/api/v1/baselines", decodeBaselines)).baselines,
  now: () => performance.now(),
  setTimer: (fn, ms) => setTimeout(fn, ms),
  clearTimer: (id) => clearTimeout(id as ReturnType<typeof setTimeout>),
  isVisible: () => document.visibilityState === "visible",
});

/** The running view, while the load view is on screen: a rescope fetches through it, and the baselines are read through it. */
let running: { rescope: () => void; readBaselines: () => Promise<readonly BaselineInfo[] | null> } | null = null;

/**
 * startLoad keeps the figures of the chosen scope current while the load view is on screen, and
 * returns the function that stops it (aborting a fetch in flight).
 */
export function startLoad(overrides: Partial<LoadDeps> = {}): () => void {
  const deps = { ...browserDeps(), ...overrides };
  const st: RefreshState = { inFlight: false, lastStart: null, computeMs: 0, version: null };
  let abort: AbortController | null = null;
  let timer: unknown = null;
  let generation = 0;
  let stopped = false;

  const unschedule = () => {
    if (timer !== null) deps.clearTimer(timer);
    timer = null;
  };

  async function fetchNow(): Promise<void> {
    unschedule();
    abort?.abort();
    const gen = ++generation;
    if (!callsAllowed()) {
      // Owed: the next head from a core that answers fetches it.
      abort = null;
      st.inFlight = false;
      st.version = null;
      return;
    }
    const ctl = new AbortController();
    abort = ctl;
    const h = head.peek();
    st.inFlight = true;
    st.lastStart = deps.now();
    st.version = h ? dataVersion(h) : null;
    const sc = scope.peek();
    const sel = selected.peek();
    const known = services.peek();
    const { query, nothing } = scopeQuery(sc, known === null ? null : new Set(known));
    const timeout = deps.setTimer(() => ctl.abort(), STATS_TIMEOUT_MS);
    const current = () => gen === generation && !stopped;
    try {
      // Every chosen service has left the buffer: the scope holds no flow, and the API would refuse it.
      const r = nothing ? emptyFigures(sc) : await deps.fetchStats(query, ctl.signal);
      if (!current()) return;
      st.computeMs = r.compute_ms;
      figures.value = r;
      if (sel === null || nothing) {
        comparison.value = null;
        return;
      }
      try {
        const c = await deps.fetchCompare(sel, query, ctl.signal);
        if (current()) comparison.value = c;
      } catch (err) {
        if (!current()) return;
        // A baseline deleted or spoilt meanwhile ends the comparison; any other failure keeps the
        // comparison shown and is tried again after the interval.
        const status = err instanceof ApiError ? err.status : null;
        if (status === 404 || status === 422) {
          endComparison(sel);
          void listBaselines();
        } else st.version = null;
      }
    } catch (err) {
      if (!current()) return;
      // The figures shown stay, and the fetch is tried again after the refresh interval. A service
      // the buffer no longer holds is read again first, and left out of the next query.
      st.version = null;
      const param = err instanceof ApiError ? err.problem?.param : undefined;
      if (param === "service") void refreshServices();
    } finally {
      deps.clearTimer(timeout);
      if (gen === generation) {
        st.inFlight = false;
        abort = null;
        if (!stopped) consider();
      }
    }
  }

  // consider fetches now, or schedules the fetch, that a head past the figures owes.
  function consider(): void {
    const h = head.peek();
    if (stopped || h === null || timer !== null || !deps.isVisible() || !callsAllowed()) return;
    const wait = refreshDue(st, dataVersion(h), deps.now());
    if (wait === null) return;
    if (wait === 0) void fetchNow();
    else
      timer = deps.setTimer(() => {
        timer = null;
        consider();
      }, wait);
  }

  // Every read goes out (one asked for after a save must see it), and only the newest answer is
  // shown, so a slow older answer never replaces a newer list.
  let listSeq = 0;
  function listBaselines(): Promise<readonly BaselineInfo[] | null> {
    if (!callsAllowed()) return Promise.resolve(null);
    const n = ++listSeq;
    return deps.fetchBaselines().then(
      (list) => {
        if (stopped) return null;
        if (n === listSeq)
          batch(() => {
            baselines.value = list;
            baselinesError.value = "";
            // A baseline removed or spoilt outside the dashboard can no longer be compared with.
            const sel = selected.peek();
            if (sel !== null && !list.some((b) => b.name === sel && b.readable)) endComparison(sel);
          });
        return list;
      },
      (err: unknown) => {
        if (!stopped && n === listSeq) baselinesError.value = err instanceof Error ? err.message : String(err);
        return null;
      },
    );
  }

  running = { rescope: () => void fetchNow(), readBaselines: listBaselines };
  void listBaselines();
  // Once the address has given the scope, each head the poller brings (only while the page is
  // visible) may owe a refresh; the first is the figures' first fetch. Back from offline, the
  // figures and the baselines are read again.
  let epoch = reconnectEpoch.peek();
  const dispose = effect(() => {
    void head.value;
    if (reconnectEpoch.value !== epoch) {
      epoch = reconnectEpoch.peek();
      st.version = null;
      void listBaselines();
    }
    if (scopeRead.value) consider();
  });

  return () => {
    stopped = true;
    dispose();
    unschedule();
    abort?.abort();
    abort = null;
    running = null;
  };
}

/** The figures of a scope that holds no flow: what the API answers for a recorded service that served none. */
function emptyFigures(sc: LoadScope): StatsResponse {
  return {
    api_version: 1,
    scope: { ...(sc.services.length > 0 ? { services: [...sc.services] } : {}), ...(sc.last !== null ? { last: sc.last } : {}) },
    split_by_service: false,
    compute_ms: 0,
    stats: {
      total: 0,
      window_ms: 0,
      req_per_sec: 0,
      errors: 0,
      error_rate: 0,
      server_errors_5xx: 0,
      client_errors_4xx: 0,
      failed_jobs: 0,
      n_plus_one: 0,
      slow: 0,
      latency: { p50_ms: 0, p95_ms: 0, p99_ms: 0, max_ms: 0 },
      endpoints: [],
    },
    latency_histogram: { buckets: Array.from({ length: HISTOGRAM_BUCKETS }, () => 0), p95_bucket: 0 },
    max_request_ids: [],
  };
}

/** endComparison stops comparing with name, when it is the baseline selected. */
function endComparison(name: string): void {
  if (selected.peek() !== name) return;
  batch(() => {
    selected.value = null;
    comparison.value = null;
  });
}

/**
 * selectBaseline compares the figures with a baseline, or with none (Stop comparing): the address
 * follows, and the comparison is fetched at once with the figures.
 */
export function selectBaseline(name: string | null): void {
  if (selected.peek() === name) return;
  batch(() => {
    selected.value = name;
    comparison.value = null;
  });
  running?.rescope();
}

/** readBaselines reads the saved baselines again (the list, and the select's options), while the view is open. */
export function readBaselines(): Promise<readonly BaselineInfo[] | null> {
  return running?.readBaselines() ?? Promise.resolve(null);
}

/**
 * baselineScope is the scope a baseline covers, as the load view holds it, for "Use the baseline's
 * scope"; null when the buffer cannot hold it (a last N above its capacity).
 */
export function baselineScope(b: Pick<BaselineInfo, "scope">, cap: number): LoadScope | null {
  const last = b.scope?.last ?? null;
  if (last !== null && last > cap) return null;
  return { services: sortedServices(b.scope?.services ?? []), last };
}

/** sentence is a server's one-line reason as the page says it: a capital first letter and a full stop. */
export function sentence(text: string): string {
  const t = text.trim();
  return t === "" ? t : `${t[0]!.toUpperCase()}${t.slice(1)}${/[.!?]$/.test(t) ? "" : "."}`;
}

export type SaveResult = { ok: true; replaced: boolean } | { ok: false; conflict: true } | { ok: false; conflict: false; reason: string };

/**
 * saveBaseline saves the figures of the scope shown as a baseline (POST /api/v1/baselines, behind
 * the token and the JSON body of client.ts): 201 created, 200 replaced when replace is set, a
 * conflict when the name is taken, else the server's reason. On success the list is read again, and
 * a comparison with the baseline replaced is fetched again.
 */
export async function saveBaseline(name: string, replace: boolean): Promise<SaveResult> {
  const sc = scope.peek();
  const body = { name, ...(sc.services.length > 0 ? { services: [...sc.services] } : {}), ...(sc.last !== null ? { last: sc.last } : {}), ...(replace ? { replace } : {}) };
  try {
    await post("/api/v1/baselines", body, decodeSavedBaseline);
  } catch (err) {
    if (err instanceof ApiError && err.status === 409) return { ok: false, conflict: true };
    // A refusal (400) was made before anything was written.
    const reason = sentence(err instanceof Error ? err.message : String(err));
    return { ok: false, conflict: false, reason: err instanceof ApiError && err.status === 400 ? `${reason}${NOTHING_WRITTEN}` : reason };
  }
  await readBaselines();
  if (selected.peek() === name) running?.rescope();
  return { ok: true, replaced: replace };
}

export type DeleteResult = { ok: true } | { ok: false; reason: string };

/**
 * deleteBaseline removes a baseline the dashboard may write (DELETE /api/v1/baselines/{name}): 204,
 * or 404 when it is already gone (a retry after a lost answer), is done; the list is read again and
 * a comparison with it ends. Any other answer keeps it, with the server's reason.
 */
export async function deleteBaseline(name: string): Promise<DeleteResult> {
  try {
    await del(baselinePath(name));
  } catch (err) {
    if (!(err instanceof ApiError && err.status === 404)) return { ok: false, reason: sentence(err instanceof Error ? err.message : String(err)) };
  }
  if (selected.peek() === name) selectBaseline(null);
  await readBaselines();
  return { ok: true };
}

/** setScope makes a scope the one shown: the fields follow it, and its figures are fetched now. */
export function setScope(next: LoadScope): void {
  const prev = scope.peek();
  batch(() => {
    if (next.last !== prev.last) {
      const typed = checkScopeLast(lastDraft.peek(), capacity.peek());
      if (!typed.ok || typed.value !== next.last) lastDraft.value = next.last === null ? "" : String(next.last);
      lastError.value = "";
    }
    scope.value = next;
  });
  if (!sameScope(prev, next)) running?.rescope();
}

/** toggleService adds an entry service to the scope or takes it out. */
export function toggleService(name: string, on: boolean): void {
  const cur = scope.peek();
  setScope({ ...cur, services: sortedServices(on ? [...cur.services, name] : cur.services.filter((s) => s !== name)) });
}

let lastTimer: ReturnType<typeof setTimeout> | null = null;

/**
 * typeScopeLast is the Last N field: a valid N (or empty, the whole buffer) rescopes after the
 * debounce, or now; an invalid one is explained, marked and never fetched, and the figures stay.
 */
export function typeScopeLast(text: string, now = false): void {
  const c = checkScopeLast(text, capacity.peek());
  batch(() => {
    lastDraft.value = text;
    lastError.value = c.ok ? "" : c.message;
  });
  if (lastTimer !== null) clearTimeout(lastTimer);
  lastTimer = null;
  if (!c.ok) return;
  const apply = () => {
    lastTimer = null;
    setScope({ ...scope.peek(), last: c.value });
  };
  if (now) apply();
  else lastTimer = setTimeout(apply, TYPE_DEBOUNCE_MS);
}

let addressSeq = 0;

/** retried calls read until it answers or the address is read again (seq moved on); null then. */
async function retried<T>(seq: number, read: () => Promise<T | null>): Promise<T | null> {
  let v = await read();
  while (v === null && seq === addressSeq) {
    await new Promise((r) => setTimeout(r, 1000));
    v = await read();
  }
  return seq === addressSeq ? v : null;
}

/**
 * openScopeAddress reads the scope and the baseline compared with from the load view's address:
 * when the view opens, and when history brings another entry back. Service names are checked
 * against the buffer's services, read first when the address names any, and a baseline against the
 * baselines the core lists as readable; what cannot be used is named in the notice.
 */
export async function openScopeAddress(search: string): Promise<void> {
  const seq = ++addressSeq;
  let present = new Set(services.peek() ?? []);
  if (namesServices(search)) {
    const names = await retried(seq, refreshServices);
    if (names === null) return;
    present = new Set(names);
  }
  const d = decodeLoadAddress(search, { capacity: capacity.peek(), services: present });
  let chosen: string | null = null;
  const dropped = [...d.dropped];
  if (d.baseline !== null) {
    const list = await retried(seq, readBaselines);
    if (list === null) return;
    if (list.some((b) => b.name === d.baseline && b.readable)) chosen = d.baseline;
    else dropped.push(quote(BASELINE_PARAM, d.baseline));
  }
  const reread = scopeRead.peek() && selected.peek() !== chosen && sameScope(scope.peek(), d.scope);
  batch(() => {
    scopeIgnored.value = dropped;
    if (selected.peek() !== chosen) {
      selected.value = chosen;
      comparison.value = null;
    }
    setScope(d.scope);
    scopeRead.value = true;
  });
  // History brought back another baseline over the same scope: compare with it now.
  if (reread) running?.rescope();
}

/** leaveLoad forgets the address read, the figures and the comparison, so the next open reads its own and never shows another scope's. */
export function leaveLoad(): void {
  addressSeq++;
  if (lastTimer !== null) clearTimeout(lastTimer);
  lastTimer = null;
  batch(() => {
    scopeRead.value = false;
    figures.value = null;
    selected.value = null;
    comparison.value = null;
    baselines.value = null;
    baselinesError.value = "";
  });
}

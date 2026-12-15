// The live request list's state (REQ-010, REQ-012, NFR-014): the merged rows, the selection, where
// the list is scrolled, and what the polite live region says. The merge itself is the pure reducer
// in logic/listMerge.ts; this module feeds it the heads and deltas the poller fetches (listSync),
// fetches the first page and older pages, and announces arrivals at most once every 5 s.
//
// It also holds the list's filters (REQ-013, REQ-014, REQ-016, REQ-017): what the filter bar, the
// address and the keys set, read from the address when the list opens (logic/filtersUrl.ts), and
// the GET /api/v1/requests query they make. A change of filters fetches the new first page at once,
// without waiting for the next head; the rows shown stay until it arrives. The search, the slow
// threshold and Last N are applied 150 ms after the last keystroke, and an invalid threshold or N
// is never applied. While a filter is on, the tape draws the newest flows unfiltered, so ticks
// outside the filters fade.
//
// While the core does not answer, cannot read its store or is another build, the list fetches
// nothing (connection.ts callsAllowed): its rows stay, marked stale, and a filter changed meanwhile
// is queried once the core answers again. When the same build comes back (reconnectEpoch), the first
// page is fetched again (REQ-071 criterion 3). An empty buffer shows the onboarding (REQ-070), in its
// short form once the buffer has been cleared.

import { batch, computed, signal } from "@preact/signals";
import { ApiError, get, post, reasonOf } from "../api/client.ts";
import { decodeClearResult, decodeRequestPage, decodeServices, type Head, type Item, type ModelRequest, type RequestPage } from "../api/types.ts";
import { TAPE_FLOWS } from "../components/Tape.tsx";
import {
  apiQuery,
  checkLast,
  checkSlow,
  decodeAddress,
  DEFAULT_SLOW_MS,
  isFiltered,
  isText,
  LIMITS,
  namesFilters,
  namesServices,
  NO_FILTERS,
  restoredServices,
  type Filters,
} from "../logic/filtersUrl.ts";
import { arrivalSummary, plural } from "../logic/format.ts";
import {
  applyFirstPage,
  applyOlder,
  deltaSince,
  emptyList,
  MAX_ROWS,
  merge,
  newCount,
  olderToken,
  PAGE_ROWS,
  release,
  type ListState,
  type ListView,
} from "../logic/listMerge.ts";
import { callsAllowed, capacity, connection, coreBlocked, count, head, livePaused, reconnectEpoch, retryNow, setPaused, type HeadSync } from "./connection.ts";
import { readServices, saveServices } from "./prefs.ts";

export const list = signal<ListState>(emptyList());
/** The selected row's id, kept while the row moves, and while the detail is open. */
export const selectedId = signal<string | null>(null);
/** The list is scrolled to its top (VirtualRows reports it). */
export const atTop = signal(true);
/** The list view is on screen; otherwise a detail or the load view is. */
export const listOnScreen = signal(false);
/** The list's scroll position, kept while another view is open. */
export const savedScroll = { top: 0 };

/** Held requests that are new to the list: "4 new requests ↑", and "Resume live · 7 new". */
export const pendingNew = computed(() => newCount(list.value));
/** The newest rows hold everything on the page: no more to load below. */
export const canLoadOlder = computed(() => list.value.hasOlder);
export const atCap = computed(() => list.value.order.length >= MAX_ROWS);

/** The polite live region's latest message; seq changes even when the text repeats, so it is read again. */
export const liveMessage = signal<{ text: string; seq: number } | null>(null);

/** At most one arrival summary every 5 s (NFR-014). */
export const ANNOUNCE_EVERY_MS = 5000;

function view(): ListView {
  return { atTop: atTop.peek(), detailOpen: !listOnScreen.peek(), paused: livePaused.peek() };
}

/** announce says text in the list's polite live region. */
export function announce(text: string): void {
  liveMessage.value = { text, seq: (liveMessage.peek()?.seq ?? 0) + 1 };
}

// Arrivals are summed and announced as one summary, at most once every ANNOUNCE_EVERY_MS. While
// paused they are counted on the control instead.
const heard = { count: 0, errors: 0, lastAt: -Infinity, timer: null as ReturnType<typeof setTimeout> | null };

function announceArrivals(count: number, errors: number): void {
  heard.count += count;
  heard.errors += errors;
  if (heard.timer !== null) return;
  heard.timer = setTimeout(flushArrivals, Math.max(0, heard.lastAt + ANNOUNCE_EVERY_MS - Date.now()));
}

function flushArrivals(): void {
  heard.timer = null;
  if (heard.count === 0 || livePaused.peek()) {
    heard.count = heard.errors = 0;
    return;
  }
  announce(arrivalSummary(heard.count, heard.errors));
  heard.lastAt = Date.now();
  heard.count = heard.errors = 0;
}

function commit(next: ListState): void {
  // Last N: arrivals push the oldest of the N out of the list.
  if (lastN !== null && next.order.length > lastN) next = newest(next, lastN);
  if (next === list.peek()) return;
  list.value = next;
  if (next.arrived.count > 0 && !livePaused.peek()) announceArrivals(next.arrived.count, next.arrived.errors);
}

const pagePath = (s: ListState, extra: string) => `/api/v1/requests?${s.filters}limit=${PAGE_ROWS}${extra}`;

/** A page fetch gives up after this long, so a stuck request never holds up the head poller that awaits it. */
export const PAGE_TIMEOUT_MS = 5000;

const NO_ROWS: RequestPage = { api_version: 1, items: [], next_before: null };

/** loadFirstPage fetches the newest PAGE_ROWS rows when the list asks for them. A failure is retried on the next head. */
async function loadFirstPage(): Promise<void> {
  const s = list.peek();
  if (!s.needsFirstPage || holding || !callsAllowed()) return;
  if (matchesNothing(s)) {
    commit(applyFirstPage(s, NO_ROWS));
    return;
  }
  const page = await get(pagePath(s, ""), decodeRequestPage, { signal: AbortSignal.timeout(PAGE_TIMEOUT_MS) });
  const now = list.peek();
  if (now.generation !== s.generation || now.filters !== s.filters || !now.needsFirstPage) return;
  commit(applyFirstPage(now, page));
}

// A page or a delta refused for a service filter means a chosen service has left the buffer since
// the services were read: read them again, and the query leaves it out.
function pageFailed(err: unknown): void {
  const param = err instanceof ApiError ? err.problem?.param : undefined;
  if (param === "service" || param === "entry_service") void refreshServices();
}

/** A delta was owed for the head being merged (and so was fetched, unless it failed). */
let deltaOwed = false;
/** The reconnectEpoch the rows were last fetched for. */
let rowsEpoch = 0;
/** The count of the last head merged, null before the first. */
let lastCount: number | null = null;

/**
 * refetch has the rows come again from a fresh first page: the rows shown stay until it lands. An
 * empty list of an empty buffer has nothing to fetch.
 */
function refetch(s: ListState, h: Head): ListState {
  if (s.order.length === 0 && s.pending.length === 0 && h.count === 0) return s;
  return { ...s, pending: [], pendingGone: [], overflow: false, needsFirstPage: true, atHead: true, hasOlder: false, older: null, generation: s.generation + 1 };
}

/** The head poller's view of the list (connection.ts). */
export const listSync: HeadSync = {
  since(h: Head) {
    const s = list.peek();
    const since = holding || matchesNothing(s) ? null : deltaSince(s, h);
    deltaOwed = since !== null;
    return since;
  },
  filters: () => list.peek().filters,
  async apply(h: Head, delta: RequestPage | undefined) {
    const failed = deltaOwed && delta === undefined;
    deltaOwed = false;
    if (h.count === 0 && lastCount !== null && lastCount > 0) emptiedWhileOpen.value = true;
    lastCount = h.count;
    let next = merge(list.peek(), h, delta, view());
    // Back from offline: what changed meanwhile may be more than the head can describe.
    const epoch = reconnectEpoch.peek();
    if (epoch !== rowsEpoch) {
      rowsEpoch = epoch;
      next = refetch(next, h);
    }
    commit(next);
    await loadFirstPage().catch(pageFailed);
    if (tape.peek() !== null) await syncTape(h);
    keepServicesCurrent(h, failed);
  },
};

let loadingOlder = false;

/** loadOlder fetches the next page below the last row: scrolling near the end, or the "Load older" control. */
export async function loadOlder(): Promise<void> {
  const s = list.peek();
  const token = olderToken(s);
  if (loadingOlder || token === null || s.needsFirstPage || matchesNothing(s) || !callsAllowed()) return;
  loadingOlder = true;
  try {
    const page = await get(pagePath(s, `&before=${encodeURIComponent(token)}`), decodeRequestPage, { signal: AbortSignal.timeout(PAGE_TIMEOUT_MS) });
    const now = list.peek();
    if (now.generation === s.generation && now.filters === s.filters) commit(applyOlder(now, page));
  } catch (err) {
    // The control stays; the next attempt asks again.
    pageFailed(err);
  } finally {
    loadingOlder = false;
  }
}

/** showNew applies the held arrivals: the "N new requests" indicator. The view then scrolls to the top. */
export function showNew(): void {
  commit(release(list.peek(), head.peek()));
  void loadFirstPage().catch(() => undefined);
}

/** togglePause pauses live, or resumes it and applies what arrived meanwhile (REQ-010 criterion 5). */
export function togglePause(): void {
  if (livePaused.peek()) {
    batch(() => {
      setPaused(false);
      commit(release(list.peek(), head.peek()));
    });
    void loadFirstPage().catch(() => undefined);
    announce("Live resumed.");
  } else {
    setPaused(true);
    announce("Live paused. New requests are counted, not shown.");
  }
}

// ---- filters (REQ-013, REQ-014, REQ-016) ------------------------------------------------------------

/** The filters the list shows. */
export const filters = signal<Filters>(NO_FILTERS);
/** A filter, the search or an endpoint narrows the list. */
export const filtering = computed(() => isFiltered(filters.value));
/** What the filter bar's text fields hold while they are typed in. */
export const drafts = { q: signal(""), slow: signal(String(DEFAULT_SLOW_MS)), last: signal("") };
/** The inline message of an invalid threshold or Last N, "" while the field is valid (REQ-013 criterion 9). */
export const fieldErrors = { slow: signal(""), last: signal("") };
/** The Slow control's threshold: the last valid one, which Slow uses when it is turned on. */
export const slowThreshold = signal(DEFAULT_SLOW_MS);
/** The services the buffer holds, sorted by name (GET /api/v1/services); null until read. */
export const services = signal<readonly string[] | null>(null);
/** The services popover is open: its options are kept current while it is. */
export const servicesOpen = signal(false);
/** What the address held that the list ignored, in the address's own words: the notice's items. */
export const ignored = signal<readonly string[]>([]);
/** The list has read its address at least once; until then it writes nothing to the address. */
export const addressRead = signal(false);
/** The newest flows, unfiltered, while a filter is on: the tape draws them and fades those outside the filters. */
export const tape = signal<ListState | null>(null);
/** The detail on screen was opened from the list, so closing it goes back to the list's history entry. */
export const detailFromList = { value: false };
/** The buffer emptied while this page had it open: a clear, even one that moved no clear_epoch (a v0.2.1 CLI's). */
export const emptiedWhileOpen = signal(false);

/**
 * The list has no row because the buffer is empty: the onboarding stands in for it (REQ-070). Not
 * while the first rows load, nor when filters hide recorded requests (REQ-017). It stays while the
 * core does not answer, as all the page loaded before it stopped.
 */
export const showOnboarding = computed(() => {
  const s = list.value;
  const c = connection.value;
  if (s.order.length > 0 || s.needsFirstPage || c === "connecting" || c === "store-error") return false;
  return !(filtering.value && (count.value ?? 0) > 0);
});
/** The onboarding's short form: the buffer was cleared, by any client, so the tutorial is one click away (REQ-070 criterion 5). */
export const clearedBuffer = computed(() => list.value.clearEpoch > 0 || emptiedWhileOpen.value);

/** A text field's edit applies this long after the last keystroke (REQ-013 criterion 4). */
export const TYPE_DEBOUNCE_MS = 150;

// A filter naming a service the buffer no longer holds matches nothing, and the API refuses such
// a name, so the list's query then starts with NOTHING and is never sent. The chosen services stay
// chosen, and the list fills again once the service records a request.
const NOTHING = "!";
const matchesNothing = (s: ListState): boolean => s.filters.startsWith(NOTHING);

/** Last N of the active filters, which commit holds the rows to. */
let lastN: number | null = null;
/** The address is waiting for the services list before it can be read: the list fetches nothing meanwhile. */
let holding = false;

/** newest keeps the newest n rows of a state, and nothing below them. */
function newest(s: ListState, n: number): ListState {
  if (s.order.length <= n) return s;
  const order = s.order.slice(0, n);
  return { ...s, order, rows: new Map(order.map((id) => [id, s.rows.get(id)!])), hasOlder: false, older: null };
}

/**
 * requery makes the filters' query the list's: the rows shown stay until the new first page,
 * fetched now, replaces them. Before the list has a head, the first head fetches it.
 */
function requery(): void {
  const f = filters.peek();
  const known = services.peek();
  const { query, nothing } = apiQuery(f, known === null ? null : new Set(known));
  const q = nothing ? NOTHING + query : query;
  lastN = f.last;
  const s = list.peek();
  if (q === s.filters) return;
  // Turning a filter on: the rows shown until now are the newest flows, and become the tape's.
  if (q === "") tape.value = null;
  else if (s.filters === "" && tape.peek() === null) tape.value = newest(s, TAPE_FLOWS);
  commit({
    ...s,
    filters: q,
    pending: [],
    pendingGone: [],
    overflow: false,
    needsFirstPage: true,
    atHead: true,
    hasOlder: false,
    older: null,
    generation: s.generation + 1,
    fresh: s.fresh.size > 0 ? new Set() : s.fresh,
    arrived: { count: 0, errors: 0 },
  });
  if (s.dbId !== null) void loadFirstPage().catch(pageFailed);
}

/** setFilters applies filters; remember is false when they come from storage, which they then leave as it is. */
function setFilters(next: Filters, remember = true): void {
  const prev = filters.peek();
  if (remember && (next.services.length !== prev.services.length || next.services.some((s, i) => s !== prev.services[i]))) {
    saveServices(next.services);
  }
  batch(() => {
    filters.value = next;
    if (next.slow !== null) slowThreshold.value = next.slow;
    // A field shows a value set elsewhere (Clear filters, a key, the address), not one it was typed as.
    if (next.q !== drafts.q.peek()) drafts.q.value = next.q;
    if (next.slow !== prev.slow) {
      const typed = checkSlow(drafts.slow.peek());
      if (!typed.ok || typed.value !== slowThreshold.peek()) drafts.slow.value = String(slowThreshold.peek());
      fieldErrors.slow.value = "";
    }
    if (next.last !== prev.last) {
      const typed = checkLast(drafts.last.peek(), capacity.peek());
      if (!typed.ok || typed.value !== next.last) drafts.last.value = next.last === null ? "" : String(next.last);
      fieldErrors.last.value = "";
    }
  });
  requery();
}

// The text fields' valid edits waiting for TYPE_DEBOUNCE_MS without a keystroke: one query for all of them.
const typed = new Map<"q" | "slow" | "last", Partial<Filters>>();
let typeTimer: ReturnType<typeof setTimeout> | null = null;

function takeTyped(): Partial<Filters> {
  if (typeTimer !== null) clearTimeout(typeTimer);
  typeTimer = null;
  const patch = Object.assign({}, ...typed.values()) as Partial<Filters>;
  typed.clear();
  return patch;
}

function schedule(field: "q" | "slow" | "last", patch: Partial<Filters> | null, now: boolean): void {
  if (patch === null) typed.delete(field);
  else typed.set(field, patch);
  if (typeTimer !== null) clearTimeout(typeTimer);
  typeTimer = null;
  if (typed.size === 0) return;
  if (now) updateFilters({});
  else typeTimer = setTimeout(() => updateFilters({}), TYPE_DEBOUNCE_MS);
}

/** updateFilters changes some filters, together with any valid edit still waiting in a text field. */
export function updateFilters(patch: Partial<Filters>): void {
  setFilters({ ...filters.peek(), ...takeTyped(), ...patch });
}

/** typeSearch is the search box's text: a path substring or an id prefix, applied after the debounce, or now. */
export function typeSearch(text: string, now = false): void {
  drafts.q.value = text;
  schedule("q", isText(text, 0, LIMITS.search) ? { q: text } : null, now);
}

/** clearSearch empties the search box and runs the list at once (Esc in the box). */
export function clearSearch(): void {
  drafts.q.value = "";
  typed.delete("q");
  updateFilters({ q: "" });
}

/** typeSlow is the threshold field: a valid threshold turns Slow on at it; an invalid one is shown and never applied. */
export function typeSlow(text: string, now = false): void {
  const c = checkSlow(text);
  batch(() => {
    drafts.slow.value = text;
    fieldErrors.slow.value = c.ok ? "" : c.message;
  });
  schedule("slow", c.ok ? { slow: c.value } : null, now);
}

/** typeLast is the Last N field: empty is every match; an invalid N is shown and never applied. */
export function typeLast(text: string, now = false): void {
  const c = checkLast(text, capacity.peek());
  batch(() => {
    drafts.last.value = text;
    fieldErrors.last.value = c.ok ? "" : c.message;
  });
  schedule("last", c.ok ? { last: c.value } : null, now);
}

/** toggleSlow turns Slow off, or on at the threshold (the Slow checkbox and the s key). */
export function toggleSlow(): void {
  const pending = takeTyped();
  const f = { ...filters.peek(), ...pending };
  setFilters({ ...f, slow: filters.peek().slow === null ? (pending.slow ?? slowThreshold.peek()) : null });
}

/** clearFilters returns the unfiltered list in one action, and empties the fields' edits and messages. */
export function clearFilters(): void {
  takeTyped();
  batch(() => {
    drafts.q.value = "";
    drafts.last.value = "";
    drafts.slow.value = String(slowThreshold.peek());
    fieldErrors.slow.value = "";
    fieldErrors.last.value = "";
  });
  setFilters(NO_FILTERS);
}

// ---- Clear all ---------------------------------------------------------------------------------------

/** A clear is on its way: the control reads "Clearing…" and is disabled. */
export const clearing = signal(false);
/** Why the last clear did not happen, "" when it did or none was tried; the list stays as it was. */
export const clearError = signal("");
/** A clear gives up after this long, so the control never stays "Clearing…". */
export const CLEAR_TIMEOUT_MS = 5000;

/**
 * clearAll is Clear all and Shift C (REQ-050): one POST /api/v1/clear, with the per-process token,
 * which empties the whole buffer, every service's recordings, through the store.Clear the CLI, TUI
 * and MCP use, with no confirmation (D-11). Baselines are not touched: the server's clear never
 * reads snapshots/. On success it says how many requests went and polls the head at once, so the
 * cleared onboarding replaces the list within a second. A refused or failed clear changes nothing
 * and gives its reason inline. While the core is blocked, it says why and sends nothing.
 */
export async function clearAll(): Promise<void> {
  if (clearing.peek()) return;
  const blocked = coreBlocked.peek();
  if (blocked !== "") {
    announce(blocked);
    return;
  }
  const n = count.peek() ?? list.peek().order.length;
  batch(() => {
    clearing.value = true;
    clearError.value = "";
  });
  try {
    await post("/api/v1/clear", {}, decodeClearResult, { signal: AbortSignal.timeout(CLEAR_TIMEOUT_MS) });
    announce(`Cleared ${plural(n, "request")} from every service.`);
    retryNow();
  } catch (err) {
    clearError.value = `Not cleared: ${reasonOf(err)}.`;
  } finally {
    clearing.value = false;
  }
}

// ---- the address -----------------------------------------------------------------------------------

let opened = false;
let addressSeq = 0;

/**
 * openAddress reads the list's filters from its address's query: when the list first opens, and
 * when history brings back another address. What it cannot use is named in the notice. With no
 * filter parameter in the address when the page opens, the last service selection comes back from
 * this browser's storage, less any service the buffer no longer holds. Service names are checked
 * against the buffer's services, so the list waits for those before it fetches.
 */
export async function openAddress(search: string): Promise<void> {
  const seq = ++addressSeq;
  const first = !opened;
  opened = true;
  const remembered = first && !namesFilters(search) ? readServices() : [];
  let present = new Set(services.peek() ?? []);
  if (namesServices(search) || remembered.length > 0) {
    holding = true;
    const before = filters.peek();
    let names = await refreshServices();
    while (names === null && seq === addressSeq) {
      await new Promise((r) => setTimeout(r, 1000));
      names = await refreshServices();
    }
    if (seq !== addressSeq) return;
    holding = false;
    // Filters the developer set meanwhile are newer than the address.
    if (filters.peek() !== before) {
      addressRead.value = true;
      return;
    }
    present = new Set(names);
  }
  const d = decodeAddress(search, { capacity: capacity.peek(), services: present });
  const restored = remembered.length > 0 ? restoredServices(remembered, present) : [];
  holding = false;
  batch(() => {
    ignored.value = d.dropped;
    setFilters(restored.length > 0 ? { ...d.filters, services: restored } : d.filters, remembered.length === 0);
    addressRead.value = true;
  });
  // A first page held back while the services were read; before the first head, that head fetches it.
  if (list.peek().dbId !== null) void loadFirstPage().catch(pageFailed);
}

// ---- the services ----------------------------------------------------------------------------------

let servicesLoading: Promise<readonly string[] | null> | null = null;
let servicesAt = -Infinity;
let servicesHead = "";

/** refreshServices reads the buffer's services (one read at a time); null when it failed. */
export function refreshServices(): Promise<readonly string[] | null> {
  if (!callsAllowed()) return Promise.resolve(null);
  servicesLoading ??= get("/api/v1/services", decodeServices, { signal: AbortSignal.timeout(PAGE_TIMEOUT_MS) })
    .then((r) => {
      const names = r.services.map((s) => s.name);
      const known = services.peek();
      servicesAt = Date.now();
      if (known === null || names.length !== known.length || names.some((n, i) => n !== known[i])) services.value = names;
      requery();
      return names;
    })
    .catch(() => null)
    .finally(() => {
      servicesLoading = null;
    });
  return servicesLoading;
}

/** openServices marks the services popover open (and reads the services now) or closed. */
export function setServicesOpen(open: boolean): void {
  servicesOpen.value = open;
  if (open) void refreshServices();
}

/**
 * keepServicesCurrent reads the services again, at most once a second and only when the buffer
 * changed, while they are on screen (the popover is open) or while a chosen service is missing
 * from them, so new services appear and a service that records again is queried again.
 */
function keepServicesCurrent(h: Head, deltaFailed: boolean): void {
  const f = filters.peek();
  const chosen = f.entryService === null ? f.services : [...f.services, f.entryService];
  const known = services.peek();
  const missing = chosen.length > 0 && (known === null || deltaFailed || chosen.some((s) => !known.includes(s)));
  const key = `${h.db_id}.${h.clear_epoch}.${h.ingest_seq}.${h.count}`;
  if (!(servicesOpen.peek() || missing) || key === servicesHead || Date.now() - servicesAt < 1000) return;
  servicesHead = key;
  void refreshServices();
}

// ---- the tape while filtering --------------------------------------------------------------------

/** syncTape brings the tape's unfiltered flows up to a head, as listSync does the rows. */
async function syncTape(h: Head): Promise<void> {
  const signal = AbortSignal.timeout(PAGE_TIMEOUT_MS);
  let t = tape.peek()!;
  const since = deltaSince(t, h);
  let delta: RequestPage | undefined;
  if (since !== null) delta = await get(`/api/v1/requests?changed_since=${since}`, decodeRequestPage, { signal }).catch(() => undefined);
  t = merge(t, h, delta, { atTop: true, detailOpen: false, paused: livePaused.peek() });
  if (t.needsFirstPage) {
    const page = await get(`/api/v1/requests?limit=${TAPE_FLOWS}`, decodeRequestPage, { signal }).catch(() => null);
    if (page) t = applyFirstPage(t, page);
  }
  if (tape.peek() !== null) tape.value = newest(t, TAPE_FLOWS);
}

// below reports whether a sorts after b in the list's order (started_at desc, then id desc).
function below(a: ModelRequest, b: ModelRequest): boolean {
  return a.started_at < b.started_at || (a.started_at === b.started_at && a.id < b.id);
}

/**
 * matcher is whether a flow matches the filters the list shows: it is among the rows or the held
 * arrivals, or it sorts below the last row while more matches are still to load.
 */
export function matcher(s: ListState): (item: Item) => boolean {
  if (matchesNothing(s)) return () => false;
  const held = new Set(s.pending.map((p) => p.request.id));
  const lastId = s.order.at(-1);
  const last = lastId === undefined ? null : s.rows.get(lastId)!.request;
  return (it) => s.rows.has(it.request.id) || held.has(it.request.id) || (s.hasOlder && last !== null && below(it.request, last));
}

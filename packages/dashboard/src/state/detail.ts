// The open request's detail (REQ-020 to REQ-031, Technical Design §5.9): the request and its
// problems as GET /api/v1/requests/{id} answers them, kept current while the detail is open, with
// the waterfall's collapse sets, the selected span, the find and the service filter.
//
// Refresh (REQ-031): on each change of the head while the detail is open and the core answers
// (connection.ts callsAllowed), the detail is fetched again with If-None-Match: "u<updated_seq>".
// A 304 changes nothing. A 200 replaces the data and keeps everything the developer set (scroll,
// collapse, selection, find and filter live outside the data), and raises the "updated" marker,
// described from the counts that grew. Only one fetch is in flight; a head that moves meanwhile is
// fetched once it lands. When the same core answers again after it stopped (reconnectEpoch), the
// detail is fetched at once (REQ-071 criterion 3).
//
// Eviction (REQ-012 criterion 2): a 404 on a refetch, a change of clear_epoch, or a request that
// started before head.oldest_started_at (pruning keeps the newest by start; an empty buffer has no
// oldest) marks the detail evicted. Its content stays; the banner says so, and detailBlockedReason
// disables the actions that need the core's copy (REWYND-023's). An evicted request never comes
// back, so nothing is fetched for it again.
//
// For REWYND-022's sections and REWYND-023's actions: detail, find, serviceFilter, matches(),
// evicted, detailBlockedReason and registerSection(); the Logs section's level filter is
// hiddenLevels, which starts afresh with each request like the rest.

import { batch, computed, effect, signal } from "@preact/signals";
import { ApiError, getIfChanged, type Versioned } from "../api/client.ts";
import { decodeRequestDetail, type Head, type Problem, type RequestDetail } from "../api/types.ts";
import { plural } from "../logic/format.ts";
import { callsAllowed, coreBlocked, head, reconnectEpoch } from "./connection.ts";

/** The reason a server action gives once the open request has left the buffer. */
export const EVICTED_REASON = "This request was evicted from the buffer";
/** How long the "updated" marker stays when the page is not scrolled to its top. */
export const UPDATED_MS = 10_000;
/** The find applies this long after the last keystroke. */
export const FIND_DEBOUNCE_MS = 120;
export const FIND_MAX = 200;
/** A detail fetch gives up after this long; the next head asks again. */
export const DETAIL_TIMEOUT_MS = 5000;

/** loading: the first answer is awaited; ready: shown; missing: no request has this id (or the prefix is ambiguous). */
export type DetailStatus = "idle" | "loading" | "ready" | "missing";

/** The id the address names, as typed. */
export const detailId = signal<string | null>(null);
export const status = signal<DetailStatus>("idle");
/** The request and its problems, exactly as the API answered them (problems null decoded as []). */
export const detail = signal<RequestDetail | null>(null);
/** The 404 or 409 Problem of a detail that could not be opened (REWYND-023's deep-link page reads it). */
export const missing = signal<Problem | null>(null);
/** The open request has left the buffer: pruned, or cleared. */
export const evicted = signal(false);
/** Why an action that needs the core's copy of this request cannot run: evicted, else the core's state; null when it can. */
export const detailBlockedReason = computed<string | null>(() => (evicted.value ? EVICTED_REASON : coreBlocked.value || null));
/** The "updated" marker: what a later batch added. */
export const updated = signal<{ text: string; seq: number } | null>(null);

/** The find term applied (debounced), as typed: case-insensitive, "" for none. */
export const find = signal("");
/** What the find field holds while it is typed in. */
export const findDraft = signal("");
/** The one service the detail is narrowed to, or null for all. */
export const serviceFilter = signal<string | null>(null);
/** Span ids whose subtrees are collapsed; everything is open by default. Kept across refreshes. */
export const collapsed = signal<ReadonlySet<string>>(new Set());
/** Group keys that are open; groups are closed by default. Kept across refreshes. */
export const openGroups = signal<ReadonlySet<string>>(new Set());
/** The span whose attributes are open. */
export const selectedSpan = signal<string | null>(null);
/** The row or element that Show evidence highlights for 2 s. */
export const flashKey = signal<string | null>(null);
/** The log levels the Logs section's level filter hides; every level shows by default. */
export const hiddenLevels = signal<ReadonlySet<string>>(new Set());

/**
 * matches is how a section's item meets the detail's find and service filter (REQ-028, REQ-030):
 * found when its text holds the find term (case-insensitive) or there is none, so a section hides
 * an item that is not found; inService when it ran in the chosen service or none is chosen, so a
 * section dims an item that is not. Reads the signals, so a view that calls it follows them.
 */
export function matches(text: string, service?: string): { found: boolean; inService: boolean } {
  const term = find.value.toLowerCase();
  const svc = serviceFilter.value;
  return { found: term === "" || text.toLowerCase().includes(term), inService: svc === null || service === svc };
}

const registered = new Map<string, HTMLElement>();
/** Goes up when a section registers or drops an element, so evidence controls look again. */
export const sectionsVersion = signal(0);

/**
 * registerSection makes an element of a section a target for Show evidence and the index, under
 * an id: "exception:<exception id>" for an exception's entry (REWYND-022), or a section's own id.
 * It returns the function that drops it.
 */
export function registerSection(id: string, el: HTMLElement): () => void {
  registered.set(id, el);
  sectionsVersion.value++;
  return () => {
    if (registered.get(id) === el) {
      registered.delete(id);
      sectionsVersion.value++;
    }
  };
}

/** sectionElement is the element registered under id, if any. */
export function sectionElement(id: string): HTMLElement | null {
  return registered.get(id) ?? null;
}

/**
 * describeUpdate says what a newer answer added, from the counts that grew: "Updated · 1 new log",
 * "Updated · 2 new spans · 1 new exception", or "Updated" when only values changed.
 */
export function describeUpdate(prev: RequestDetail, next: RequestDetail): string {
  const grew = (a: number, b: number) => Math.max(0, b - a);
  const parts = [
    [grew(prev.request.spans?.length ?? 0, next.request.spans?.length ?? 0), "span"],
    [grew(prev.request.counts.logs, next.request.counts.logs), "log"],
    [grew(prev.request.counts.exceptions, next.request.counts.exceptions), "exception"],
  ] as const;
  const said = parts.filter(([n]) => n > 0).map(([n, what]) => plural(n, `new ${what}`, `new ${what}s`));
  return ["Updated", ...said].join(" · ");
}

/** evictedBy reports whether a head shows the open request gone: the buffer cleared, emptied, or pruned past it. */
export function evictedBy(h: Head, d: RequestDetail, clearEpoch: number | null): boolean {
  if (clearEpoch !== null && h.clear_epoch !== clearEpoch) return true;
  if (h.count === 0 || h.oldest_started_at === null) return true;
  return d.request.started_at < h.oldest_started_at;
}

/** What the detail asks the core: GET path, with If-None-Match etag when it holds a version. */
export type DetailDeps = {
  fetch: (path: string, etag: string | null, signal: AbortSignal) => Promise<Versioned<RequestDetail>>;
  setTimer: (fn: () => void, ms: number) => unknown;
  clearTimer: (id: unknown) => void;
};

const browserDeps = (): DetailDeps => ({
  fetch: (path, etag, signal) => getIfChanged(path, decodeRequestDetail, etag, { signal }),
  setTimer: (fn, ms) => setTimeout(fn, ms),
  clearTimer: (id) => clearTimeout(id as ReturnType<typeof setTimeout>),
});

/** An id the API takes: 4 to 32 lower-case hex characters (NFR-009). */
export const ID_PATTERN = /^[0-9a-f]{4,32}$/;

let stop: (() => void) | null = null;
let updatedSeq = 0;
let findTimer: unknown = null;
let deps: DetailDeps = browserDeps();

/**
 * openDetail opens the detail of the request an id names (a full id or a prefix), and keeps it
 * current until closeDetail or another openDetail. Everything the developer set on the previous
 * request (collapse, selection, find, filter) starts afresh.
 */
export function openDetail(id: string, overrides: Partial<DetailDeps> = {}): void {
  // The same request under another name (the address shortened to its short id) stays open as it is.
  const shown = detail.peek();
  if (stop && (detailId.peek() === id || (shown !== null && (shown.short_id === id || shown.request.id === id)))) {
    detailId.value = id;
    return;
  }
  closeDetail();
  deps = { ...browserDeps(), ...overrides };
  const d = deps;
  batch(() => {
    detailId.value = id;
    status.value = "loading";
  });

  const wanted = id.toLowerCase();
  if (!ID_PATTERN.test(wanted)) {
    batch(() => {
      status.value = "missing";
      missing.value = null;
    });
    return;
  }

  let disposed = false;
  let etag: string | null = null;
  let fullId: string | null = null;
  let clearEpoch: number | null = null;
  let inFlight: AbortController | null = null;
  let timeout: unknown = null;
  let owed = false;
  let seen = "";
  let epoch = reconnectEpoch.peek();
  let updatedTimer: unknown = null;

  const evict = () => {
    evicted.value = true;
    inFlight?.abort();
  };

  async function load(): Promise<void> {
    if (disposed || evicted.peek() || status.peek() === "missing") return;
    if (!callsAllowed()) {
      owed = true; // asked again once the core answers
      return;
    }
    if (inFlight) {
      owed = true;
      return;
    }
    owed = false;
    const abort = new AbortController();
    inFlight = abort;
    timeout = d.setTimer(() => abort.abort(), DETAIL_TIMEOUT_MS);
    try {
      const res = await d.fetch(`/api/v1/requests/${fullId ?? wanted}`, etag, abort.signal);
      if (disposed || evicted.peek()) return;
      if (!res.notModified) merged(res.value, res.etag);
    } catch (err) {
      if (disposed) return;
      const gone = err instanceof ApiError && (err.status === 404 || err.status === 409 || err.status === 400);
      if (gone && detail.peek() === null) {
        batch(() => {
          missing.value = err.problem;
          status.value = "missing";
        });
      } else if (err instanceof ApiError && err.status === 404) {
        evict();
      }
      // Anything else (the network, a timeout, a 503) leaves the detail as it is: the next head asks again.
    } finally {
      d.clearTimer(timeout);
      if (inFlight === abort) inFlight = null;
    }
    if (owed && !disposed) void load();
  }

  function merged(value: RequestDetail, version: string | null): void {
    const prev = detail.peek();
    etag = version ?? `"u${value.updated_seq}"`;
    fullId = value.request.id;
    batch(() => {
      detail.value = value;
      if (prev === null) {
        status.value = "ready";
        clearEpoch = head.peek()?.clear_epoch ?? null;
      } else if (value.updated_seq !== prev.updated_seq) {
        updated.value = { text: describeUpdate(prev, value), seq: ++updatedSeq };
        if (updatedTimer !== null) d.clearTimer(updatedTimer);
        updatedTimer = d.setTimer(() => {
          updatedTimer = null;
          updated.value = null;
        }, UPDATED_MS);
      }
    });
  }

  const headKey = (h: Head) => `${h.db_id}.${h.ingest_seq}.${h.clear_epoch}.${h.count}.${h.oldest_started_at}`;
  // The head known now is the one the first fetch answers for.
  seen = head.peek() === null ? "" : headKey(head.peek()!);
  const unwatch = effect(() => {
    const h = head.value;
    const ep = reconnectEpoch.value;
    if (disposed || h === null) return;
    const data = detail.peek();
    if (data && !evicted.peek()) {
      if (clearEpoch === null) clearEpoch = h.clear_epoch;
      if (evictedBy(h, data, clearEpoch)) {
        evict();
        return;
      }
    }
    const key = headKey(h);
    if (ep !== epoch) {
      epoch = ep;
      seen = key;
      void load(); // back from offline: at once
    } else if (key !== seen) {
      seen = key;
      if (data || status.peek() === "loading") void load();
    } else if (owed) {
      void load(); // a fetch held back while the core did not answer
    }
  });

  void load();

  stop = () => {
    disposed = true;
    unwatch();
    inFlight?.abort();
    d.clearTimer(timeout);
    if (updatedTimer !== null) d.clearTimer(updatedTimer);
  };
}

/** closeDetail stops keeping the detail current and lets its data go (the page holds one detail at most). */
export function closeDetail(): void {
  stop?.();
  stop = null;
  if (findTimer !== null) deps.clearTimer(findTimer);
  findTimer = null;
  batch(() => {
    detailId.value = null;
    status.value = "idle";
    detail.value = null;
    missing.value = null;
    evicted.value = false;
    updated.value = null;
    find.value = "";
    findDraft.value = "";
    serviceFilter.value = null;
    collapsed.value = new Set();
    openGroups.value = new Set();
    selectedSpan.value = null;
    flashKey.value = null;
    hiddenLevels.value = new Set();
  });
}

/** clearUpdated takes the "updated" marker away: the developer scrolled back to the top. */
export function clearUpdated(): void {
  if (updated.peek() !== null) updated.value = null;
}

/** typeFind is the find field's text, applied FIND_DEBOUNCE_MS after the last keystroke (at most FIND_MAX characters). */
export function typeFind(text: string): void {
  const t = text.slice(0, FIND_MAX);
  findDraft.value = t;
  if (findTimer !== null) deps.clearTimer(findTimer);
  findTimer = deps.setTimer(() => {
    findTimer = null;
    find.value = t;
  }, FIND_DEBOUNCE_MS);
}

/** clearFind empties the find at once (Esc in the field); the collapse sets were never touched, so they come back as they were. */
export function clearFind(): void {
  if (findTimer !== null) deps.clearTimer(findTimer);
  findTimer = null;
  batch(() => {
    findDraft.value = "";
    find.value = "";
  });
}

const toggled = (set: ReadonlySet<string>, key: string, on: boolean): ReadonlySet<string> => {
  if (set.has(key) === on) return set;
  const next = new Set(set);
  if (on) next.add(key);
  else next.delete(key);
  return next;
};

/** setCollapsed collapses or opens a span's subtree. */
export function setCollapsed(spanId: string, closed: boolean): void {
  collapsed.value = toggled(collapsed.peek(), spanId, closed);
}

/** setGroupOpen opens or closes a group. */
export function setGroupOpen(key: string, open: boolean): void {
  openGroups.value = toggled(openGroups.peek(), key, open);
}

/** collapseAll collapses every subtree (only the top level stays) and closes every group. */
export function collapseAll(parents: Iterable<string>): void {
  batch(() => {
    collapsed.value = new Set(parents);
    openGroups.value = new Set();
  });
}

/** expandAll opens every subtree; groups stay grouped (REQ-021 criterion 5, the prototype's det-expand-all). */
export function expandAll(): void {
  collapsed.value = new Set();
}

/** showLevel shows or hides a log level in the Logs section. */
export function showLevel(level: string, shown: boolean): void {
  hiddenLevels.value = toggled(hiddenLevels.peek(), level, !shown);
}

/** selectSpan opens a span's attributes, or closes them (null). */
export function selectSpan(spanId: string | null): void {
  selectedSpan.value = spanId;
}

/** escapeDetail is Esc's first job in a detail: it closes the attributes, and reports whether it did (else Esc closes the detail). */
export function escapeDetail(): boolean {
  if (selectedSpan.peek() === null) return false;
  selectedSpan.value = null;
  return true;
}

/** flash highlights a row or element for 2 s (Show evidence). */
export function flash(key: string): void {
  flashKey.value = key;
  setTimeout(() => {
    if (flashKey.peek() === key) flashKey.value = null;
  }, 2000);
}

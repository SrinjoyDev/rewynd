// The live list's merge (Technical Design §5.9, steps 1–4; REQ-010, REQ-012, NFR-010): a pure
// reducer from the list state, a head and the delta fetched for it to the next list state. It never
// fetches; list.ts and connection.ts do, and unit tests drive it with goldens-shaped data.
//
//   1. A changed clear_epoch or db_id, an ingest_seq that went back, or a count of 0 under a
//      non-empty list resets it; the caller then fetches the first page.
//   2. A delta (changed_since=lastSeq) updates known rows in place, inserts new ones in
//      (started_at desc, id desc) order, and removes unmatched_ids. New ones are held in pending
//      instead while the list is not live: scrolled away from the top, another view or a detail
//      open, live paused, or not at the newest rows. While paused nothing moves at all: changes and
//      removals are held too. A delta that says reset resets.
//   3. Rows that started before head.oldest_started_at have been pruned, and leave. That also
//      catches a clear made by a v0.2.1 CLI, which does not move clear_epoch.
//   4. lastSeq becomes head.ingest_seq once the delta for it is merged.
//
// The page holds at most MAX_ROWS rows. Arrivals at the top push the oldest out and the list ends
// with "load older"; loading older pages at the cap slides the window down, away from the newest.
// Every function returns the state it was given when nothing changed, so a quiet head tick
// re-renders nothing.

import type { Head, Item, ModelRequest, RequestPage } from "../api/types.ts";
import { isError } from "./format.ts";

/** The most rows the page holds (NFR-010: never the whole buffer). */
export const MAX_ROWS = 5000;
/** The first paint's page, and each further page. */
export const PAGE_ROWS = 200;

export type ListView = {
  /** The list is scrolled to its top. */
  atTop: boolean;
  /** Another request's detail, or another view, is open instead of the list. */
  detailOpen: boolean;
  /** Live is paused. */
  paused: boolean;
};

export type ListState = {
  /** Rows by request id. */
  rows: ReadonlyMap<string, Item>;
  /** The row ids, newest first: started_at desc, then id desc. */
  order: readonly string[];
  /** The ingest_seq the list has merged up to. */
  lastSeq: number;
  clearEpoch: number;
  dbId: string | null;
  /** The active filters as a query string, "" for none (REWYND-019 sets them). */
  filters: string;
  /** Held arrivals, and while paused held changes, newest first, one per id. */
  pending: readonly Item[];
  /** Ids to remove when pending is released: removals held while paused. */
  pendingGone: readonly string[];
  /** Pending outgrew MAX_ROWS: releasing it reloads the first page. */
  overflow: boolean;
  /** The rows to show must come from a fresh first page; the ones held stay until it arrives. */
  needsFirstPage: boolean;
  /** The rows start at the newest match. */
  atHead: boolean;
  /** More rows match below the last one. */
  hasOlder: boolean;
  /** The server's next_before, while the last row is still the one it was issued after. */
  older: { token: string; after: string } | null;
  /** Bumped when the rows are replaced, so a page fetched for older rows can tell it is stale. */
  generation: number;
  /** Ids that arrived in the latest merge (drawn as new). */
  fresh: ReadonlySet<string>;
  /** New arrivals in the latest merge, shown or held, and how many are errors. */
  arrived: { count: number; errors: number };
};

const NONE: ReadonlySet<string> = new Set();
const NO_ARRIVALS = { count: 0, errors: 0 };

export function emptyList(filters = ""): ListState {
  return {
    rows: new Map(),
    order: [],
    lastSeq: 0,
    clearEpoch: 0,
    dbId: null,
    filters,
    pending: [],
    pendingGone: [],
    overflow: false,
    needsFirstPage: true,
    atHead: true,
    hasOlder: false,
    older: null,
    generation: 0,
    fresh: NONE,
    arrived: NO_ARRIVALS,
  };
}

/** needsReset is step 1: the rows the list holds no longer belong to the buffer head describes. */
export function needsReset(s: ListState, head: Head): boolean {
  return (
    s.dbId !== head.db_id ||
    s.clearEpoch !== head.clear_epoch ||
    head.ingest_seq < s.lastSeq ||
    (head.count === 0 && (s.order.length > 0 || s.pending.length > 0))
  );
}

/** deltaSince is the changed_since a head owes the list, or null when it owes none or must reset first. */
export function deltaSince(s: ListState, head: Head): number | null {
  if (needsReset(s, head) || s.needsFirstPage || head.ingest_seq <= s.lastSeq) return null;
  return s.lastSeq;
}

/** live reports whether new arrivals may enter the rows now rather than wait in pending. */
export function isLive(s: ListState, v: ListView): boolean {
  return v.atTop && !v.detailOpen && !v.paused && s.atHead && !s.overflow;
}

function resetFor(s: ListState, head: Head): ListState {
  return {
    ...emptyList(s.filters),
    lastSeq: head.ingest_seq,
    clearEpoch: head.clear_epoch,
    dbId: head.db_id,
    needsFirstPage: head.count > 0,
    generation: s.generation + 1,
  };
}

// a sorts before b: started_at desc, then id desc (the API's keyset order).
function before(a: ModelRequest, b: ModelRequest): boolean {
  return a.started_at > b.started_at || (a.started_at === b.started_at && a.id > b.id);
}

/**
 * Draft is a copy-on-write working copy of a state: each collection is copied the first time it
 * changes, and done() returns the base itself when nothing did.
 */
class Draft {
  private rowsCopy: Map<string, Item> | null = null;
  private orderCopy: string[] | null = null;
  private pendingCopy: Item[] | null = null;
  private goneCopy: string[] | null = null;
  private patch: Partial<ListState> = {};
  private freshIds: Set<string> | null = null;
  private count = 0;
  private errors = 0;

  constructor(readonly base: ListState) {}

  get rows(): ReadonlyMap<string, Item> {
    return this.rowsCopy ?? this.base.rows;
  }
  get order(): readonly string[] {
    return this.orderCopy ?? this.base.order;
  }
  get pending(): readonly Item[] {
    return this.pendingCopy ?? this.base.pending;
  }
  get pendingGone(): readonly string[] {
    return this.goneCopy ?? this.base.pendingGone;
  }
  get<K extends keyof ListState>(k: K): ListState[K] {
    return (k in this.patch ? this.patch[k] : this.base[k]) as ListState[K];
  }
  set<K extends keyof ListState>(k: K, v: ListState[K]): void {
    if (this.get(k) !== v) this.patch[k] = v;
  }

  private mrows(): Map<string, Item> {
    return (this.rowsCopy ??= new Map(this.base.rows));
  }
  private morder(): string[] {
    return (this.orderCopy ??= this.base.order.slice());
  }
  private mpending(): Item[] {
    return (this.pendingCopy ??= this.base.pending.slice());
  }
  private mgone(): string[] {
    return (this.goneCopy ??= this.base.pendingGone.slice());
  }

  arrival(r: ModelRequest): void {
    this.count++;
    if (isError(r)) this.errors++;
  }

  /** position is where r sorts in order. */
  private position(r: ModelRequest): number {
    const order = this.order;
    let lo = 0;
    let hi = order.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (before(this.rows.get(order[mid]!)!.request, r)) lo = mid + 1;
      else hi = mid;
    }
    return lo;
  }

  /** outside reports whether r sorts below the last row while older rows are not loaded: it belongs to a later page. */
  private outside(r: ModelRequest): boolean {
    const last = this.order.at(-1);
    return this.get("hasOlder") && last !== undefined && before(this.rows.get(last)!.request, r) === true && !this.rows.has(r.id);
  }

  /** put inserts a new row, or replaces a known one and moves it when its start changed (an earlier root replaced it). */
  put(item: Item, fresh: boolean): void {
    const r = item.request;
    const old = this.rows.get(r.id);
    if (old === item) return;
    if (old && old.request.started_at === r.started_at) {
      this.mrows().set(r.id, item);
      return;
    }
    if (old) this.remove(r.id);
    if (this.outside(r)) return;
    const at = this.position(r);
    this.mrows().set(r.id, item);
    this.morder().splice(at, 0, r.id);
    if (fresh) (this.freshIds ??= new Set()).add(r.id);
  }

  remove(id: string): boolean {
    if (!this.rows.has(id)) return false;
    this.mrows().delete(id);
    const order = this.morder();
    order.splice(order.indexOf(id), 1);
    return true;
  }

  /** hold puts item in pending, replacing an earlier version, newest first. */
  hold(item: Item): void {
    const id = item.request.id;
    const pending = this.mpending();
    const i = pending.findIndex((p) => p.request.id === id);
    if (i >= 0) pending.splice(i, 1);
    let at = 0;
    while (at < pending.length && before(pending[at]!.request, item.request)) at++;
    pending.splice(at, 0, item);
    if (pending.length > MAX_ROWS) {
      pending.length = MAX_ROWS;
      this.set("overflow", true);
    }
    if (this.pendingGone.includes(id)) this.mgone().splice(this.mgone().indexOf(id), 1);
  }

  /** unhold drops id from pending; a shown row is marked to go when pending is released. */
  unhold(id: string, shown: boolean): void {
    const i = this.pending.findIndex((p) => p.request.id === id);
    if (i >= 0) this.mpending().splice(i, 1);
    if (shown && !this.pendingGone.includes(id)) this.mgone().push(id);
  }

  isPending(id: string): boolean {
    return this.pending.some((p) => p.request.id === id);
  }

  /** release applies what pending holds, or asks for the first page when it cannot be applied in place. */
  release(): void {
    if (this.pending.length === 0 && this.pendingGone.length === 0) return;
    if (this.get("overflow") || !this.get("atHead")) {
      this.set("needsFirstPage", true);
    } else {
      for (const id of this.pendingGone) this.remove(id);
      for (const item of this.pending) this.put(item, !this.rows.has(item.request.id));
    }
    this.pendingCopy = [];
    this.goneCopy = [];
    this.set("overflow", false);
  }

  /** evict is step 3: rows (or, with pendingOnly, held arrivals) that started before the oldest buffered request were pruned. */
  evict(oldest: number | null, pendingOnly: boolean): void {
    if (oldest === null) return;
    if (this.pending.some((p) => p.request.started_at < oldest)) {
      this.pendingCopy = this.pending.filter((p) => p.request.started_at >= oldest);
    }
    if (pendingOnly) return;
    const order = this.order;
    let keep = order.length;
    while (keep > 0 && this.rows.get(order[keep - 1]!)!.request.started_at < oldest) keep--;
    if (keep === order.length) return;
    const rows = this.mrows();
    for (const id of order.slice(keep)) rows.delete(id);
    this.morder().length = keep;
    // Everything older than the oldest buffered request is gone, so nothing is left below.
    this.set("hasOlder", false);
    this.set("older", null);
  }

  /** cap keeps the newest MAX_ROWS rows; the rest can be loaded again with "load older". */
  cap(): void {
    if (this.order.length <= MAX_ROWS) return;
    const rows = this.mrows();
    for (const id of this.order.slice(MAX_ROWS)) rows.delete(id);
    this.morder().length = MAX_ROWS;
    this.set("hasOlder", true);
  }

  done(): ListState {
    const fresh = this.freshIds ?? NONE;
    const arrived = this.count > 0 ? { count: this.count, errors: this.errors } : NO_ARRIVALS;
    if (this.base.fresh.size > 0 || fresh.size > 0) this.patch.fresh = fresh;
    if (this.base.arrived !== arrived) this.patch.arrived = arrived;
    const changed = this.rowsCopy || this.orderCopy || this.pendingCopy || this.goneCopy || Object.keys(this.patch).length > 0;
    if (!changed) return this.base;
    return {
      ...this.base,
      ...this.patch,
      rows: this.rows,
      order: this.order,
      pending: this.pending,
      pendingGone: this.pendingGone,
    };
  }
}

/**
 * merge applies one head tick, and the delta fetched for it when one was owed (deltaSince). It is
 * the interface of the list merge: pure, and it returns s itself when nothing changed.
 */
export function merge(s: ListState, head: Head, delta: RequestPage | undefined, view: ListView): ListState {
  if (needsReset(s, head)) return resetFor(s, head);
  if (delta?.reset) {
    // More rows changed than a delta carries: the rows shown are still this buffer's, so they stay
    // until the first page replaces them.
    return { ...s, pending: [], pendingGone: [], overflow: false, needsFirstPage: true, lastSeq: head.ingest_seq, fresh: NONE, arrived: NO_ARRIVALS };
  }
  const d = new Draft(s);
  if (delta) {
    const live = isLive(s, view);
    for (const item of delta.items) {
      const id = item.request.id;
      if (view.paused) {
        if (!d.rows.has(id) && !d.isPending(id)) d.arrival(item.request);
        d.hold(item);
      } else if (d.rows.has(id)) {
        d.put(item, false);
      } else if (d.isPending(id)) {
        d.hold(item);
      } else {
        d.arrival(item.request);
        if (live) d.put(item, true);
        else d.hold(item);
      }
    }
    for (const id of delta.unmatched_ids ?? []) {
      if (view.paused) d.unhold(id, d.rows.has(id));
      else {
        d.unhold(id, false);
        d.remove(id);
      }
    }
    d.set("lastSeq", Math.max(s.lastSeq, head.ingest_seq));
  }
  // Without the delta it owes, lastSeq stays where it is, so the next tick asks again.
  if (isLive(s, view)) d.release();
  d.evict(head.oldest_started_at, view.paused);
  d.cap();
  return d.done();
}

/** release applies the held arrivals and changes now: the new-requests indicator, or resuming live. */
export function release(s: ListState, head: Head | null): ListState {
  if (head && needsReset(s, head)) return resetFor(s, head);
  const d = new Draft(s);
  d.release();
  if (head) d.evict(head.oldest_started_at, false);
  d.cap();
  return d.done();
}

/** applyFirstPage replaces the rows with the first page (fetched after the head that asked for it). */
export function applyFirstPage(s: ListState, page: RequestPage): ListState {
  const rows = new Map<string, Item>();
  const order: string[] = [];
  for (const item of page.items) {
    if (rows.has(item.request.id)) continue;
    rows.set(item.request.id, item);
    order.push(item.request.id);
  }
  const last = order.at(-1);
  return {
    ...s,
    rows,
    order,
    pending: [],
    pendingGone: [],
    overflow: false,
    needsFirstPage: false,
    atHead: true,
    hasOlder: page.next_before !== null,
    older: page.next_before !== null && last !== undefined ? { token: page.next_before, after: last } : null,
    generation: s.generation + 1,
    fresh: NONE,
    arrived: NO_ARRIVALS,
  };
}

/**
 * applyOlder appends the page fetched with olderToken below the last row. At MAX_ROWS the newest
 * rows make room, and the list is no longer at the newest: new arrivals then wait in pending, and
 * releasing them reloads the first page.
 */
export function applyOlder(s: ListState, page: RequestPage): ListState {
  const d = new Draft(s);
  for (const item of page.items) {
    if (d.rows.has(item.request.id)) d.put(item, false);
  }
  const rows = new Map(d.rows);
  const order = d.order.slice();
  for (const item of page.items) {
    if (rows.has(item.request.id)) continue;
    rows.set(item.request.id, item);
    order.push(item.request.id);
  }
  let atHead = s.atHead;
  if (order.length > MAX_ROWS) {
    for (const id of order.splice(0, order.length - MAX_ROWS)) rows.delete(id);
    atHead = false;
  }
  const last = order.at(-1);
  return {
    ...d.done(),
    rows,
    order,
    atHead,
    hasOlder: page.next_before !== null,
    older: page.next_before !== null && last !== undefined ? { token: page.next_before, after: last } : null,
  };
}

/**
 * ulp is the gap between x and the next double: how far a nanosecond timestamp read into
 * JavaScript can be from the value the core sent.
 */
function ulp(x: number): number {
  let u = 1;
  while (Math.abs(x) / u >= 2 ** 53) u *= 2;
  return u;
}

/**
 * olderToken is the before cursor for the rows after the last one: the server's own token while
 * the last row is the one it was issued after, else the keyset position "<started_at>.<id>" of the
 * last row. That row's started_at is approximate in JavaScript, so the position is moved up by one
 * ulp: the page may then repeat a row or two from just above, which the merge drops, but it never
 * skips one.
 */
export function olderToken(s: ListState): string | null {
  const last = s.order.at(-1);
  if (!s.hasOlder || last === undefined) return null;
  if (s.older?.after === last) return s.older.token;
  const r = s.rows.get(last)!.request;
  return `${BigInt(r.started_at) + BigInt(ulp(r.started_at))}.${r.id}`;
}

/** newCount is how many held requests are new to the list: the indicator's and the paused control's number. */
export function newCount(s: ListState): number {
  let n = 0;
  for (const p of s.pending) if (!s.rows.has(p.request.id)) n++;
  return n;
}

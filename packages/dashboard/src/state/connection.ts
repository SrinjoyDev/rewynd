// The connection to the core: GET /api/v1/head every 500 ms while the page is visible, with a
// 1 s timeout (Technical Design §5.9, team decision dashboard-architecture-decisions: polling, not
// SSE). It feeds the top bar's buffer reel and connection tag (REQ-004), and the live list: when a
// head's ingest_seq is past what the list has merged, it fetches the delta,
// GET /api/v1/requests?<filters>changed_since=<lastSeq>, and hands the list the head and the delta
// together, so the list merges once per tick (NFR-010). The next poll waits until that merge is
// done, so only one head or delta is ever in flight. The API refuses changed_since with limit: a
// delta is every changed row, which the core caps at 5,000 before it answers reset instead.
//
// States: connecting until the first head; live; paused while live is paused (the list holds its
// rows; polling and counting go on); offline after two failures in a row (the banners' "core is not
// running", REQ-071); store-error while head answers 503 store-unavailable (REQ-073); stale once
// head reports a build_id other than the one meta gave at load (the banners' "rewynd was updated",
// REQ-072). Stale is for good: polling stops, meta is read once for the new core's version, and the
// page makes no further data call, because its code no longer matches the core.
//
// While offline the page retries on logic/backoff.ts's schedule, 1, 2, 4, 8, then 10 s, one head
// request per step. A hidden page polls nothing; becoming visible polls at once (REQ-071 criterion
// 2). When the same build answers again, reconnectEpoch goes up: the list refetches its first page
// on it, and an open detail reloads (criterion 3). A busy database never reaches the page: the core
// waits it out within its 5 s busy timeout, and reads never wait for a writer, so only a 503
// store-unavailable is a store error (REQ-073 criterion 2).

import { batch, computed, signal } from "@preact/signals";
import { ApiError, get } from "../api/client.ts";
import { decodeHead, decodeMeta, decodeRequestPage, problemSlug, type Head, type Meta, type Problem, type RequestPage } from "../api/types.ts";
import { backoffDelay, type Retry } from "../logic/backoff.ts";

export type ConnState = "connecting" | "live" | "paused" | "offline" | "stale" | "store-error";

export const HEAD_INTERVAL_MS = 500;
export const HEAD_TIMEOUT_MS = 1000;
/** A delta can carry up to 5,000 rows, so it gets longer than a head. */
export const DELTA_TIMEOUT_MS = 5000;
export const FAILURES_TO_OFFLINE = 2;
/** The one meta read after a build change waits this long for the new core's version. */
export const META_TIMEOUT_MS = 1000;

export const connection = signal<ConnState>("connecting");
/** The last head the core answered. */
export const head = signal<Head | null>(null);
/** Requests buffered now, as head counts them: never clamped to capacity. Null while unknown. */
export const count = signal<number | null>(null);
/** The ring buffer's size, REWYND_MAX_REQUESTS as the core resolved it. */
export const capacity = signal<number>(0);
/** The store-unavailable Problem while the core cannot read its database. */
export const storeProblem = signal<Problem | null>(null);
/** Live is paused: the list holds still and counts arrivals; the connection tag reads PAUSED. */
export const livePaused = signal(false);

/** The core answers (live or paused). Actions that need the core are disabled while it does not (REQ-071 criterion 1). */
export const coreReachable = computed(() => connection.value === "live" || connection.value === "paused");
/** The core answers and its buffer holds nothing: the onboarding's case (REQ-070). Derived, not a ConnState. */
export const bufferEmpty = computed(() => coreReachable.value && head.value?.count === 0);
/** What the page shows was loaded from a core that no longer answers it: offline, or another build. */
export const dataStale = computed(() => connection.value === "offline" || connection.value === "stale");
/**
 * Why an action that needs the core cannot run now, the title of its disabled control; "" while the
 * core answers.
 */
export const coreBlocked = computed(() => blockedReason(connection.value));
/** Goes up each time the same build answers again after the page went offline (REQ-071 criterion 3). */
export const reconnectEpoch = signal(0);
/** While offline, the retry the poller waits for; null while one is in flight, or the page is hidden. */
export const nextRetry = signal<Retry | null>(null);
/**
 * Once stale: the version the new core reports, from its meta, read once (null when that read
 * failed); null itself until the read settles.
 */
export const coreUpdate = signal<{ version: string | null } | null>(null);

/** blockedReason is the reason a state gives a disabled control that needs the core; "" while it answers. */
export function blockedReason(state: ConnState): string {
  switch (state) {
    case "live":
    case "paused":
      return "";
    case "connecting":
      return "Connecting to the core…";
    case "offline":
      return "The core is not running";
    case "stale":
      return "rewynd was updated — reload to use the new version";
    case "store-error":
      return "rewynd cannot read its database";
  }
}

/**
 * callsAllowed reports whether the page may call the core's data API now: not while the core does
 * not answer (the poller's backoff is the only thing that asks then), cannot read its store, or is
 * another build (never again). The list and the load view hold what they owe and fetch it once the
 * core answers again.
 */
export function callsAllowed(): boolean {
  const c = connection.peek();
  return c !== "offline" && c !== "stale" && c !== "store-error";
}

let pollNow: (() => void) | null = null;

/** retryNow polls head at once (the store error's Retry), unless a poll is in flight or polling has stopped. */
export function retryNow(): void {
  pollNow?.();
}

/** setPaused pauses or resumes live; the connection tag follows while the core is reachable. */
export function setPaused(paused: boolean): void {
  batch(() => {
    livePaused.value = paused;
    if (paused && connection.value === "live") connection.value = "paused";
    else if (!paused && connection.value === "paused") connection.value = "live";
  });
}

/** What the head poller keeps current: the live list (state/list.ts). */
export type HeadSync = {
  /** The changed_since a head owes, or null when it owes no delta (nothing new, or a reset comes first). */
  since(head: Head): number | null;
  /** The active filters as a query string, "" for none, each parameter followed by "&". */
  filters(): string;
  /** apply merges a head, and the delta fetched for it when one was owed and arrived. */
  apply(head: Head, delta: RequestPage | undefined): void | Promise<void>;
};

export type PollerDeps = {
  fetchHead: (signal: AbortSignal) => Promise<Head>;
  /** fetchMeta reads GET /api/v1/meta: once, for the version of a core that changed build. */
  fetchMeta: (signal: AbortSignal) => Promise<Meta>;
  /** fetchDelta reads the rows changed since a head: path is /api/v1/requests?<filters>changed_since=<n>. */
  fetchDelta: (path: string, signal: AbortSignal) => Promise<RequestPage>;
  /** The list the poller keeps current, if any. */
  sync: HeadSync | null;
  /** setTimer runs fn after ms; kind "poll" marks the timer of the next poll (the others are timeouts). */
  setTimer: (fn: () => void, ms: number, kind?: "poll") => unknown;
  clearTimer: (id: unknown) => void;
  /** now is the clock the retry countdown reads, in ms. */
  now: () => number;
  isVisible: () => boolean;
  /** onVisible calls fn each time the page becomes visible, and returns the unsubscribe. */
  onVisible: (fn: () => void) => () => void;
};

const browserDeps = (): PollerDeps => ({
  fetchHead: (signal) => get("/api/v1/head", decodeHead, { signal }),
  // Never loadMeta: the token this page holds is the one its own core gave it.
  fetchMeta: (signal) => get("/api/v1/meta", decodeMeta, { signal }),
  fetchDelta: (path, signal) => get(path, decodeRequestPage, { signal }),
  sync: null,
  setTimer: (fn, ms) => setTimeout(fn, ms),
  clearTimer: (id) => clearTimeout(id as ReturnType<typeof setTimeout>),
  now: () => Date.now(),
  isVisible: () => document.visibilityState === "visible",
  onVisible: (fn) => {
    const listener = () => {
      if (document.visibilityState === "visible") fn();
    };
    document.addEventListener("visibilitychange", listener);
    return () => document.removeEventListener("visibilitychange", listener);
  },
});

/**
 * startConnection polls head for the page meta booted, and returns a function that stops it. Only
 * one poll is ever in flight, and none runs while the page is hidden.
 */
export function startConnection(meta: Meta, overrides: Partial<PollerDeps> = {}): () => void {
  const deps = { ...browserDeps(), ...overrides };
  let failures = 0;
  let timer: unknown = null;
  let polling = false;
  // stopped: no further poll (the page's code no longer matches the core, or the poller was
  // stopped); disposed: the poller was stopped, so nothing it started may write a signal.
  let stopped = false;
  let disposed = false;

  batch(() => {
    connection.value = "connecting";
    head.value = null;
    count.value = null;
    capacity.value = meta.capacity;
    storeProblem.value = null;
    nextRetry.value = null;
    coreUpdate.value = null;
  });

  async function poll(): Promise<void> {
    timer = null;
    if (stopped || polling) return;
    if (!deps.isVisible()) {
      nextRetry.value = null; // retries wait until the page is visible again
      return;
    }
    polling = true;
    nextRetry.value = null;
    const abort = new AbortController();
    const timeout = deps.setTimer(() => abort.abort(), HEAD_TIMEOUT_MS);
    let h: Head | null = null;
    let error: unknown = null;
    try {
      h = await deps.fetchHead(abort.signal);
    } catch (err) {
      error = err;
    } finally {
      deps.clearTimer(timeout);
    }
    if (h !== null && !disposed) await answered(h);
    else if (!disposed) failed(error);
    polling = false;
    schedule();
  }

  async function answered(h: Head): Promise<void> {
    const back = connection.peek() === "offline";
    failures = 0;
    batch(() => {
      head.value = h;
      count.value = h.count;
      capacity.value = h.capacity;
      storeProblem.value = null;
      if (h.build_id !== meta.build_id) {
        connection.value = "stale";
        stopped = true;
      } else {
        connection.value = livePaused.value ? "paused" : "live";
        if (back) reconnectEpoch.value++;
      }
    });
    if (stopped) void readNewVersion();
    else if (deps.sync) await syncList(deps.sync, h);
  }

  function failed(err: unknown): void {
    if (err instanceof ApiError && err.problem && problemSlug(err.problem) === "store-unavailable") {
      failures = 0;
      batch(() => {
        storeProblem.value = err.problem;
        count.value = null;
        connection.value = "store-error";
      });
    } else if (++failures >= FAILURES_TO_OFFLINE) {
      connection.value = "offline";
    }
  }

  // schedule arms the next poll: every 500 ms while the core answers, and on the backoff schedule
  // while it does not. A hidden page arms nothing; it polls when it becomes visible.
  function schedule(): void {
    if (disposed) return;
    if (stopped || !deps.isVisible()) {
      nextRetry.value = null;
      return;
    }
    let wait = HEAD_INTERVAL_MS;
    if (connection.peek() === "offline") {
      wait = backoffDelay(failures - FAILURES_TO_OFFLINE);
      nextRetry.value = { at: deps.now() + wait, delay: wait };
    }
    timer = deps.setTimer(() => void poll(), wait, "poll");
  }

  // readNewVersion reads the new core's meta, once, for the version the banner names (REWYND-012's
  // meta). Its failure, or an answer that does not decode, leaves the version unnamed: no raw error.
  async function readNewVersion(): Promise<void> {
    const abort = new AbortController();
    const timeout = deps.setTimer(() => abort.abort(), META_TIMEOUT_MS);
    let version: string | null = null;
    try {
      version = (await deps.fetchMeta(abort.signal)).version;
    } catch {
      version = null;
    } finally {
      deps.clearTimer(timeout);
    }
    if (!disposed) coreUpdate.value = { version };
  }

  // now polls at once: the page became visible, or Retry was pressed. A poll in flight is answer enough.
  const now = () => {
    if (stopped || polling) return;
    if (timer !== null) deps.clearTimer(timer);
    timer = null;
    void poll();
  };
  pollNow = now;

  // syncList fetches the delta a head owes the list and has the list merge both. A failed delta
  // leaves the list where it was, and the next head asks for it again.
  async function syncList(sync: HeadSync, h: Head): Promise<void> {
    let delta: RequestPage | undefined;
    const since = sync.since(h);
    if (since !== null) {
      const abort = new AbortController();
      const timeout = deps.setTimer(() => abort.abort(), DELTA_TIMEOUT_MS);
      try {
        delta = await deps.fetchDelta(`/api/v1/requests?${sync.filters()}changed_since=${since}`, abort.signal);
      } catch {
        delta = undefined;
      } finally {
        deps.clearTimer(timeout);
      }
    }
    try {
      await sync.apply(h, delta);
    } catch {
      // A list that cannot merge this tick tries again on the next one; polling goes on.
    }
  }

  const unsubscribe = deps.onVisible(now);
  void poll();

  return () => {
    stopped = true;
    disposed = true;
    if (pollNow === now) pollNow = null;
    unsubscribe();
    if (timer !== null) deps.clearTimer(timer);
    timer = null;
  };
}

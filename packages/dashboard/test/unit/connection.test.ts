// The head poller behind the top bar's buffer reel and connection tag (REQ-004) and the live list
// (REQ-010): it polls every 500 ms while the page is visible, reports count and capacity as the core
// does (a count above capacity stays as it is), moves between live, paused, offline, store-error and
// stale, and when a head is past what the list has merged it fetches the delta and hands the list
// both in the same tick. Since REWYND-020: offline retries on the 1, 2, 4, 8, then 10 s backoff, none
// while hidden and one at once on becoming visible; the same build coming back bumps reconnectEpoch;
// another build reads meta once for its version and stops every call; and the derived signals.

import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, test } from "node:test";
import { ApiError } from "../../src/api/client.ts";
import type { Head, Meta, RequestPage } from "../../src/api/types.ts";
import {
  blockedReason,
  bufferEmpty,
  callsAllowed,
  capacity,
  connection,
  coreBlocked,
  coreReachable,
  coreUpdate,
  count,
  dataStale,
  DELTA_TIMEOUT_MS,
  FAILURES_TO_OFFLINE,
  HEAD_INTERVAL_MS,
  HEAD_TIMEOUT_MS,
  livePaused,
  META_TIMEOUT_MS,
  nextRetry,
  reconnectEpoch,
  retryNow,
  setPaused,
  startConnection,
  storeProblem,
  type ConnState,
  type HeadSync,
  type PollerDeps,
} from "../../src/state/connection.ts";

const META: Meta = {
  api_version: 1,
  product: "rewynd",
  version: "0.3.0-test",
  build_id: "0.3.0-test+0123456789ab",
  schema_version: 2,
  db_path: "/tmp/rewynd.sqlite",
  capacity: 1000,
  ui_url: "http://127.0.0.1:4319/",
  otlp: { http: "127.0.0.1:4318", grpc: null },
  token: "t".repeat(64),
};

const head = (over: Partial<Head> = {}): Head => ({
  api_version: 1,
  build_id: META.build_id,
  db_id: "a1b2c3d4e5f60718",
  ingest_seq: 1,
  clear_epoch: 0,
  count: 312,
  capacity: 1000,
  oldest_started_at: 1,
  newest_started_at: 2,
  cursor: "rc1.a1b2c3d4e5f60718.1",
  ...over,
});

const storeUnavailable = new ApiError("http", "sql: database is closed", 503, {
  type: "urn:rewynd:problem:store-unavailable",
  title: "Store unavailable",
  status: 503,
  detail: "sql: database is closed",
  db_path: "/tmp/rewynd.sqlite",
});

// A fake clock, page visibility, and head and meta endpoints.
class Harness {
  timers = new Map<number, { fn: () => void; ms: number; kind?: "poll" }>();
  nextID = 1;
  clock = 0;
  visible = true;
  visibleListeners: (() => void)[] = [];
  answers: (Head | Error)[] = [];
  polls = 0;
  signals: AbortSignal[] = [];
  metas: (Meta | Error)[] = [];
  metaReads = 0;

  deps(): Partial<PollerDeps> {
    return {
      fetchHead: async (signal) => {
        this.polls++;
        this.signals.push(signal);
        const a = this.answers.shift();
        if (a === undefined) throw new Error("no answer queued");
        if (a instanceof Error) throw a;
        return a;
      },
      fetchMeta: async () => {
        this.metaReads++;
        const m = this.metas.shift();
        if (m === undefined) throw new Error("no meta queued");
        if (m instanceof Error) throw m;
        return m;
      },
      setTimer: (fn, ms, kind) => {
        const id = this.nextID++;
        this.timers.set(id, { fn, ms, kind });
        return id;
      },
      clearTimer: (id) => void this.timers.delete(id as number),
      now: () => this.clock,
      isVisible: () => this.visible,
      onVisible: (fn) => {
        this.visibleListeners.push(fn);
        return () => (this.visibleListeners = this.visibleListeners.filter((f) => f !== fn));
      },
    };
  }

  /** The pending poll timer (500 ms while the core answers, the backoff step while offline), if any. */
  pollTimer() {
    return [...this.timers.entries()].find(([, t]) => t.kind === "poll");
  }

  /** fire advances the clock to the pending poll timer, runs it and lets the poll finish; it returns the timer's wait. */
  async fire(): Promise<number> {
    const t = this.pollTimer();
    assert.ok(t, "a poll is scheduled");
    this.timers.delete(t[0]);
    this.clock += t[1].ms;
    t[1].fn();
    await settle();
    return t[1].ms;
  }

  /** becomeVisible makes the page visible and tells the poller, as visibilitychange does. */
  async becomeVisible() {
    this.visible = true;
    for (const f of this.visibleListeners) f();
    await settle();
  }
}

const settle = () => new Promise<void>((r) => setImmediate(r));

let h: Harness;
let stop: () => void;

beforeEach(() => {
  h = new Harness();
  setPaused(false);
});

afterEach(() => stop?.());

describe("head polling", () => {
  test("the first head makes the connection live, with count and capacity as the core reports them", async () => {
    h.answers.push(head({ count: 312, capacity: 1000 }));
    stop = startConnection(META, h.deps());
    assert.equal(connection.value, "connecting");
    assert.equal(count.value, null);
    assert.equal(capacity.value, 1000, "capacity is known from meta before the first head");
    await settle();
    assert.equal(connection.value, "live");
    assert.equal(count.value, 312);
    assert.equal(h.pollTimer()?.[1].ms, HEAD_INTERVAL_MS, "the next poll is 500 ms away");
  });

  test("a count above capacity is shown as it is, never clamped", async () => {
    h.answers.push(head({ count: 1012, capacity: 1000 }), head({ count: 8, capacity: 5 }));
    stop = startConnection(META, h.deps());
    await settle();
    assert.equal(count.value, 1012);
    await h.fire();
    assert.equal(count.value, 8);
    assert.equal(capacity.value, 5);
  });

  test("each poll has a 1 s timeout", async () => {
    h.answers.push(head());
    stop = startConnection(META, h.deps());
    const timeout = [...h.timers.values()].find((t) => t.ms === HEAD_TIMEOUT_MS && t.kind === undefined);
    assert.ok(timeout, "a 1 s timeout is armed while the poll is in flight");
    timeout.fn();
    assert.equal(h.signals[0]?.aborted, true);
    await settle();
  });

  test(`${FAILURES_TO_OFFLINE} failures in a row make it offline, and the next head makes it live again`, async () => {
    h.answers.push(head(), new ApiError("network", "fetch failed"), new ApiError("network", "fetch failed"), head({ count: 5 }));
    stop = startConnection(META, h.deps());
    await settle();
    await h.fire();
    assert.equal(connection.value, "live", "one failure is not enough");
    await h.fire();
    assert.equal(connection.value, "offline");
    assert.equal(count.value, 312, "the last count stays visible while offline");
    await h.fire();
    assert.equal(connection.value, "live");
    assert.equal(count.value, 5);
  });

  test("store-unavailable is a store error, not offline, and recovers", async () => {
    h.answers.push(storeUnavailable, head({ count: 4 }));
    stop = startConnection(META, h.deps());
    await settle();
    assert.equal(connection.value, "store-error");
    assert.equal(count.value, null, "the reel reads — while the store cannot be read");
    assert.equal(storeProblem.value?.db_path, "/tmp/rewynd.sqlite");
    await h.fire();
    assert.equal(connection.value, "live");
    assert.equal(storeProblem.value, null);
  });

  test("a different build_id makes the page stale and stops polling", async () => {
    h.answers.push(head({ build_id: "0.3.1+fedcba987654" }));
    stop = startConnection(META, h.deps());
    await settle();
    assert.equal(connection.value, "stale");
    assert.equal(h.pollTimer(), undefined, "no further poll is scheduled");
    for (const f of h.visibleListeners) f();
    await settle();
    assert.equal(h.polls, 1);
  });

  test("a hidden page does not poll; becoming visible polls at once", async () => {
    h.answers.push(head(), head({ count: 9 }));
    stop = startConnection(META, h.deps());
    await settle();
    h.visible = false;
    await h.fire(); // the timer that was pending fires while hidden
    assert.equal(h.polls, 1);
    assert.equal(h.pollTimer(), undefined, "nothing is scheduled while hidden");
    h.visible = true;
    for (const f of h.visibleListeners) f();
    await settle();
    assert.equal(h.polls, 2);
    assert.equal(count.value, 9);
  });

  test("stopping clears the pending poll", async () => {
    h.answers.push(head());
    stop = startConnection(META, h.deps());
    await settle();
    stop();
    assert.equal(h.pollTimer(), undefined);
    assert.equal(h.visibleListeners.length, 0);
  });
});

/** A fake list: it owes a delta from lastSeq, and records what each tick hands it. */
class FakeList implements HeadSync {
  lastSeq = 1;
  query = "";
  applied: { head: Head; delta: RequestPage | undefined }[] = [];
  release: (() => void) | null = null;
  since(head: Head) {
    return head.ingest_seq > this.lastSeq ? this.lastSeq : null;
  }
  filters() {
    return this.query;
  }
  apply(head: Head, delta: RequestPage | undefined) {
    this.applied.push({ head, delta });
    if (delta) this.lastSeq = head.ingest_seq;
    if (!this.release) return;
    return new Promise<void>((r) => (this.release = r));
  }
}

const page = (ids: string[]): RequestPage => ({ api_version: 1, items: [], next_before: null, unmatched_ids: ids });

describe("the live list's delta", () => {
  test("AC-1: a head past the list's lastSeq fetches changed_since=<lastSeq> with its filters, and the list merges head and delta together", async () => {
    const list = new FakeList();
    list.query = "status=5xx&";
    const paths: string[] = [];
    const d = page(["x"]);
    h.answers.push(head({ ingest_seq: 4 }));
    stop = startConnection(META, {
      ...h.deps(),
      sync: list,
      fetchDelta: async (path) => {
        paths.push(path);
        return d;
      },
    });
    await settle();
    assert.deepEqual(paths, ["/api/v1/requests?status=5xx&changed_since=1"], "no limit: the API refuses one with changed_since");
    assert.equal(list.applied.length, 1);
    assert.equal(list.applied[0]!.delta, d);
    assert.equal(list.applied[0]!.head.ingest_seq, 4);
  });

  test("a head with nothing new hands the list the head alone, for eviction and clears", async () => {
    const list = new FakeList();
    let fetched = 0;
    h.answers.push(head({ ingest_seq: 1, oldest_started_at: 7 }));
    stop = startConnection(META, { ...h.deps(), sync: list, fetchDelta: async () => (fetched++, page([])) });
    await settle();
    assert.equal(fetched, 0);
    assert.equal(list.applied.length, 1);
    assert.equal(list.applied[0]!.delta, undefined);
  });

  test("a failed delta is handed on as missing, and the next head asks for it again; polling goes on", async () => {
    const list = new FakeList();
    let calls = 0;
    h.answers.push(head({ ingest_seq: 3 }), head({ ingest_seq: 3 }));
    stop = startConnection(META, {
      ...h.deps(),
      sync: list,
      fetchDelta: async () => {
        if (++calls === 1) throw new Error("fetch failed");
        return page([]);
      },
    });
    await settle();
    assert.equal(list.applied[0]!.delta, undefined);
    assert.equal(connection.value, "live", "a failed delta is not a lost connection");
    await h.fire();
    assert.equal(calls, 2);
    assert.ok(list.applied[1]!.delta);
    assert.equal(list.lastSeq, 3);
  });

  test("a delta has its own, longer timeout", async () => {
    const list = new FakeList();
    let signal: AbortSignal | null = null;
    h.answers.push(head({ ingest_seq: 2 }));
    stop = startConnection(META, {
      ...h.deps(),
      sync: list,
      fetchDelta: (_path, s) => {
        signal = s;
        return new Promise(() => {});
      },
    });
    await settle();
    const timeout = [...h.timers.values()].find((t) => t.ms === DELTA_TIMEOUT_MS);
    assert.ok(timeout, "a 5 s timeout is armed while the delta is in flight");
    timeout.fn();
    assert.equal(signal!.aborted, true);
  });

  test("the next poll waits until the list has merged, so one head or delta is in flight at a time", async () => {
    const list = new FakeList();
    list.release = () => {};
    h.answers.push(head({ ingest_seq: 1 }), head({ ingest_seq: 1 }));
    stop = startConnection(META, { ...h.deps(), sync: list, fetchDelta: async () => page([]) });
    await settle();
    assert.equal(h.pollTimer(), undefined, "no poll is scheduled while the merge runs");
    list.release!();
    await settle();
    assert.equal(h.pollTimer()?.[1].ms, HEAD_INTERVAL_MS);
  });

  test("a page whose core changed build hands the list nothing", async () => {
    const list = new FakeList();
    h.answers.push(head({ build_id: "0.3.1+fedcba987654", ingest_seq: 9 }));
    stop = startConnection(META, { ...h.deps(), sync: list, fetchDelta: async () => page([]) });
    await settle();
    assert.equal(connection.value, "stale");
    assert.equal(list.applied.length, 0);
  });
});

describe("pause", () => {
  test("AC-4: pausing a live connection makes the tag PAUSED, a head keeps it there, and resuming makes it live", async () => {
    h.answers.push(head(), head());
    stop = startConnection(META, h.deps());
    await settle();
    assert.equal(connection.value, "live");
    setPaused(true);
    assert.equal(livePaused.value, true);
    assert.equal(connection.value, "paused");
    await h.fire();
    assert.equal(connection.value, "paused", "polling goes on while paused, and the tag stays");
    setPaused(false);
    assert.equal(connection.value, "live");
  });

  test("AC-4: offline, store error and stale say so even while paused", async () => {
    h.answers.push(head(), new ApiError("network", "x"), new ApiError("network", "x"));
    stop = startConnection(META, h.deps());
    await settle();
    setPaused(true);
    await h.fire();
    await h.fire();
    assert.equal(connection.value, "offline");
    setPaused(false);
    assert.equal(connection.value, "offline", "resuming does not hide a lost connection");
  });
});

const down = () => new ApiError("network", "GET /api/v1/head: fetch failed");

/** goOffline starts the poller on a live core, then fails FAILURES_TO_OFFLINE polls in a row. */
async function goOffline(over: Partial<PollerDeps> = {}): Promise<void> {
  h.answers.push(head(), down(), down());
  stop = startConnection(META, { ...h.deps(), ...over });
  await settle();
  await h.fire();
  await h.fire();
  assert.equal(connection.value, "offline");
}

describe("REWYND-020: offline backoff (AC-5)", () => {
  test("AC-5: one failure keeps the 500 ms poll; the second makes it offline and waits 1 s", async () => {
    h.answers.push(head(), down(), down());
    stop = startConnection(META, h.deps());
    await settle();
    await h.fire();
    assert.equal(connection.value, "live");
    assert.equal(h.pollTimer()?.[1].ms, HEAD_INTERVAL_MS, "a single miss is retried at the usual pace");
    assert.equal(nextRetry.value, null);
    await h.fire();
    assert.equal(connection.value, "offline");
    assert.equal(h.pollTimer()?.[1].ms, 1000);
    assert.deepEqual(nextRetry.value, { at: h.clock + 1000, delay: 1000 }, "the banner counts down to it");
  });

  test("AC-5: while offline the retries wait 1, 2, 4, 8, then 10 s forever, one head request per step", async () => {
    await goOffline();
    const waits: number[] = [];
    for (let i = 0; i < 9; i++) {
      h.answers.push(down());
      const before = h.polls;
      waits.push(await h.fire());
      assert.equal(h.polls, before + 1, `step ${i} sends exactly one head request`);
      assert.equal(connection.value, "offline");
    }
    assert.deepEqual(waits, [1000, 2000, 4000, 8000, 10_000, 10_000, 10_000, 10_000, 10_000]);
    assert.equal(h.pollTimer()?.[1].ms, 10_000, "and 10 s after that, indefinitely");
    assert.equal([...h.timers.values()].filter((t) => t.kind === "poll").length, 1, "never more than one retry armed");
  });

  test("AC-5: a retry in flight clears the countdown (Retrying now…), and a failed one arms the next step", async () => {
    let answer: (v: Head) => void = () => {};
    let reject: (e: Error) => void = () => {};
    await goOffline({
      fetchHead: (signal) => {
        h.polls++;
        h.signals.push(signal);
        const a = h.answers.shift();
        if (a !== undefined) return a instanceof Error ? Promise.reject(a) : Promise.resolve(a);
        return new Promise<Head>((ok, fail) => ((answer = ok), (reject = fail)));
      },
    });
    const t = h.pollTimer()!;
    h.timers.delete(t[0]);
    h.clock += t[1].ms;
    t[1].fn();
    assert.equal(nextRetry.value, null, "in flight: the banner reads Retrying now…");
    reject(down());
    await settle();
    assert.deepEqual(nextRetry.value, { at: h.clock + 2000, delay: 2000 });
    void answer;
  });

  test("AC-5: a hidden page sends no retry; becoming visible retries at once", async () => {
    await goOffline();
    h.visible = false;
    const polls = h.polls;
    await h.fire(); // the armed retry comes due while the tab is hidden
    assert.equal(h.polls, polls, "no request while hidden");
    assert.equal(h.pollTimer(), undefined, "nothing is armed while hidden");
    assert.equal(nextRetry.value, null);
    h.clock += 60_000;
    assert.equal(h.polls, polls, "however long it stays hidden");
    h.answers.push(down());
    await h.becomeVisible();
    assert.equal(h.polls, polls + 1, "visible: one retry at once");
    assert.equal(connection.value, "offline");
    assert.equal(h.pollTimer()?.[1].ms, 2000, "then the schedule goes on from the next step");
  });

  test("AC-5: becoming visible retries at once even while a long backoff step is armed", async () => {
    await goOffline();
    for (let i = 0; i < 5; i++) {
      h.answers.push(down());
      await h.fire();
    }
    assert.equal(h.pollTimer()?.[1].ms, 10_000);
    h.visible = false;
    h.answers.push(head({ count: 7 }));
    const polls = h.polls;
    await h.becomeVisible();
    assert.equal(h.polls, polls + 1, "the 10 s wait is not sat out");
    assert.equal(connection.value, "live");
    assert.equal(h.pollTimer()?.[1].ms, HEAD_INTERVAL_MS);
    assert.equal([...h.timers.values()].filter((t) => t.kind === "poll").length, 1, "the old 10 s retry was cleared");
  });

  test("AC-5: the same build coming back is live again, bumps reconnectEpoch and resets the schedule", async () => {
    const list = new FakeList();
    await goOffline({ sync: list, fetchDelta: async () => page([]) });
    const epoch = reconnectEpoch.value;
    const applied = list.applied.length;
    h.answers.push(down(), head({ count: 9, ingest_seq: 1 }));
    await h.fire();
    assert.equal(reconnectEpoch.value, epoch, "still down: no bump");
    await h.fire();
    assert.equal(connection.value, "live");
    assert.equal(reconnectEpoch.value, epoch + 1, "the list and an open detail refresh on it");
    assert.equal(list.applied.length, applied + 1, "the head that came back is merged at once");
    assert.equal(count.value, 9);
    assert.equal(nextRetry.value, null);
    assert.equal(h.pollTimer()?.[1].ms, HEAD_INTERVAL_MS);
    h.answers.push(down(), down());
    await h.fire();
    await h.fire();
    assert.equal(h.pollTimer()?.[1].ms, 1000, "a later outage starts the schedule from 1 s again");
  });

  test("AC-5: reconnectEpoch goes up only after offline: not on a first head, a store error's recovery or a single miss", async () => {
    const epoch = reconnectEpoch.value;
    h.answers.push(head(), down(), head(), storeUnavailable, head());
    stop = startConnection(META, h.deps());
    await settle();
    await h.fire();
    await h.fire();
    await h.fire();
    await h.fire();
    assert.equal(connection.value, "live");
    assert.equal(reconnectEpoch.value, epoch);
  });

  test("AC-5: paused stays paused when the core comes back", async () => {
    h.answers.push(head(), down(), down(), head());
    stop = startConnection(META, h.deps());
    await settle();
    setPaused(true);
    await h.fire();
    await h.fire();
    assert.equal(connection.value, "offline");
    await h.fire();
    assert.equal(connection.value, "paused");
  });
});

describe("REWYND-020: another build (AC-6)", () => {
  test("AC-6: a different build_id is stale, reads meta once for its version, and makes no further call", async () => {
    const list = new FakeList();
    let deltas = 0;
    h.answers.push(head(), head({ build_id: "0.3.1+fedcba987654", ingest_seq: 9 }));
    h.metas.push({ ...META, version: "0.3.1", build_id: "0.3.1+fedcba987654" });
    stop = startConnection(META, { ...h.deps(), sync: list, fetchDelta: async () => (deltas++, page([])) });
    await settle();
    await h.fire();
    assert.equal(connection.value, "stale");
    assert.equal(callsAllowed(), false, "the list and the load view call nothing more");
    assert.equal(h.metaReads, 1);
    assert.deepEqual(coreUpdate.value, { version: "0.3.1" });
    assert.equal(list.applied.length, 1, "the new build's head is not merged");
    assert.equal(deltas, 0);
    assert.equal(h.pollTimer(), undefined, "polling stopped for good");
    await h.becomeVisible();
    retryNow();
    await settle();
    assert.equal(h.polls, 2, "neither becoming visible nor Retry polls again");
    assert.equal(h.metaReads, 1, "meta is read once");
  });

  test("AC-6: the meta read has a 1 s timeout, and its failure leaves the version unnamed, never a raw error", async () => {
    let metaSignal: AbortSignal | null = null;
    h.answers.push(head({ build_id: "0.3.1+fedcba987654" }));
    stop = startConnection(META, {
      ...h.deps(),
      fetchMeta: (signal) => {
        h.metaReads++;
        metaSignal = signal;
        return new Promise<Meta>((_ok, fail) => signal.addEventListener("abort", () => fail(new ApiError("network", "GET /api/v1/meta: aborted"))));
      },
    });
    await settle();
    assert.equal(connection.value, "stale");
    assert.equal(coreUpdate.value, null, "the banner waits for the read");
    const timeout = [...h.timers.values()].find((t) => t.ms === META_TIMEOUT_MS && t.kind === undefined);
    assert.ok(timeout, "a 1 s timeout is armed while meta is read");
    timeout.fn();
    assert.equal(metaSignal!.aborted, true);
    await settle();
    assert.deepEqual(coreUpdate.value, { version: null });
    assert.equal(h.metaReads, 1);
  });

  test("AC-6: a new core whose meta does not decode is named without a version", async () => {
    h.answers.push(head({ build_id: "0.3.1+fedcba987654" }));
    h.metas.push(new ApiError("decode", "GET /api/v1/meta: meta.otlp: expected object"));
    stop = startConnection(META, h.deps());
    await settle();
    await settle();
    assert.deepEqual(coreUpdate.value, { version: null });
  });

  test("AC-6: a core that comes back from offline as another build is stale, with no reconnect", async () => {
    await goOffline();
    const epoch = reconnectEpoch.value;
    h.answers.push(head({ build_id: "0.3.1+fedcba987654" }));
    h.metas.push({ ...META, version: "0.3.1" });
    await h.fire();
    assert.equal(connection.value, "stale");
    assert.equal(reconnectEpoch.value, epoch);
    await settle();
    assert.deepEqual(coreUpdate.value, { version: "0.3.1" });
  });
});

describe("REWYND-020: store errors (AC-7)", () => {
  test("AC-7: a 503 store-unavailable is a store error at once; a plain failure is not", async () => {
    h.answers.push(head(), down(), storeUnavailable);
    stop = startConnection(META, h.deps());
    await settle();
    await h.fire();
    assert.equal(connection.value, "live", "a plain failure is a missed poll, never a store error");
    assert.equal(storeProblem.value, null);
    await h.fire();
    assert.equal(connection.value, "store-error");
    assert.equal(storeProblem.peek()?.detail, "sql: database is closed");
    assert.equal(h.pollTimer()?.[1].ms, HEAD_INTERVAL_MS, "the core answers: it is asked again at the usual pace, no backoff");
  });

  test("AC-7: Retry polls head at once, and a still-failing store shows the new error text", async () => {
    h.answers.push(storeUnavailable);
    stop = startConnection(META, h.deps());
    await settle();
    const polls = h.polls;
    h.answers.push(new ApiError("http", "file is not a database (26)", 503, { ...storeUnavailable.problem!, detail: "file is not a database (26)" }));
    retryNow();
    await settle();
    assert.equal(h.polls, polls + 1);
    assert.equal(connection.value, "store-error");
    assert.equal(storeProblem.value?.detail, "file is not a database (26)");
    assert.equal([...h.timers.values()].filter((t) => t.kind === "poll").length, 1, "Retry replaced the armed poll, it did not add one");
    h.answers.push(head({ count: 3 }));
    retryNow();
    await settle();
    assert.equal(connection.value, "live");
    assert.equal(count.value, 3);
  });

  test("AC-7: Retry while a poll is in flight sends nothing more", async () => {
    h.answers.push(head());
    stop = startConnection(META, h.deps());
    retryNow();
    retryNow();
    await settle();
    assert.equal(h.polls, 1);
  });
});

describe("REWYND-020: the derived signals", () => {
  test("coreReachable is live or paused; dataStale is offline or stale; coreBlocked names why", () => {
    const want: Record<ConnState, [boolean, boolean, string]> = {
      connecting: [false, false, "Connecting to the core…"],
      live: [true, false, ""],
      paused: [true, false, ""],
      offline: [false, true, "The core is not running"],
      stale: [false, true, "rewynd was updated — reload to use the new version"],
      "store-error": [false, false, "rewynd cannot read its database"],
    };
    for (const [state, [reachable, stale, reason]] of Object.entries(want) as [ConnState, [boolean, boolean, string]][]) {
      connection.value = state;
      assert.equal(coreReachable.value, reachable, state);
      assert.equal(dataStale.value, stale, state);
      assert.equal(coreBlocked.value, reason, state);
      assert.equal(blockedReason(state), reason, state);
      assert.equal(callsAllowed(), state !== "offline" && state !== "stale" && state !== "store-error", state);
    }
  });

  test("AC-1: bufferEmpty is a reachable core whose head counts 0, and nothing else", async () => {
    h.answers.push(head({ count: 0 }), head({ count: 1 }), head({ count: 0 }), down(), down());
    stop = startConnection(META, h.deps());
    assert.equal(bufferEmpty.value, false, "unknown while connecting");
    await settle();
    assert.equal(bufferEmpty.value, true);
    await h.fire();
    assert.equal(bufferEmpty.value, false);
    await h.fire();
    assert.equal(bufferEmpty.value, true);
    setPaused(true);
    assert.equal(bufferEmpty.value, true, "paused is reachable");
    await h.fire();
    await h.fire();
    assert.equal(connection.value, "offline");
    assert.equal(bufferEmpty.value, false, "offline: the core's buffer is unknown");
  });
});

// The live list's merge (Technical Design §5.9 steps 1–4): in-place updates (AC-2), arrivals held
// while scrolled away or with a detail open (AC-3), pause (AC-4), unmatched_ids, the resets on a
// clear and on a v0.2.1 clear, eviction by oldest_started_at (AC-6), and the 5,000-row cap with
// "load older" (AC-8). The delta and page shapes are the Go handler's goldens.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, test } from "node:test";
import { fileURLToPath } from "node:url";
import { decodeRequestPage, type Head, type Item, type RequestPage } from "../../src/api/types.ts";
import {
  applyFirstPage,
  applyOlder,
  deltaSince,
  emptyList,
  MAX_ROWS,
  merge,
  newCount,
  olderToken,
  release,
  type ListState,
  type ListView,
} from "../../src/logic/listMerge.ts";

const testdata = resolve(fileURLToPath(import.meta.url), "../../../../../core/internal/ui/testdata");
const goldenPage = (name: string): RequestPage => decodeRequestPage(JSON.parse(readFileSync(resolve(testdata, name), "utf8")));

const T0 = 1_761_600_000 * 1e9; // unix ns, as the goldens use (exact as a double)

/** item is a list row: id "<n>" padded to 32 hex, started n seconds after T0. */
function item(n: number, over: Partial<Item["request"]> = {}, seq = 1): Item {
  const id = n.toString(16).padStart(32, "0");
  const started = T0 + n * 1e9;
  return {
    short_id: id.slice(-8),
    updated_seq: seq,
    request: {
      id,
      schema_version: 1,
      trace_id: id,
      service: "api",
      kind: "http",
      method: "GET",
      path: `/r/${n}`,
      status_code: 200,
      started_at: started,
      ended_at: started + 5e6,
      duration_ms: 5,
      error: false,
      counts: { queries: 0, outbound: 0, logs: 0, exceptions: 0 },
      ...over,
    },
  };
}

const idOf = (n: number) => n.toString(16).padStart(32, "0");

function head(over: Partial<Head> = {}): Head {
  return {
    api_version: 1,
    build_id: "0.3.0-test+0123456789ab",
    db_id: "a1b2c3d4e5f60718",
    ingest_seq: 1,
    clear_epoch: 0,
    count: 3,
    capacity: 1000,
    oldest_started_at: T0,
    newest_started_at: T0 + 3e9,
    cursor: "rc1.a1b2c3d4e5f60718.1",
    ...over,
  };
}

const page = (items: Item[], next: string | null = null): RequestPage => ({ api_version: 1, items, next_before: next });
const delta = (items: Item[], unmatched: string[] = []): RequestPage => ({ api_version: 1, items, next_before: null, unmatched_ids: unmatched });

const LIVE: ListView = { atTop: true, detailOpen: false, paused: false };
const SCROLLED: ListView = { atTop: false, detailOpen: false, paused: false };
const DETAIL: ListView = { atTop: true, detailOpen: true, paused: false };
const PAUSED: ListView = { atTop: true, detailOpen: false, paused: true };

/** loaded is a ready list holding items (newest first) as of head h. */
function loaded(items: Item[], h: Head = head(), next: string | null = null): ListState {
  const s = merge(emptyList(), h, undefined, LIVE);
  assert.equal(s.needsFirstPage, h.count > 0);
  return applyFirstPage(s, page(items, next));
}

const ids = (s: ListState) => s.order.map((id) => parseInt(id, 16));

describe("first load", () => {
  test("AC-1: the first head asks for the first page, which then fills the list newest first", () => {
    const s = merge(emptyList(), head({ ingest_seq: 7 }), undefined, LIVE);
    assert.equal(s.needsFirstPage, true);
    assert.equal(s.lastSeq, 7, "the page is fetched after this head, so it is current to at least 7");
    assert.equal(deltaSince(s, head({ ingest_seq: 9 })), null, "no delta is owed before the first page");
    const ready = applyFirstPage(s, page([item(3), item(2), item(1)]));
    assert.deepEqual(ids(ready), [3, 2, 1]);
    assert.equal(ready.needsFirstPage, false);
    assert.equal(deltaSince(ready, head({ ingest_seq: 9 })), 7);
    assert.equal(deltaSince(ready, head({ ingest_seq: 7 })), null, "nothing new: no delta");
  });

  test("an empty buffer needs no page", () => {
    const s = merge(emptyList(), head({ count: 0, oldest_started_at: null, newest_started_at: null }), undefined, LIVE);
    assert.equal(s.needsFirstPage, false);
    assert.equal(s.order.length, 0);
  });

  test("a quiet tick returns the same state, so nothing re-renders", () => {
    const s = loaded([item(2), item(1)]);
    assert.equal(merge(s, head(), undefined, LIVE), s);
    assert.equal(merge(s, head(), delta([]), LIVE).order, s.order);
  });
});

describe("deltas", () => {
  test("AC-1: new requests and jobs from a delta enter at the top in order, marked new", () => {
    const s = loaded([item(3), item(2)]);
    const job = item(5, { kind: "job", method: "process", path: "email.send", status_code: 0 });
    const next = merge(s, head({ ingest_seq: 2 }), delta([job, item(4)]), LIVE);
    assert.deepEqual(ids(next), [5, 4, 3, 2]);
    assert.deepEqual([...next.fresh].map((id) => parseInt(id, 16)).sort(), [4, 5]);
    assert.deepEqual(next.arrived, { count: 2, errors: 0 });
    assert.equal(next.lastSeq, 2);
  });

  test("a late arrival that started earlier is inserted where it sorts, not on top", () => {
    const s = loaded([item(30), item(10)]);
    assert.deepEqual(ids(merge(s, head({ ingest_seq: 2 }), delta([item(20)]), LIVE)), [30, 20, 10]);
  });

  test("AC-2: a later batch updates a shown row in place (counts, status, service, duration, flags) with no duplicate", () => {
    const s = loaded([item(3), item(2), item(1)]);
    const late = item(2, {
      status_code: 500,
      error: true,
      service: "gateway",
      duration_ms: 1240,
      counts: { queries: 4, outbound: 1, logs: 2, exceptions: 1 },
      detections: [{ type: "n_plus_one", severity: "high", title: "N+1", summary: "" }],
    }, 2);
    const next = merge(s, head({ ingest_seq: 2 }), delta([late]), LIVE);
    assert.deepEqual(ids(next), [3, 2, 1], "same rows, same order");
    assert.equal(next.rows.get(idOf(2)), late);
    assert.equal(next.rows.get(idOf(3)), s.rows.get(idOf(3)), "unchanged rows keep their objects, so they do not re-render");
    assert.equal(next.fresh.size, 0, "an update is not an arrival");
    assert.deepEqual(next.arrived, { count: 0, errors: 0 });
  });

  test("AC-2: an earlier-starting entry span replacing the root moves the row to where it now sorts, once", () => {
    const s = loaded([item(30), item(20), item(10)]);
    const replaced = { ...item(20), request: { ...item(20).request, started_at: T0 + 5e9, service: "gateway" } };
    const next = merge(s, head({ ingest_seq: 2 }), delta([replaced]), LIVE);
    assert.deepEqual(ids(next), [30, 10, 20]);
    assert.equal(next.order.filter((id) => id === idOf(20)).length, 1);
  });

  test("unmatched_ids leave the list", () => {
    const s = loaded([item(3), item(2), item(1)]);
    assert.deepEqual(ids(merge(s, head({ ingest_seq: 2 }), delta([], [idOf(2)]), LIVE)), [3, 1]);
  });

  test("the Go handler's delta golden: a new row on top, an in-place update, an unmatched row removed", () => {
    const first = goldenPage("requests.json");
    const s = applyFirstPage(merge(emptyList(), head({ ingest_seq: 1, count: 4 }), undefined, LIVE), first);
    const d = goldenPage("requests-delta.json");
    const next = merge(s, head({ ingest_seq: 4, count: 4, oldest_started_at: T0 }), d, LIVE);
    assert.deepEqual(next.order.map((id) => id.slice(0, 4)), ["eeee", "dddd", "cccc", "bbbb"]);
    assert.equal(next.rows.get("dddd0000000000000000000000000004")?.request.counts.logs, 1, "dddd updated in place");
  });

  test("without the delta a head owes, lastSeq stays, so the next tick asks again", () => {
    const s = loaded([item(2)]);
    const next = merge(s, head({ ingest_seq: 5 }), undefined, LIVE);
    assert.equal(next.lastSeq, 1);
    assert.equal(deltaSince(next, head({ ingest_seq: 5 })), 1);
  });

  test("a delta that says reset asks for the first page, keeping the rows on screen until it arrives", () => {
    const s = loaded([item(2), item(1)]);
    const next = merge(s, head({ ingest_seq: 9000 }), { api_version: 1, items: [], next_before: null, unmatched_ids: [], reset: true }, LIVE);
    assert.equal(next.needsFirstPage, true);
    assert.deepEqual(ids(next), [2, 1]);
    assert.equal(next.lastSeq, 9000);
  });
});

describe("arrivals while the list is not live", () => {
  for (const [name, view] of [
    ["AC-3: scrolled away from the top", SCROLLED],
    ["AC-3: another request's detail open", DETAIL],
  ] as const) {
    test(`${name}: new arrivals wait in pending and the rows do not move`, () => {
      const s = loaded([item(3), item(2)]);
      const next = merge(s, head({ ingest_seq: 2 }), delta([item(5), item(4, { status_code: 503, error: true })]), view);
      assert.deepEqual(ids(next), [3, 2], "nothing above the row under the pointer or focus");
      assert.equal(newCount(next), 2, "the indicator reads 2 new requests");
      assert.deepEqual(next.arrived, { count: 2, errors: 1 });
      // A held arrival that changes again is held once, at its latest version.
      const again = merge(next, head({ ingest_seq: 3 }), delta([item(5, { counts: { queries: 1, outbound: 0, logs: 0, exceptions: 0 } }, 3)]), view);
      assert.equal(newCount(again), 2);
      assert.equal(again.pending.find((p) => p.request.id === idOf(5))?.request.counts.queries, 1);
      assert.deepEqual(again.arrived, { count: 0, errors: 0 }, "an update to a held arrival is not a new arrival");
    });
  }

  test("AC-3: shown rows still update in place while scrolled away, and unmatched ones still leave", () => {
    const s = loaded([item(3), item(2), item(1)]);
    const next = merge(s, head({ ingest_seq: 2 }), delta([item(2, { status_code: 404 }, 2)], [idOf(1)]), SCROLLED);
    assert.deepEqual(ids(next), [3, 2]);
    assert.equal(next.rows.get(idOf(2))?.request.status_code, 404);
  });

  test("AC-3: activating the indicator applies the held rows on top, marked new", () => {
    const s = merge(loaded([item(3), item(2)]), head({ ingest_seq: 2 }), delta([item(5), item(4)]), SCROLLED);
    const shown = release(s, head({ ingest_seq: 2 }));
    assert.deepEqual(ids(shown), [5, 4, 3, 2]);
    assert.equal(newCount(shown), 0);
    assert.deepEqual([...shown.fresh].map((id) => parseInt(id, 16)).sort(), [4, 5]);
  });

  test("AC-3: back at the top, the next tick applies what was held", () => {
    const s = merge(loaded([item(3)]), head({ ingest_seq: 2 }), delta([item(4)]), SCROLLED);
    assert.deepEqual(ids(merge(s, head({ ingest_seq: 2 }), undefined, LIVE)), [4, 3]);
  });

  test("held arrivals that outgrow the page reload the first page when shown", () => {
    let s = loaded([item(1)]);
    const many = Array.from({ length: MAX_ROWS + 10 }, (_, i) => item(MAX_ROWS + 20 - i));
    s = merge(s, head({ ingest_seq: 2 }), delta(many), SCROLLED);
    assert.equal(s.pending.length, MAX_ROWS, "pending is bounded too");
    assert.equal(s.overflow, true);
    const shown = release(s, head({ ingest_seq: 2 }));
    assert.equal(shown.needsFirstPage, true);
    assert.equal(shown.pending.length, 0);
  });
});

describe("pause", () => {
  test("AC-4: paused, nothing moves: arrivals are counted, and changes, removals and evictions are held", () => {
    const s = loaded([item(3), item(2), item(1)]);
    const h = head({ ingest_seq: 2, oldest_started_at: T0 + 2e9 }); // item 1 was pruned
    const next = merge(s, h, delta([item(5), item(4), item(3, { status_code: 500, error: true }, 2)], [idOf(2)]), PAUSED);
    assert.deepEqual(ids(next), [3, 2, 1], "the list does not move");
    assert.equal(next.rows.get(idOf(3)), s.rows.get(idOf(3)), "even in-place changes wait");
    assert.equal(newCount(next), 2, "the control reads Resume live · 2 new");
    assert.equal(next.lastSeq, 2, "the delta was taken, so it is not fetched again");

    const resumed = release(next, h);
    assert.deepEqual(ids(resumed), [5, 4, 3], "resuming applies the arrivals, the change, the removal and the eviction");
    assert.equal(resumed.rows.get(idOf(3))?.request.status_code, 500);
    assert.equal(newCount(resumed), 0);
  });

  test("AC-4: a row unmatched and then matched again while paused comes back at its latest version", () => {
    const s = loaded([item(2), item(1)]);
    let p = merge(s, head({ ingest_seq: 2 }), delta([], [idOf(2)]), PAUSED);
    p = merge(p, head({ ingest_seq: 3 }), delta([item(2, { path: "/again" }, 3)]), PAUSED);
    const resumed = release(p, head({ ingest_seq: 3 }));
    assert.deepEqual(ids(resumed), [2, 1]);
    assert.equal(resumed.rows.get(idOf(2))?.request.path, "/again");
  });

  test("AC-6: a clear still empties a paused list", () => {
    const s = loaded([item(2), item(1)]);
    const next = merge(s, head({ ingest_seq: 3, clear_epoch: 1, count: 0, oldest_started_at: null }), undefined, PAUSED);
    assert.equal(next.order.length, 0);
  });
});

describe("clears and evictions", () => {
  test("AC-6: a new clear_epoch (rewynd clear, MCP clear, TUI c) empties the list and starts again", () => {
    const s = loaded([item(2), item(1)]);
    const next = merge(s, head({ ingest_seq: 3, clear_epoch: 1, count: 0, oldest_started_at: null }), undefined, LIVE);
    assert.equal(next.order.length, 0);
    assert.equal(next.needsFirstPage, false, "an empty buffer has no page to fetch");
    assert.equal(next.clearEpoch, 1);
    const refilled = merge(next, head({ ingest_seq: 4, clear_epoch: 1, count: 1 }), delta([item(9)]), LIVE);
    assert.deepEqual(ids(refilled), [9], "the next request after the clear appears");
  });

  test("AC-6: a clear followed at once by new requests resets and fetches the first page", () => {
    const s = loaded([item(2), item(1)]);
    const next = merge(s, head({ ingest_seq: 5, clear_epoch: 1, count: 3 }), undefined, LIVE);
    assert.equal(next.order.length, 0);
    assert.equal(next.needsFirstPage, true);
  });

  test("AC-6: a v0.2.1 CLI clear, which leaves clear_epoch alone, empties the list by its count of 0", () => {
    const s = loaded([item(2), item(1)]);
    const next = merge(s, head({ ingest_seq: 1, count: 0, oldest_started_at: null }), undefined, LIVE);
    assert.equal(next.order.length, 0);
  });

  test("AC-6: a v0.2.1 CLI clear seen only after new requests evicts every older row by oldest_started_at", () => {
    const s = loaded([item(2), item(1)]);
    const next = merge(s, head({ ingest_seq: 2, count: 1, oldest_started_at: T0 + 9e9 }), delta([item(9)]), LIVE);
    assert.deepEqual(ids(next), [9]);
  });

  test("AC-6: rows the prune loop evicted leave by oldest_started_at, and nothing older is left to load", () => {
    const s = loaded([item(4), item(3), item(2), item(1)], head(), "x");
    assert.equal(s.hasOlder, true);
    const next = merge(s, head({ oldest_started_at: T0 + 3e9 }), undefined, SCROLLED);
    assert.deepEqual(ids(next), [4, 3]);
    assert.equal(next.hasOlder, false);
    assert.equal(olderToken(next), null);
  });

  test("held arrivals that were pruned before they were shown are dropped", () => {
    const s = merge(loaded([item(9)]), head({ ingest_seq: 2 }), delta([item(5)]), SCROLLED);
    assert.equal(newCount(merge(s, head({ ingest_seq: 2, oldest_started_at: T0 + 6e9 }), undefined, SCROLLED)), 0);
  });

  test("another database or an ingest_seq that went back resets the list", () => {
    const s = loaded([item(2)], head({ ingest_seq: 9 }));
    assert.equal(merge(s, head({ ingest_seq: 9, db_id: "ffffffffffffffff" }), undefined, LIVE).order.length, 0);
    assert.equal(merge(s, head({ ingest_seq: 3 }), undefined, LIVE).order.length, 0);
  });
});

describe("at most 5,000 rows", () => {
  const many = (from: number, n: number) => Array.from({ length: n }, (_, i) => item(from - i));

  test("AC-8: arrivals past 5,000 rows push the oldest out, and the list ends with load older", () => {
    const s = loaded(many(MAX_ROWS, MAX_ROWS), head({ count: 9000 }), `${T0 + 1e9}.${idOf(1)}`);
    const next = merge(s, head({ ingest_seq: 2, count: 9003 }), delta([item(MAX_ROWS + 3), item(MAX_ROWS + 2), item(MAX_ROWS + 1)]), LIVE);
    assert.equal(next.order.length, MAX_ROWS);
    assert.equal(next.rows.size, MAX_ROWS);
    assert.deepEqual(ids(next).slice(0, 3), [MAX_ROWS + 3, MAX_ROWS + 2, MAX_ROWS + 1]);
    assert.equal(ids(next).at(-1), 4, "rows 3, 2 and 1 left");
    assert.equal(next.hasOlder, true);
    const token = olderToken(next)!;
    const [startedAt, id] = token.split(".");
    assert.equal(id, idOf(4), "load older continues below the new last row");
    assert.ok(BigInt(startedAt!) > BigInt(T0 + 4e9), "from just above it, so no row is skipped");
    assert.ok(BigInt(startedAt!) - BigInt(T0 + 4e9) <= 512n);
  });

  test("AC-8: load older appends the next page; at the cap the window slides down and leaves the newest", () => {
    const s = loaded(many(MAX_ROWS + 200, MAX_ROWS), head({ count: 9000 }), "tok-1");
    assert.equal(olderToken(s), "tok-1", "the server's own token while the last row is the one it was issued after");
    const older = applyOlder(s, page(many(200, 200), "tok-2"));
    assert.equal(older.order.length, MAX_ROWS);
    assert.equal(ids(older)[0], MAX_ROWS, "the newest 200 made room");
    assert.equal(ids(older).at(-1), 1);
    assert.equal(older.atHead, false);
    assert.equal(olderToken(older), "tok-2");
    // Away from the newest, arrivals wait even at the top, and showing them reloads the first page.
    const arrived = merge(older, head({ ingest_seq: 2, count: 9001 }), delta([item(MAX_ROWS + 500)]), LIVE);
    assert.equal(newCount(arrived), 1);
    assert.equal(release(arrived, head({ ingest_seq: 2, count: 9001 })).needsFirstPage, true);
  });

  test("load older below the cap appends and keeps the newest", () => {
    const s = loaded(many(10, 5), head({ count: 10 }), "tok");
    const older = applyOlder(s, page([item(6), item(5), item(4)], null));
    assert.deepEqual(ids(older), [10, 9, 8, 7, 6, 5, 4]);
    assert.equal(older.atHead, true);
    assert.equal(older.hasOlder, false);
  });

  test("a page that repeats rows from just above the last one adds each row once", () => {
    const s = loaded([item(3), item(2)], head(), "tok");
    assert.deepEqual(ids(applyOlder(s, page([item(2), item(1)]))), [3, 2, 1]);
  });

  test("an arrival that sorts below the last loaded row while older rows are not loaded waits for its page", () => {
    const s = loaded([item(30), item(20)], head(), "tok");
    assert.deepEqual(ids(merge(s, head({ ingest_seq: 2 }), delta([item(10)]), LIVE)), [30, 20]);
  });

  test("the keyset token is the Go handler's next_before format: <started_at>.<id> of the page's last row", () => {
    const p = goldenPage("requests-page.json");
    const last = p.items.at(-1)!.request;
    assert.equal(p.next_before, `${BigInt(last.started_at)}.${last.id}`);
  });
});

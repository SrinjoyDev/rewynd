// The open detail's state (REWYND-021 AC-2, AC-8, AC-9): loading by id with problems null as [],
// the ETag refresh on each head change (304 changes nothing; 200 merges and keeps collapse,
// selection and find, and says what it added), one fetch in flight, no fetch while the core does
// not answer and one at once when it comes back, eviction by a 404, a clear_epoch change, an empty
// buffer or pruning past the request, and the state REWYND-022 and 023 build on: matches(),
// registerSection(), detailBlockedReason.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { afterEach, beforeEach, describe, test } from "node:test";
import { fileURLToPath } from "node:url";
import { ApiError, type Versioned } from "../../src/api/client.ts";
import { decodeRequestDetail, type Head, type RequestDetail } from "../../src/api/types.ts";
import { connection, head, reconnectEpoch } from "../../src/state/connection.ts";
import {
  clearFind,
  closeDetail,
  collapsed,
  describeUpdate,
  detail,
  detailBlockedReason,
  type DetailDeps,
  escapeDetail,
  EVICTED_REASON,
  evicted,
  find,
  FIND_DEBOUNCE_MS,
  findDraft,
  matches,
  missing,
  openDetail,
  registerSection,
  sectionElement,
  selectedSpan,
  serviceFilter,
  status,
  typeFind,
  updated,
  UPDATED_MS,
} from "../../src/state/detail.ts";

const raw = JSON.parse(readFileSync(resolve(fileURLToPath(import.meta.url), "../../../../../core/internal/ui/testdata/request.json"), "utf8")) as Record<string, unknown>;
const golden = decodeRequestDetail(raw);
const FULL = golden.request.id;

/** A later version of the golden: seq, and more logs. */
function version(seq: number, logs = golden.request.counts.logs): RequestDetail {
  return { ...golden, updated_seq: seq, request: { ...golden.request, counts: { ...golden.request.counts, logs } } };
}

type Call = { path: string; etag: string | null; signal: AbortSignal; resolve: (v: Versioned<RequestDetail>) => void; reject: (e: unknown) => void };

function fake() {
  const calls: Call[] = [];
  const timers = new Map<number, { fn: () => void; ms: number }>();
  let id = 0;
  const deps: DetailDeps = {
    fetch: (path, etag, signal) => new Promise((resolve, reject) => calls.push({ path, etag, signal, resolve, reject })),
    setTimer: (fn, ms) => {
      timers.set(++id, { fn, ms });
      return id;
    },
    clearTimer: (i) => void timers.delete(i as number),
  };
  const fire = (ms: number) => {
    for (const [k, t] of [...timers]) if (t.ms === ms) {
      timers.delete(k);
      t.fn();
    }
  };
  return { calls, timers, deps, fire };
}

const settle = () => new Promise((r) => setImmediate(r));
const ok = (v: RequestDetail, etag = `"u${v.updated_seq}"`): Versioned<RequestDetail> => ({ notModified: false, value: v, etag });
const notModified: Versioned<RequestDetail> = { notModified: true };
const notFound = () => new ApiError("http", "No request has that id.", 404, { type: "urn:rewynd:problem:not-found", title: "Not found", status: 404, detail: "No request has that id." });

let seq = 0;
function mkHead(o: Partial<Head> = {}): Head {
  return {
    api_version: 1,
    build_id: "b",
    db_id: "0123456789abcdef",
    ingest_seq: 1,
    clear_epoch: 0,
    count: 5,
    capacity: 1000,
    oldest_started_at: golden.request.started_at - 1e9,
    newest_started_at: golden.request.started_at + 1e9,
    cursor: `rc1.0123456789abcdef.${++seq}`,
    ...o,
  };
}

beforeEach(() => {
  connection.value = "live";
  head.value = null;
  reconnectEpoch.value = 0;
});
afterEach(() => closeDetail());

/** open opens the golden's detail and answers its first fetch. */
async function open(f: ReturnType<typeof fake>, id = "bbbb0000"): Promise<void> {
  openDetail(id, f.deps);
  assert.equal(f.calls.length, 1);
  f.calls[0]!.resolve(ok(golden));
  await settle();
}

describe("opening a detail", () => {
  test("AC-2: the detail loads by the id in the address; problems the API sends as null are []", async () => {
    const f = fake();
    openDetail("bbbb0000", f.deps);
    assert.equal(status.value, "loading");
    assert.deepEqual([f.calls[0]!.path, f.calls[0]!.etag], ["/api/v1/requests/bbbb0000", null]);
    f.calls[0]!.resolve(ok(decodeRequestDetail({ ...raw, problems: null })));
    await settle();
    assert.equal(status.value, "ready");
    assert.deepEqual(detail.value!.problems, []);
  });

  test("an initial 404 or 409 is a missing request, with its Problem; an id that is not 4 to 32 hex characters asks nothing", async () => {
    const f = fake();
    openDetail("abcd1234", f.deps);
    const err = notFound();
    f.calls[0]!.reject(err);
    await settle();
    assert.equal(status.value, "missing");
    assert.equal(missing.value, err.problem);
    closeDetail();
    const g = fake();
    openDetail("abcd", g.deps);
    g.calls[0]!.reject(new ApiError("http", "ambiguous", 409, { type: "urn:rewynd:problem:ambiguous-id", title: "Ambiguous", status: 409, detail: "ambiguous", candidates: [] }));
    await settle();
    assert.equal(status.value, "missing");
    closeDetail();
    const h = fake();
    for (const bad of ["xyz", "abc", "<script>", "a".repeat(33)]) {
      openDetail(bad, h.deps);
      assert.equal(status.value, "missing", bad);
      closeDetail();
    }
    assert.equal(h.calls.length, 0);
  });

  test("the same request under its short id stays open as it is: the address is shortened without a refetch", async () => {
    const f = fake();
    await open(f, FULL);
    collapsed.value = new Set(["b000000000000001"]);
    openDetail(golden.short_id, f.deps);
    assert.equal(f.calls.length, 1);
    assert.equal(detail.value, golden);
    assert.deepEqual([...collapsed.value], ["b000000000000001"]);
  });
});

describe("AC-9: refresh", () => {
  test("each head change refetches by the full id with If-None-Match; a 304 changes nothing; the same head asks nothing", async () => {
    const f = fake();
    await open(f);
    head.value = mkHead({ ingest_seq: 2 });
    assert.deepEqual([f.calls[1]!.path, f.calls[1]!.etag], [`/api/v1/requests/${FULL}`, '"u1"']);
    f.calls[1]!.resolve(notModified);
    await settle();
    assert.equal(detail.value, golden);
    assert.equal(updated.value, null);
    head.value = mkHead({ ingest_seq: 2 });
    assert.equal(f.calls.length, 2, "a head that did not move asks nothing");
    head.value = mkHead({ ingest_seq: 3 });
    assert.equal(f.calls.length, 3);
  });

  test("a 200 merges the newer version, keeps collapse, selection, find and filter, and says what it added; the marker goes after 10 s", async () => {
    const f = fake();
    await open(f);
    collapsed.value = new Set(["b000000000000002"]);
    selectedSpan.value = "b000000000000003";
    find.value = "charge";
    serviceFilter.value = "billing";
    head.value = mkHead({ ingest_seq: 2 });
    f.calls[1]!.resolve(ok(version(2, golden.request.counts.logs + 1)));
    await settle();
    assert.equal(detail.value!.updated_seq, 2);
    assert.equal(updated.value!.text, "Updated · 1 new log");
    assert.deepEqual([[...collapsed.value], selectedSpan.value, find.value, serviceFilter.value], [["b000000000000002"], "b000000000000003", "charge", "billing"]);
    head.value = mkHead({ ingest_seq: 3 });
    assert.equal(f.calls[2]!.etag, '"u2"');
    f.fire(UPDATED_MS);
    assert.equal(updated.value, null);
  });

  test("one fetch is in flight at a time: a head that moves meanwhile is fetched once it lands", async () => {
    const f = fake();
    await open(f);
    head.value = mkHead({ ingest_seq: 2 });
    head.value = mkHead({ ingest_seq: 3 });
    assert.equal(f.calls.length, 2);
    f.calls[1]!.resolve(notModified);
    await settle();
    assert.equal(f.calls.length, 3);
  });

  test("while the core does not answer nothing is fetched; when the same core is back (reconnectEpoch) it is fetched at once", async () => {
    const f = fake();
    await open(f);
    connection.value = "offline";
    head.value = mkHead({ ingest_seq: 2 });
    assert.equal(f.calls.length, 1);
    assert.equal(detailBlockedReason.value, "The core is not running");
    connection.value = "live";
    reconnectEpoch.value++;
    assert.equal(f.calls.length, 2);
    assert.equal(detailBlockedReason.value, null);
  });

  test("a failed refetch (the network, a 503) keeps the detail; the next head asks again", async () => {
    const f = fake();
    await open(f);
    head.value = mkHead({ ingest_seq: 2 });
    f.calls[1]!.reject(new ApiError("network", "down"));
    await settle();
    assert.equal(detail.value, golden);
    assert.equal(evicted.value, false);
    head.value = mkHead({ ingest_seq: 3 });
    assert.equal(f.calls.length, 3);
  });
});

describe("AC-9: eviction", () => {
  test("a 404 on a refetch marks the request evicted, keeps its content, gives the reason, and nothing is fetched for it again", async () => {
    const f = fake();
    await open(f);
    head.value = mkHead({ ingest_seq: 2 });
    f.calls[1]!.reject(notFound());
    await settle();
    assert.equal(evicted.value, true);
    assert.equal(detail.value, golden);
    assert.equal(detailBlockedReason.value, EVICTED_REASON);
    assert.equal(EVICTED_REASON, "This request was evicted from the buffer");
    head.value = mkHead({ ingest_seq: 9 });
    reconnectEpoch.value++;
    assert.equal(f.calls.length, 2);
  });

  for (const [what, h] of [
    ["the buffer cleared (clear_epoch moved)", { clear_epoch: 1 }],
    ["the buffer emptied (a v0.2.1 clear moves no clear_epoch)", { count: 0, oldest_started_at: null }],
    ["pruned past it (it started before the oldest request kept)", { oldest_started_at: golden.request.started_at + 1e9 }],
  ] as const) {
    test(`a head showing ${what} marks it evicted without a fetch`, async () => {
      const f = fake();
      head.value = mkHead();
      await open(f);
      head.value = mkHead({ ingest_seq: 2, ...h });
      assert.equal(evicted.value, true);
      assert.equal(detail.value, golden);
      assert.equal(f.calls.length, 1);
    });
  }

  test("the request still being the oldest one kept is not evicted", async () => {
    const f = fake();
    await open(f);
    head.value = mkHead({ ingest_seq: 2, oldest_started_at: golden.request.started_at });
    assert.equal(evicted.value, false);
  });
});

describe("what REWYND-022 and 023 build on", () => {
  test("detailBlockedReason: evicted first, else the core's reason, else null", async () => {
    const f = fake();
    await open(f);
    assert.equal(detailBlockedReason.value, null);
    connection.value = "stale";
    assert.equal(detailBlockedReason.value, "rewynd was updated — reload to use the new version");
    evicted.value = true;
    assert.equal(detailBlockedReason.value, EVICTED_REASON);
  });

  test("AC-8: matches() is the find (case-insensitive) and the service filter, as the sections apply them", () => {
    assert.deepEqual(matches("SELECT 1", "api"), { found: true, inService: true });
    find.value = "orders";
    serviceFilter.value = "billing";
    assert.deepEqual(matches("INSERT INTO Orders", "billing"), { found: true, inService: true });
    assert.deepEqual(matches("SELECT 1", "api"), { found: false, inService: false });
    assert.deepEqual(matches("orders", undefined), { found: true, inService: false });
  });

  test("registerSection makes an element a target until it is dropped", () => {
    const el = {} as HTMLElement;
    const drop = registerSection("exception:exc_1", el);
    assert.equal(sectionElement("exception:exc_1"), el);
    drop();
    assert.equal(sectionElement("exception:exc_1"), null);
  });

  test("AC-8: the find applies 120 ms after the last keystroke, at most 200 characters; clearing it is at once", async () => {
    const f = fake();
    await open(f);
    typeFind("ord");
    typeFind("orders");
    assert.deepEqual([findDraft.value, find.value], ["orders", ""]);
    f.fire(FIND_DEBOUNCE_MS);
    assert.equal(find.value, "orders");
    typeFind("x".repeat(300));
    assert.equal(findDraft.value.length, 200);
    clearFind();
    assert.deepEqual([findDraft.value, find.value], ["", ""]);
  });

  test("Esc closes the span's attributes first, and only then the detail", () => {
    selectedSpan.value = "b000000000000001";
    assert.equal(escapeDetail(), true);
    assert.equal(selectedSpan.value, null);
    assert.equal(escapeDetail(), false);
  });

  test("closing the detail lets its data, collapse, find and filter go", async () => {
    const f = fake();
    await open(f);
    find.value = "x";
    collapsed.value = new Set(["a"]);
    closeDetail();
    assert.deepEqual([detail.value, find.value, collapsed.value.size, status.value], [null, "", 0, "idle"]);
    assert.equal(f.calls[0]!.signal.aborted, false, "a settled fetch is left as it was");
  });
});

describe("the updated marker's words", () => {
  test("say what grew: spans, logs, exceptions; 'Updated' alone when only values changed", () => {
    const more = { ...golden, updated_seq: 2, request: { ...golden.request, spans: [...golden.request.spans!, golden.request.spans![0]!, golden.request.spans![0]!], counts: { ...golden.request.counts, logs: 3, exceptions: 2 } } };
    assert.equal(describeUpdate(golden, more), "Updated · 2 new spans · 2 new logs · 1 new exception");
    assert.equal(describeUpdate(golden, version(2)), "Updated");
  });
});

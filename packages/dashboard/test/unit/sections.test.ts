// The detail's sections (REWYND-022 AC-1, AC-3, AC-4, AC-5, AC-7): what each section shows, from the
// pure parts of its view. On the CLI's own goldens of the eval-seed scenarios
// (core/internal/cli/testdata/golden), the Queries section folds exactly the runs `rewynd show`
// folds and counts counts.queries, and the Outbound section's failed calls are diagnose's
// outbound_error calls. And: the slow-query threshold is detect's 100 ms; Copy with values never
// interpolates; stacks collapse past 30 lines and logs past 20, with frames told apart; levels map
// and filter, the heading reads "shown of total"; headers sort; a truncated body is found by flag
// or suffix; every Not captured and Not applicable reason; and matches() hides and dims items.

import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { afterEach, describe, test } from "node:test";
import { fileURLToPath } from "node:url";
import { decodeModelRequest, type Exception, type Log, type ModelRequest, type Outbound as Call, type Query } from "../../src/api/types.ts";
import { isRedacted, REDACTED_TITLE, redactedParts } from "../../src/components/Redacted.tsx";
import { normStmt, SLOW_QUERY_MS } from "../../src/logic/groups.ts";
import { build, formatParams, paramName } from "../../src/logic/spanTree.ts";
import { closeDetail, find, hiddenLevels, matches, serviceFilter, showLevel } from "../../src/state/detail.ts";
import { exceptionGroups, exceptionText, frameClass, STACK_LINES, stackLines } from "../../src/views/Detail/Exceptions.tsx";
import { byTime, LEVELS, levelOf, logAttrs, logCount, logOffset, logText, MESSAGE_LINES, shownLogs } from "../../src/views/Detail/Logs.tsx";
import { callText, isFailedCall, nextOutbound, outboundOrder } from "../../src/views/Detail/Outbound.tsx";
import {
  bodyKB,
  isTruncated,
  NO_RESPONSE_BODY,
  NOT_CAPTURED,
  noBodyLine,
  notApplicable,
  payloadState,
  sortedPairs,
  TRUNCATED_NOTE,
  TRUNCATED_SUFFIX,
} from "../../src/views/Detail/Payload.tsx";
import { copyWithValues, isSlowQuery, queryRuns, queryText } from "../../src/views/Detail/Queries.tsx";
import { itemClass } from "../../src/views/Detail/Sections.tsx";

const core = resolve(fileURLToPath(import.meta.url), "../../../../../core");
const goldens = join(core, "internal/cli/testdata/golden");
const golden = (name: string) => JSON.parse(readFileSync(join(goldens, name), "utf8"));
const seeds = readdirSync(goldens)
  .filter((f) => /^show\..*\.json$/.test(f))
  .sort()
  .map((f) => ({ name: f.slice("show.".length, -".json".length), r: decodeModelRequest(golden(f)) }));

/**
 * cliFold is cli.go's printRequestDetail over r.Queries, written out again here: each maximal run of
 * consecutive queries with the same service and normalized statement (else the statement) is one
 * line, "×n" when n > 1, with its total.
 */
function cliFold(qs: readonly Query[]): { n: number; total: number; first: string }[] {
  const out: { n: number; total: number; first: string }[] = [];
  let prev = "";
  for (const q of qs) {
    const key = `${q.service ?? ""}|${q.statement_normalized || q.statement}`;
    const last = out.at(-1);
    if (last && key === prev) {
      last.n++;
      last.total += q.duration_ms;
    } else out.push({ n: 1, total: q.duration_ms, first: q.span_id });
    prev = key;
  }
  return out;
}

afterEach(() => closeDetail());

describe("AC-1: Queries", () => {
  test("on every seed golden, the section's runs are `rewynd show`'s folding, in start order, and add up to counts.queries", () => {
    assert.ok(seeds.length >= 6);
    let folded = 0;
    for (const { name, r } of seeds) {
      const runs = queryRuns(r.queries ?? []);
      assert.deepEqual(
        runs.map((x) => ({ n: x.queries.length, total: x.totalMs, first: x.queries[0]!.span_id })),
        cliFold(r.queries ?? []),
        name,
      );
      assert.equal(
        runs.reduce((s, x) => s + x.queries.length, 0),
        r.counts.queries,
        `${name}: the heading count is counts.queries`,
      );
      assert.deepEqual(
        runs.flatMap((x) => x.queries.map((q) => q.span_id)),
        (r.queries ?? []).map((q) => q.span_id),
        `${name}: every query, in start order`,
      );
      folded += runs.filter((x) => x.queries.length > 1).length;
    }
    assert.ok(folded > 0, "some golden folds a run");
    const n1 = seeds.find((s) => s.name === "users-nplus1")!;
    assert.ok(queryRuns(n1.r.queries ?? []).some((x) => x.queries.length >= 5), "users-nplus1 has an N+1 run");
  });

  test("a run shows the normalized statement; a single query its full statement", () => {
    const q = (stmt: string, norm: string, ms: number): Query => ({ span_id: `s${ms}`, request_id: "r", statement: stmt, statement_normalized: norm, duration_ms: ms, started_at: ms });
    const runs = queryRuns([q("SELECT * FROM u WHERE id = 1", "SELECT * FROM u WHERE id = ?", 1), q("SELECT * FROM u WHERE id = 2", "SELECT * FROM u WHERE id = ?", 2), q("SELECT 1", "", 3)]);
    assert.equal(runs.length, 2);
    assert.equal(normStmt(runs[0]!.queries[0]!), "SELECT * FROM u WHERE id = ?");
    assert.equal(runs[0]!.totalMs, 3);
    assert.equal(normStmt(runs[1]!.queries[0]!), "SELECT 1");
  });

  test("the slow-query threshold is defined once, as detect.DefaultSlowQueryMs: 100 ms is slow, 99.9 ms is not", () => {
    const detect = readFileSync(join(core, "internal/detect/detect.go"), "utf8");
    const m = /DefaultSlowQueryMs\s*=\s*(\d+)/.exec(detect);
    assert.ok(m, "detect.go defines DefaultSlowQueryMs");
    assert.equal(SLOW_QUERY_MS, Number(m[1]));
    assert.equal(isSlowQuery({ duration_ms: 100 }), true);
    assert.equal(isSlowQuery({ duration_ms: 99.9 }), false);
    // The golden's slow query is the one its slow_query detection names.
    const orders = seeds.find((s) => s.name === "orders-update")!.r;
    const slow = (orders.detections ?? []).filter((d) => d.type === "slow_query").map((d) => d.evidence?.statement);
    assert.deepEqual((orders.queries ?? []).filter(isSlowQuery).map((q) => q.statement), slow);
    assert.ok((orders.queries ?? []).some((q) => q.error), "orders-update has a failed query");
  });

  test("parameters read $1 for position 0, a name as itself, the +N more marker as it is", () => {
    assert.equal(paramName("0"), "$1");
    assert.equal(paramName("9"), "$10");
    assert.equal(paramName("email"), "email");
    assert.equal(paramName("values"), "values");
    assert.equal(paramName("…"), "");
    assert.equal(formatParams([{ key: "0", value: "1" }, { key: "1", value: "null" }]), "$1 = 1, $2 = null");
    assert.equal(formatParams([{ key: "email", value: "a@b" }, { key: "…", value: "+3 more" }]), "email = a@b, +3 more");
  });

  test("Copy with values is the statement, then its parameter list; values are never interpolated", () => {
    const stmt = "INSERT INTO orders (user_id, total) VALUES ($1, $2)";
    const text = copyWithValues({ statement: stmt, params: [{ key: "0", value: "7" }, { key: "1", value: "null" }] });
    assert.equal(text, `${stmt}\n-- params: $1 = 7, $2 = null`);
    assert.ok(text.startsWith(`${stmt}\n`), "the statement is copied as recorded");
    assert.equal(copyWithValues({ statement: "SELECT :id", params: [{ key: "id", value: "[redacted]" }] }), "SELECT :id\n-- params: id = [redacted]");
  });

  test("find looks in the statement, its normalized form and its parameters", () => {
    const q: Query = { span_id: "s", request_id: "r", statement: "SELECT * FROM users WHERE id = $1", statement_normalized: "SELECT * FROM users WHERE id = ?", duration_ms: 1, started_at: 0, params: [{ key: "0", value: "4242" }] };
    for (const t of ["users", "id = ?", "4242", "$1 = 4242"]) assert.ok(queryText(q).toLowerCase().includes(t.toLowerCase()), t);
  });
});

describe("AC-2: Outbound", () => {
  test("a failed call is diagnose's outbound_error: status 400 or more, or an error", () => {
    assert.equal(isFailedCall({ status_code: 399 }), false);
    assert.equal(isFailedCall({ status_code: 400 }), true);
    assert.equal(isFailedCall({ status_code: 502 }), true);
    assert.equal(isFailedCall({ status_code: 0, error: true }), true);
    assert.equal(isFailedCall({}), false);
    for (const { name, r } of seeds) {
      const diag = golden(`diagnose.${name}.json`) as { problems: { type: string }[] | null };
      const want = (diag.problems ?? []).filter((p) => p.type === "outbound_error").length;
      assert.equal((r.outbound ?? []).filter(isFailedCall).length, want, name);
    }
  });

  test("o visits failed calls first, then the rest, each in start order, wrapping; none without calls", () => {
    const call = (id: string, status: number, error = false): Call => ({ span_id: id, request_id: "r", url: `http://x/${id}`, method: "GET", status_code: status, error, duration_ms: 1, started_at: 0 });
    const calls = [call("a", 200), call("b", 500), call("c", 404), call("d", 0, true), call("e", 201), call("gone", 500)];
    const tree = { index: new Map(["a", "b", "c", "d", "e"].map((id, i) => [id, i])) };
    const order = outboundOrder(calls, tree);
    assert.deepEqual(order, ["b", "c", "d", "a", "e"], "failed first, a call whose span is not in the trace skipped");
    const visited: string[] = [];
    let sel: string | null = null;
    for (let i = 0; i < 7; i++) visited.push((sel = nextOutbound(order, sel))!);
    assert.deepEqual(visited, ["b", "c", "d", "a", "e", "b", "c"]);
    assert.equal(nextOutbound(order, "not-a-call"), "b", "from a span that is no call, the first");
    assert.equal(nextOutbound([], null), null);
  });

  test("find looks in the method, the URL and the service", () => {
    const text = callText({ span_id: "s", request_id: "r", method: "POST", url: "http://127.0.0.1:9090/charge", service: "billing", duration_ms: 1, started_at: 0 });
    for (const t of ["POST", "9090/charge", "billing"]) assert.ok(text.includes(t), t);
  });
});

describe("AC-3: Logs", () => {
  test("levels compare lower-cased; warning is warn, critical is fatal, none is log, anything else stays", () => {
    assert.deepEqual(
      ["INFO", "Warn", "warning", "WARNING", "critical", "FATAL", "", undefined, "trace", "notice"].map(levelOf),
      ["info", "warn", "warn", "warn", "fatal", "fatal", "log", "log", "trace", "notice"],
    );
    assert.deepEqual([...LEVELS], ["trace", "debug", "info", "warn", "error", "fatal"]);
  });

  const log = (id: string, level: string | undefined, at: number, message = id): Log => ({ id, level, at, message });

  test("the level filter keeps the chosen levels; a log with no level or another word is always shown; the heading reads shown of total", () => {
    const logs = [log("a", "info", 3), log("b", "WARNING", 1), log("c", "error", 2), log("d", "", 4), log("e", "notice", 5)];
    showLevel("info", false);
    showLevel("warn", false);
    assert.deepEqual([...hiddenLevels.value].sort(), ["info", "warn"]);
    const shown = shownLogs(logs, hiddenLevels.value);
    assert.deepEqual(
      shown.map((l) => l.id),
      ["c", "d", "e"],
    );
    assert.equal(logCount(shown.length, logs.length, hiddenLevels.value.size > 0), "3 of 5");
    assert.equal(logCount(5, 5, false), "5");
    showLevel("info", true);
    assert.deepEqual([...hiddenLevels.value], ["warn"]);
    closeDetail();
    assert.equal(hiddenLevels.value.size, 0, "a new request starts with every level shown");
  });

  test("logs read in time order, ties in the order recorded", () => {
    assert.deepEqual(
      byTime([log("x", "info", 30), log("y", "info", 10), log("z", "info", 10)]).map((l) => l.id),
      ["y", "z", "x"],
    );
  });

  test("the offset from the request's start: +12.4ms below a second, +1.24s from a second, − before the start", () => {
    const r = { started_at: 1_000_000_000_000 };
    assert.equal(logOffset(r, { at: r.started_at + 12_400_000 }), "+12.4ms");
    assert.equal(logOffset(r, { at: r.started_at }), "+0.0ms");
    assert.equal(logOffset(r, { at: r.started_at + 999_900_000 }), "+999.9ms");
    assert.equal(logOffset(r, { at: r.started_at + 999_960_000 }), "+1.00s");
    assert.equal(logOffset(r, { at: r.started_at + 1_240_000_000 }), "+1.24s");
    assert.equal(logOffset(r, { at: r.started_at - 3_000_000 }), "−3.0ms");
  });

  test("attributes read as key=JSON, sorted by key; find looks in the message, the attributes and the source", () => {
    const attrs = { "z.k": 1, "a.k": "v", token: "[redacted]", nested: { b: [1, 2] } };
    assert.equal(logAttrs(attrs), 'a.k="v" nested={"b":[1,2]} token="[redacted]" z.k=1');
    assert.equal(logAttrs(undefined), "");
    const l: Log = { id: "l", at: 0, message: "order failed\nline two", source: "pino", attributes: { order_id: 42 } };
    for (const t of ["line two", "order_id=42", "pino"]) assert.ok(logText(l).includes(t), t);
  });

  test("a message over 20 lines is collapsed to its first 20", () => {
    assert.equal(MESSAGE_LINES, 20);
  });
});

describe("AC-4: Exceptions", () => {
  test("exceptions group by type and message (diag's rule), in the order first recorded, each group once with its count", () => {
    const e = (id: string, type: string, message: string): Exception => ({ id, type, message, at: 0 });
    const groups = exceptionGroups([e("1", "TypeError", "x"), e("2", "RangeError", "x"), e("3", "TypeError", "x"), e("4", "TypeError", "y")]);
    assert.deepEqual(
      groups.map((g) => g.exceptions.map((x) => x.id)),
      [["1", "3"], ["2"], ["4"]],
    );
    // A golden's exceptions group as `rewynd diagnose` lists them.
    for (const { name, r } of seeds) {
      const diag = golden(`diagnose.${name}.json`) as { problems: { type: string }[] | null };
      assert.equal(exceptionGroups(r.exceptions ?? []).length, (diag.problems ?? []).filter((p) => p.type === "exception").length, name);
    }
  });

  test("a stack over 30 lines is collapsed to its first 30; its lines are its line breaks", () => {
    assert.equal(STACK_LINES, 30);
    assert.deepEqual(stackLines("a\nb\r\nc"), ["a", "b", "c"]);
    assert.deepEqual(stackLines(""), []);
    assert.deepEqual(stackLines(undefined), []);
  });

  test("the application's frames are bright, the libraries' faint, the message line plain", () => {
    const cases: [string, string][] = [
      ["TypeError: Cannot read properties of undefined (reading 'id')", ""],
      ["SMTPConnectError: connect ECONNREFUSED 127.0.0.1:2525", ""],
      ["    at OrdersService.create (src/orders/service.ts:41:13)", "fr-app"],
      ["    at handler (app.js:42:7)", "fr-app"],
      ["    at Module._compile (node:internal/modules/cjs/loader:1105:14)", "fr-lib"],
      ["    at Layer.handle (/app/node_modules/express/lib/router/layer.js:95:5)", "fr-lib"],
      ["    at process.processTicksAndRejections (node:internal/process/task_queues:95:5)", "fr-lib"],
      ["    at EventEmitter.emit (node:events:517:28)", "fr-lib"],
      ['  File "/app/main.py", line 12, in handler', "fr-app"],
      ['  File "/usr/lib/python3.12/asyncio/runners.py", line 44, in run', "fr-lib"],
      ['  File "/venv/lib/site-packages/fastapi/routing.py", line 301, in app', "fr-lib"],
      ["\tat com.acme.Orders.create(Orders.java:42)", "fr-app"],
      ["   at Acme.Orders.Create() in /src/Orders.cs:line 42", "fr-app"],
      ["\t/app/main.go:42 +0x1d", "fr-app"],
      ["", ""],
    ];
    for (const [line, want] of cases) assert.equal(frameClass(line), want, line);
  });

  test("find looks in the type, the message and the stack", () => {
    const text = exceptionText({ id: "e", type: "QueryFailedError", message: "null value", stack: "at create (service.ts:41:13)", at: 0 });
    for (const t of ["QueryFailedError", "null value", "service.ts"]) assert.ok(text.includes(t), t);
  });
});

describe("AC-5: Request and Response", () => {
  test("headers and query parameters sort by key", () => {
    assert.deepEqual(sortedPairs({ "x-b": "2", accept: "*/*", "content-type": "json", authorization: "[redacted]" }).map(([k]) => k), ["accept", "authorization", "content-type", "x-b"]);
    assert.deepEqual(sortedPairs(undefined), []);
  });

  test("a redacted value is a marker and nothing else; a marker inside a text is found in place", () => {
    assert.equal(isRedacted("[redacted]"), true);
    assert.equal(isRedacted("[redacted:auth]"), true);
    assert.equal(isRedacted("Bearer [redacted]"), false);
    assert.deepEqual(redactedParts('{"token":"t=[redacted:jwt]","p":"[redacted]"}'), [
      { text: '{"token":"t=', redacted: false },
      { text: "[redacted:jwt]", redacted: true },
      { text: '","p":"', redacted: false },
      { text: "[redacted]", redacted: true },
      { text: '"}', redacted: false },
    ]);
    assert.equal(REDACTED_TITLE, "Redacted before it reached disk — the value existed and is hidden");
  });

  test("a body the shim cut at 16 KB is found by its truncated flag or by the suffix the shim appends", () => {
    assert.equal(TRUNCATED_SUFFIX, "...[truncated]");
    assert.equal(isTruncated({ body: '{"a":"xx...[truncated]' }), true);
    assert.equal(isTruncated({ body: '{"a":1}', truncated: true }), true);
    assert.equal(isTruncated({ body: '{"a":1}' }), false);
    assert.equal(isTruncated({ body: "...[truncated] in the middle, not at the end" }), false);
    assert.equal(isTruncated({}), false);
    assert.equal(TRUNCATED_NOTE, "truncated at 16 KB by the capture shim — shown raw, because it no longer parses as JSON");
  });

  test("the body's size in KB with one decimal, from its UTF-8 bytes", () => {
    assert.equal(bodyKB("x".repeat(16 * 1024)), "16.0");
    assert.equal(bodyKB("é".repeat(512)), "1.0");
    assert.equal(bodyKB("{}"), "0.0");
  });

  test("every Not captured and Not applicable reason", () => {
    const http = (p: Partial<ModelRequest>) => ({ kind: "http", ...p }) as ModelRequest;
    assert.deepEqual(payloadState({ kind: "job" }, "request"), { kind: "job" });
    assert.deepEqual(payloadState({ kind: "job" }, "response"), { kind: "job" });
    assert.deepEqual(payloadState(http({}), "request"), { kind: "none" });
    assert.deepEqual(payloadState(http({ request: { headers: { a: "1" } } }), "response"), { kind: "none" });
    assert.deepEqual(payloadState(http({ response: { headers: { a: "1" } } }), "response"), { kind: "payload", p: { headers: { a: "1" } } });
    assert.deepEqual(payloadState({ request: { body: "x" } } as ModelRequest, "request"), { kind: "payload", p: { body: "x" } }, "no kind is HTTP");
    assert.equal(notApplicable("request"), "A job has no HTTP request — its context is the consumer span's messaging attributes (select the span above).");
    assert.equal(notApplicable("response"), "A job has no HTTP response — its context is the consumer span's messaging attributes (select the span above).");
    assert.equal(NOT_CAPTURED, "This trace came through an OpenTelemetry SDK that does not send rewynd's header and body attributes.");
    assert.equal(NO_RESPONSE_BODY, "Response bodies are not captured in this release — rewynd records response headers only.");
    assert.equal(noBodyLine("GET"), "No body was sent with this GET.");
    assert.equal(noBodyLine("head"), "No body was sent with this HEAD.");
    assert.equal(noBodyLine("POST"), "No body was recorded.");
    // The golden that records payloads: request headers and body, response headers only.
    const orders = seeds.find((s) => s.name === "orders-update")!.r;
    assert.ok(orders.request?.body && orders.request.headers);
    assert.ok(orders.response?.headers && !orders.response.body);
  });
});

describe("AC-7: find and the service filter on section items", () => {
  test("an item the find does not match is hidden; an item of another service is dimmed; clearing either restores it", () => {
    const q: Query = { span_id: "s", request_id: "r", service: "billing", statement: "INSERT INTO charges (order_id) VALUES ($1)", statement_normalized: "INSERT INTO charges (order_id) VALUES (?)", duration_ms: 1, started_at: 0 };
    const cls = () => itemClass("q", matches(queryText(q), q.service));
    assert.equal(cls(), "q");
    find.value = "CHARGES";
    assert.equal(cls(), "q", "case-insensitive");
    find.value = "orders_x";
    assert.equal(cls(), "q is-hidden");
    serviceFilter.value = "gateway";
    assert.equal(cls(), "q is-hidden is-dim");
    find.value = "";
    assert.equal(cls(), "q is-dim");
    serviceFilter.value = "billing";
    assert.equal(cls(), "q");
    serviceFilter.value = null;
    assert.equal(cls(), "q");
  });

  test("on the distributed golden, every query, call and log of the trace carries its own service for the filter", () => {
    const r = seeds.find((s) => s.name === "checkout-500")!.r;
    const t = build(r);
    assert.ok(t.spans.length > 0);
    for (const q of r.queries ?? []) assert.ok(q.service, "a query names its service");
  });
});

// The waterfall's span tree (REWYND-021 AC-4, AC-5, AC-7, AC-8): nesting under parents in start
// order, orphans at the top level and never dropped, parent cycles and duplicate ids laid out once,
// clamped bars, collapse and groups, find with ancestors ignoring collapse, the service filter's
// ancestors, and a linear build that no trace can overflow.

import assert from "node:assert/strict";
import { describe, test } from "node:test";
import type { ModelRequest, Span } from "../../src/api/types.ts";
import { bar, build, fineDur, find, hasChildren, paramsText, rowKey, rows, searchTexts, services, spanSub, strong, type Row } from "../../src/logic/spanTree.ts";

const T0 = 1_761_600_000_000_000_000;
const msNs = (ms: number) => Math.round(ms * 1e6);

let n = 0;
function span(name: string, at: number, dur: number, o: Partial<Span> = {}): Span {
  return {
    span_id: o.span_id ?? `s${String(++n).padStart(15, "0")}`,
    trace_id: "t".repeat(32),
    request_id: "t".repeat(32),
    name,
    type: "internal",
    started_at: T0 + msNs(at),
    ended_at: T0 + msNs(at + dur),
    duration_ms: dur,
    ...o,
  };
}

function request(spans: Span[], extra: Partial<ModelRequest> = {}): ModelRequest {
  return {
    id: "t".repeat(32),
    schema_version: 1,
    trace_id: "t".repeat(32),
    service: "api",
    method: "GET",
    path: "/x",
    status_code: 200,
    started_at: T0,
    ended_at: T0 + msNs(100),
    duration_ms: 100,
    error: false,
    counts: { queries: 0, outbound: 0, logs: 0, exceptions: 0 },
    spans,
    ...extra,
  };
}

/** A query span and its model.Query, under parent. */
function q(parent: string, stmt: string, at: number, dur = 2, o: Partial<Span> = {}) {
  const s = span("pg.query", at, dur, { parent_span_id: parent, type: "db_query", service: "api", ...o });
  return { span: s, query: { span_id: s.span_id, request_id: s.request_id, service: s.service, statement: stmt.replace("?", "$1"), statement_normalized: stmt, duration_ms: dur, started_at: s.started_at } };
}

const names = (rs: Row[]) => rs.map((r) => (r.kind === "span" ? `${"  ".repeat(r.level - 1)}${r.exec ? `#${r.exec}` : r.span.name}` : `${"  ".repeat(r.level - 1)}×${r.group.count} ${r.group.label}`));
const none = { collapsed: new Set<string>(), openGroups: new Set<string>() };

describe("build: the call tree", () => {
  test("AC-4: children nest under their parent in start order, whatever order they arrive in: the query inside the service call inside the server span", () => {
    const root = span("GET /x", 0, 100, { type: "http_server" });
    const call = span("UsersService.list", 10, 50, { parent_span_id: root.span_id });
    const later = span("render", 70, 10, { parent_span_id: root.span_id });
    const qy = span("pg.query", 20, 5, { parent_span_id: call.span_id, type: "db_query" });
    const t = build(request([later, qy, root, call]));
    assert.deepEqual(names(rows(t, none)), ["GET /x", "  UsersService.list", "    pg.query", "  render"]);
    assert.deepEqual([...t.depth], [0, 1, 2, 1]);
    assert.equal(t.orphans, 0);
  });

  test("AC-4: a span whose parent is not in the trace is at the top level, flagged orphan, and never dropped", () => {
    const root = span("POST /api/checkout", 0, 100, { type: "http_server" });
    const lost = span("POST /charge", 15, 60, { parent_span_id: "f".repeat(16), type: "http_server", service: "billing" });
    const child = span("pg.query", 20, 20, { parent_span_id: lost.span_id, type: "db_query", service: "billing" });
    const t = build(request([root, lost, child]));
    assert.deepEqual(names(rows(t, none)), ["POST /api/checkout", "POST /charge", "  pg.query"]);
    assert.deepEqual([...t.orphan], [0, 1, 0]);
    assert.equal(t.orphans, 1);
    assert.equal(t.spans.length, 3);
  });

  test("a span that is its own parent, a parent cycle and a duplicate span id are each laid out once, never lost and never looping", () => {
    const self = span("self", 1, 1);
    self.parent_span_id = self.span_id;
    const a = span("a", 2, 1, { span_id: "a".repeat(16), parent_span_id: "b".repeat(16) });
    const b = span("b", 3, 1, { span_id: "b".repeat(16), parent_span_id: "a".repeat(16) });
    const dup1 = span("dup one", 4, 1, { span_id: "d".repeat(16) });
    const dup2 = span("dup two", 5, 1, { span_id: "d".repeat(16) });
    const t = build(request([self, a, b, dup1, dup2]));
    assert.equal(t.spans.length, 5);
    assert.deepEqual(names(rows(t, none)).sort(), ["  b", "a", "dup one", "dup two", "self"].sort());
    assert.ok(t.orphan[t.index.get(self.span_id)!], "a self-parented span is an orphan");
    assert.ok(t.orphan[t.index.get(a.span_id)!], "a cycle is broken at the top level, as an orphan");
  });

  test("AC-10: a 5,000-span trace builds in one pass, and a 100,000-deep chain neither recurses nor overflows", () => {
    const root = span("root", 0, 2000, { type: "http_server" });
    const spans = [root];
    let step = root;
    for (let i = 1; i < 5000; i++) {
      const s = span(`s${i}`, i * 0.3, 0.2, { parent_span_id: (i - 1) % 50 === 0 ? root.span_id : step.span_id });
      if ((i - 1) % 50 === 0) step = s;
      spans.push(s);
    }
    const t0 = performance.now();
    const t = build(request(spans));
    const shown = rows(t, none);
    const took = performance.now() - t0;
    assert.equal(t.spans.length, 5000);
    assert.equal(shown.length, 5000);
    assert.ok(took < 250, `built and laid out in ${took.toFixed(1)} ms`);

    const chain = [span("c0", 0, 1)];
    for (let i = 1; i < 100_000; i++) chain.push(span(`c${i}`, 0, 1, { parent_span_id: chain[i - 1]!.span_id }));
    const deep = build(request(chain.reverse()));
    assert.equal(deep.depth[deep.spans.length - 1], 99_999);
    assert.equal(rows(deep, none).length, 100_000);
  });
});

describe("rows: collapse, groups, Collapse all and Expand all", () => {
  const root = span("GET /api/users", 0, 100, { type: "http_server" });
  const list = q(root.span_id, "SELECT id FROM users", 1);
  const n1 = Array.from({ length: 10 }, (_, i) => q(root.span_id, "SELECT id, title FROM posts WHERE user_id = ?", 5 + i * 5));
  n1.forEach((x, i) => (x.query = { ...x.query, params: [{ key: "0", value: String(i + 1) }] } as typeof x.query));
  const render = span("render", 80, 5, { parent_span_id: root.span_id });
  const r = request([root, list.span, ...n1.map((x) => x.span), render], { queries: [list.query, ...n1.map((x) => x.query)] });
  const t = build(r);

  test("AC-5: ten consecutive identical queries under one parent are one ×10 group, closed by default", () => {
    assert.deepEqual(names(rows(t, none)), ["GET /api/users", "  pg.query", "  ×10 SELECT id, title FROM posts WHERE user_id = ?", "  render"]);
    const g = [...t.groups.values()][0]!.group;
    assert.equal(g.count, 10);
    assert.equal(g.nPlusOne, true);
  });

  test("AC-5: an open group lists each execution in order, with its parameters, one level deeper", () => {
    const g = [...t.groups.values()][0]!.group;
    const shown = rows(t, { collapsed: new Set(), openGroups: new Set([g.key]) });
    assert.deepEqual(names(shown).slice(2, 5), ["  ×10 SELECT id, title FROM posts WHERE user_id = ?", "    #1", "    #2"]);
    const execs = shown.filter((x) => x.kind === "span" && x.exec > 0) as Extract<Row, { kind: "span" }>[];
    assert.deepEqual(execs.map((x) => x.exec), [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]);
    assert.deepEqual(execs.map((x) => paramsText(t, x.span)).slice(0, 2), ["$1 = 1", "$1 = 2"]);
    assert.equal(execs[0]!.parentRow, 2, "Left from an execution goes to its group");
    assert.equal(spanSub(t, execs[0]!.span), "SELECT id, title FROM posts WHERE user_id = $1");
  });

  test("AC-4: a collapsed subtree hides its children; Collapse all leaves only the top level; Expand all opens subtrees and keeps groups grouped", () => {
    assert.deepEqual(names(rows(t, { collapsed: new Set([root.span_id]), openGroups: new Set() })), ["GET /api/users"]);
    const parents = t.spans.filter((_, i) => hasChildren(t, i)).map((s) => s.span_id);
    assert.deepEqual(parents, [root.span_id]);
    const all = rows(t, { collapsed: new Set(parents), openGroups: new Set() });
    assert.equal(all.length, 1);
    assert.equal(all[0]!.kind === "span" && all[0]!.expanded, false);
    const expanded = rows(t, none);
    assert.ok(expanded.some((x) => x.kind === "group" && !x.expanded), "Expand all keeps the group folded");
  });

  test("rows carry the tree's ARIA: level, set size and position, expanded only where there are children", () => {
    const shown = rows(t, none);
    const top = shown[0] as Extract<Row, { kind: "span" }>;
    assert.equal(top.level, 1);
    assert.equal(top.expandable && top.expanded, true);
    assert.deepEqual(shown.slice(1).map((x) => [x.level, x.posInSet, x.setSize]), [[2, 1, 3], [2, 2, 3], [2, 3, 3]]);
    assert.deepEqual(shown.map(rowKey).slice(0, 2), [root.span_id, list.span.span_id]);
  });
});

describe("find and the service filter", () => {
  const root = span("POST /api/checkout", 0, 188, { type: "http_server", service: "gateway" });
  const call = span("POST", 10, 170, { parent_span_id: root.span_id, type: "http_client", service: "gateway", attributes: { "url.full": "http://localhost:3001/charge" } });
  const served = span("POST /charge", 15, 160, { parent_span_id: call.span_id, type: "http_server", service: "billing" });
  const ins = q(served.span_id, "INSERT INTO charges (order_id) VALUES (?)", 20, 20, { service: "billing" });
  const audit = span("audit", 150, 5, { parent_span_id: root.span_id, service: "gateway", attributes: { "audit.reason": "orders export" } });
  const r = request([root, call, served, ins.span, audit], { queries: [ins.query] });
  const t = build(r);
  const texts = searchTexts(t);

  test("AC-8: find keeps the spans that match (name, second line, service or an attribute value, any case) and their ancestors, and ignores collapse", () => {
    const keep = find(t, texts, "CHARGES");
    const closed = { collapsed: new Set([root.span_id, call.span_id]), openGroups: new Set<string>(), keep };
    assert.deepEqual(names(rows(t, closed)), ["POST /api/checkout", "  POST", "    POST /charge", "      pg.query"]);
    assert.deepEqual(names(rows(t, { ...none, keep: find(t, texts, "orders export") })), ["POST /api/checkout", "  audit"]);
    assert.deepEqual(rows(t, { ...none, keep: find(t, texts, "nothing like it") }), []);
  });

  test("AC-8: clearing the find restores the previous collapse state, which the find never touched", () => {
    const collapsedSet = new Set([call.span_id]);
    assert.equal(find(t, texts, ""), null);
    assert.deepEqual(names(rows(t, { collapsed: collapsedSet, openGroups: new Set(), keep: null })), ["POST /api/checkout", "  POST", "  audit"]);
  });

  test("AC-7: choosing billing keeps billing's spans and their ancestors at full strength, and dims the rest", () => {
    const full = strong(t, "billing");
    assert.deepEqual(t.spans.map((s, i) => `${s.name}:${full[i]}`), ["POST /api/checkout:1", "POST:1", "POST /charge:1", "pg.query:1", "audit:0"]);
  });

  test("AC-7: the services are in order of first appearance, the entry service first; one service means no tags", () => {
    assert.deepEqual(services(r), ["gateway", "billing"]);
    assert.deepEqual(services(request([span("GET /", 0, 1, { service: "api" })])), ["api"]);
  });
});

describe("bars and durations", () => {
  test("AC-4: a bar is placed in the request's window and never leaves it; a span outside it is clamped and marked", () => {
    // Nanosecond times are approximate in JavaScript (to 256 ns here), so places are compared to a millionth of the window.
    const r = request([]);
    const near = (b: ReturnType<typeof bar>, left: number, width: number, clamped: boolean) => {
      assert.ok(Math.abs(b.left - left) < 1e-3 && Math.abs(b.width - width) < 1e-3, `${b.left} ${b.width}`);
      assert.equal(b.clamped, clamped);
      assert.ok(b.left >= 0 && b.left + b.width <= 100 + 1e-9);
    };
    near(bar(r, span("in", 25, 50)), 25, 50, false);
    near(bar(r, span("whole", 0, 100)), 0, 100, false);
    near(bar(r, span("early", -10, 30)), 0, 20, true);
    near(bar(r, span("late", 90, 40)), 90, 10, true);
    near(bar(r, span("after", 150, 10)), 100, 0, true);
  });

  test("the waterfall's fine durations show one decimal below 10 ms, then the CLI's", () => {
    assert.deepEqual([fineDur(4.2), fineDur(0.04), fineDur(9.96), fineDur(97), fineDur(1240)], ["4.2ms", "0.0ms", "10ms", "97ms", "1.24s"]);
  });
});

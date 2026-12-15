// N+1 collapsing (REWYND-021 AC-5): the waterfall folds exactly the runs `rewynd show` folds. On
// every seed fixture (core/internal/cli/testdata/golden/show.*.json, the CLI's own goldens of the
// eval-seed scenarios), each group and each single query or call of the waterfall is one run of
// cli.go's collapse() over r.Queries and r.Outbound, with the same count and total. And: 3 repeats
// fold without the N+1 marker, 10 carry it, non-consecutive repeats stay in place, outbound calls
// fold by method, URL and status, a run never crosses a parent, and the N+1 threshold is detect's 5.

import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { describe, test } from "node:test";
import { fileURLToPath } from "node:url";
import { decodeModelRequest, type ModelRequest, type Outbound, type Query, type Span } from "../../src/api/types.ts";
import { cliRuns, collapse, fold, groupedBySpan, N_PLUS_ONE_THRESHOLD, outboundKey, queryKey } from "../../src/logic/groups.ts";
import { build, rows } from "../../src/logic/spanTree.ts";

const core = resolve(fileURLToPath(import.meta.url), "../../../../../core");
const goldens = join(core, "internal/cli/testdata/golden");
const seeds = readdirSync(goldens)
  .filter((f) => /^show\..*\.json$/.test(f))
  .sort()
  .map((f) => ({ name: f, r: decodeModelRequest(JSON.parse(readFileSync(join(goldens, f), "utf8"))) }));

/** The runs the waterfall shows, as lists of span ids: each group, and each query or call on its own. */
function waterfallRuns(r: ModelRequest, kind: "query" | "outbound"): string[][] {
  const t = build(r);
  const by = groupedBySpan(r);
  const out: string[][] = [];
  for (const row of rows(t, { collapsed: new Set(), openGroups: new Set() })) {
    if (row.kind === "group") {
      if (row.group.kind === kind) out.push(row.group.spans.map((s) => s.span_id));
    } else if (by.get(row.span.span_id)?.kind === kind) out.push([row.span.span_id]);
  }
  return out;
}

/** The runs `rewynd show` prints, as lists of span ids. */
function cliRunIds(r: ModelRequest, kind: "query" | "outbound"): string[][] {
  const xs: (Query | Outbound)[] = kind === "query" ? (r.queries ?? []) : (r.outbound ?? []);
  return cliRuns(r)[kind === "query" ? "queries" : "outbound"].map((run) => xs.slice(run.start, run.start + run.n).map((x) => x.span_id));
}

const sorted = (runs: string[][]) => runs.map((ids) => ids.join(",")).sort();

describe("AC-5: the waterfall's groups equal rewynd show's on the seed fixtures", () => {
  test("the seed fixtures are there: the CLI's goldens of the eval-seed scenarios", () => {
    assert.deepEqual(
      seeds.map((s) => s.name),
      ["show.checkout-500.json", "show.email-job.json", "show.order-not-found.json", "show.orders-update.json", "show.pay-502.json", "show.users-nplus1.json"],
    );
  });

  for (const { name, r } of seeds) {
    test(`${name}: every run of queries and outbound calls is the CLI's, with its count and total`, () => {
      for (const kind of ["query", "outbound"] as const) assert.deepEqual(sorted(waterfallRuns(r, kind)), sorted(cliRunIds(r, kind)), kind);
      const t = build(r);
      for (const { group } of t.groups.values()) {
        const run = cliRuns(r)[group.kind === "query" ? "queries" : "outbound"].find((x) => x.n === group.count && (group.kind === "query" ? r.queries! : r.outbound!)[x.start]!.span_id === group.spans[0]!.span_id);
        assert.ok(run, `${group.label} is a CLI run`);
        assert.equal(group.totalMs, run.totalMs);
        assert.equal(group.avgMs, run.totalMs / run.n);
      }
    });
  }

  test("show.users-nplus1.json: one list query, then one ×50 group of the normalized statement, marked N+1, as `rewynd show` prints it", () => {
    const r = seeds.find((s) => s.name === "show.users-nplus1.json")!.r;
    assert.deepEqual(cliRuns(r).queries.map((x) => x.n), [1, 50]);
    const groups = [...build(r).groups.values()].map((g) => g.group);
    assert.equal(groups.length, 1);
    assert.equal(groups[0]!.count, 50);
    assert.equal(groups[0]!.nPlusOne, true);
    assert.equal(groups[0]!.label, "SELECT id, title FROM posts WHERE user_id = ?");
    assert.equal(groups[0]!.totalMs, 800);
  });
});

// ---- the rule itself ----------------------------------------------------------------------------

let n = 0;
const T0 = 1_761_600_000_000_000_000;
function querySpan(parent: string, stmt: string, at: number, service = "api"): { span: Span; query: Query } {
  const span: Span = {
    span_id: `q${String(++n).padStart(15, "0")}`,
    parent_span_id: parent,
    trace_id: "t",
    request_id: "t",
    service,
    name: "pg.query",
    type: "db_query",
    started_at: T0 + at * 1e6,
    ended_at: T0 + (at + 1) * 1e6,
    duration_ms: 1,
  };
  return { span, query: { span_id: span.span_id, request_id: "t", service, statement: stmt, statement_normalized: stmt.replace(/\$\d+/g, "?"), duration_ms: 1, started_at: span.started_at } };
}
function callSpan(parent: string, method: string, url: string, status: number, at: number): { span: Span; call: Outbound } {
  const span: Span = { span_id: `o${String(++n).padStart(15, "0")}`, parent_span_id: parent, trace_id: "t", request_id: "t", service: "api", name: method, type: "http_client", started_at: T0 + at * 1e6, ended_at: T0 + (at + 1) * 1e6, duration_ms: 1 };
  return { span, call: { span_id: span.span_id, request_id: "t", service: "api", method, url, status_code: status, duration_ms: 1, started_at: span.started_at } };
}
const shape = (spans: Span[], r: Pick<ModelRequest, "queries" | "outbound">) => fold(spans, groupedBySpan(r)).map((f) => (f.kind === "span" ? 1 : `×${f.group.count}${f.group.nPlusOne ? " N+1" : ""}`));

describe("AC-5: the CLI's collapse() rule on siblings", () => {
  test("collapse() folds maximal runs of one key and keeps every other item in its place", () => {
    const runs: [number, number][] = [];
    collapse(["a", "a", "b", "a", "a", "a", "c"], (x) => x, (start, len) => runs.push([start, len]));
    assert.deepEqual(runs, [[0, 2], [2, 1], [3, 3], [6, 1]]);
  });

  test("ten identical normalized queries are one ×10 N+1 group; three repeats fold without the marker; the threshold is 5", () => {
    const ten = Array.from({ length: 10 }, (_, i) => querySpan("p", "SELECT id, title FROM posts WHERE user_id = $1", i));
    assert.deepEqual(shape(ten.map((x) => x.span), { queries: ten.map((x) => x.query) }), ["×10 N+1"]);
    const three = Array.from({ length: 3 }, (_, i) => querySpan("p", "SELECT count(*) FROM likes WHERE post_id = $1", i));
    assert.deepEqual(shape(three.map((x) => x.span), { queries: three.map((x) => x.query) }), ["×3"]);
    const four = Array.from({ length: 4 }, (_, i) => querySpan("p", "SELECT 1 WHERE $1", i));
    const five = Array.from({ length: 5 }, (_, i) => querySpan("p", "SELECT 2 WHERE $1", 10 + i));
    assert.deepEqual(shape([...four, ...five].map((x) => x.span), { queries: [...four, ...five].map((x) => x.query) }), ["×4", "×5 N+1"]);
  });

  test("different parameter values never split a group; a different service does", () => {
    const a = querySpan("p", "SELECT * FROM u WHERE id = $1", 1);
    const b = querySpan("p", "SELECT * FROM u WHERE id = $1", 2);
    b.query.params = [{ key: "0", value: "other" }];
    const c = querySpan("p", "SELECT * FROM u WHERE id = $1", 3, "billing");
    assert.deepEqual(shape([a, b, c].map((x) => x.span), { queries: [a, b, c].map((x) => x.query) }), ["×2", 1]);
  });

  test("non-consecutive repeats stay in place, so the order of distinct steps is never rearranged", () => {
    const xs = [querySpan("p", "A $1", 1), querySpan("p", "A $1", 2), querySpan("p", "B", 3), querySpan("p", "A $1", 4)];
    assert.deepEqual(shape(xs.map((x) => x.span), { queries: xs.map((x) => x.query) }), ["×2", 1, 1]);
  });

  test("outbound calls fold by service, method, URL and status, as the CLI's key: another status is another run", () => {
    const xs = [callSpan("p", "GET", "http://flags/v1", 200, 1), callSpan("p", "GET", "http://flags/v1", 200, 2), callSpan("p", "GET", "http://flags/v1", 200, 3), callSpan("p", "GET", "http://flags/v1", 500, 4)];
    assert.deepEqual(shape(xs.map((x) => x.span), { outbound: xs.map((x) => x.call) }), ["×3", 1]);
    assert.equal(outboundKey(xs[0]!.call), "api\x00GET http://flags/v1\x00200");
    assert.equal(queryKey(querySpan("p", "X $1", 1).query), "api\x00X ?");
  });

  test("the waterfall folds siblings only: the same statement under two parents is two runs", () => {
    const root: Span = { span_id: "r".repeat(16), trace_id: "t", request_id: "t", name: "GET /", type: "http_server", started_at: T0, ended_at: T0 + 100e6, duration_ms: 100 };
    const a: Span = { ...root, span_id: "a".repeat(16), parent_span_id: root.span_id, name: "a", type: "internal" };
    const b: Span = { ...root, span_id: "b".repeat(16), parent_span_id: root.span_id, name: "b", type: "internal", started_at: T0 + 50e6 };
    const qa = [querySpan(a.span_id, "S $1", 1), querySpan(a.span_id, "S $1", 2)];
    const qb = [querySpan(b.span_id, "S $1", 51), querySpan(b.span_id, "S $1", 52)];
    const t = build({ spans: [root, a, b, ...qa.map((x) => x.span), ...qb.map((x) => x.span)], queries: [...qa, ...qb].map((x) => x.query) });
    assert.deepEqual([...t.groups.values()].map((g) => g.group.count), [2, 2]);
  });

  test("the N+1 threshold is defined once, as detect.DefaultNPlusOneThreshold", () => {
    const detect = readFileSync(join(core, "internal/detect/detect.go"), "utf8");
    const m = /const DefaultNPlusOneThreshold = (\d+)/.exec(detect);
    assert.ok(m, "detect.go defines DefaultNPlusOneThreshold");
    assert.equal(N_PLUS_ONE_THRESHOLD, Number(m[1]));
  });
});

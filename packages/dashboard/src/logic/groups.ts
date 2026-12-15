// N+1 collapsing (REQ-022): the CLI's collapse() rule (core/internal/cli/cli.go, printRequestDetail
// and collapse), so the dashboard and `rewynd show` fold the same runs. collapse() folds each
// maximal run of consecutive items that share a key; a query's key is its service and its
// normalized statement (else the statement), an outbound call's its service, method, URL and status.
// The CLI folds r.Queries and r.Outbound in start order; the waterfall applies the same key to
// consecutive sibling spans (one parent), so a run never crosses a parent or another step, and a
// run of 2 or more is a group. A group of N_PLUS_ONE_THRESHOLD or more carries the N+1 marker.
//
// Pure: groups.test.ts proves the waterfall's folding equals the CLI's on the seed fixtures.

import type { ModelRequest, Outbound, Query, Span } from "../api/types.ts";

/** detect.DefaultNPlusOneThreshold (core/internal/detect/detect.go): the count of identical normalized statements that is an N+1. */
export const N_PLUS_ONE_THRESHOLD = 5;

/** detect.DefaultSlowQueryMs (core/internal/detect/detect.go): a query this long or longer is a slow query. */
export const SLOW_QUERY_MS = 100;

/** collapse is cli.go's collapse: emit(start, n) once per maximal run of consecutive items sharing key(item). */
export function collapse<T>(xs: readonly T[], key: (x: T) => string, emit: (start: number, n: number) => void): void {
  for (let i = 0; i < xs.length; ) {
    let j = i + 1;
    const k = key(xs[i]!);
    while (j < xs.length && key(xs[j]!) === k) j++;
    emit(i, j - i);
    i = j;
  }
}

/** normStmt is cli.go's normStmt: the params-stripped statement (the N+1 key), else the raw text. */
export const normStmt = (q: Pick<Query, "statement" | "statement_normalized">): string => q.statement_normalized || q.statement;

/** queryKey is the CLI's query key: service and normalized statement. */
export const queryKey = (q: Query): string => `${q.service ?? ""}\x00${normStmt(q)}`;

/** outboundKey is the CLI's outbound key: service, "<method> <url>" and status. */
export const outboundKey = (o: Outbound): string => `${o.service ?? ""}\x00${o.method ?? ""} ${o.url}\x00${o.status_code ?? 0}`;

/** A run as the CLI prints it: where it starts, how long it is, and its total duration. */
export type Run = { start: number; n: number; totalMs: number };

/** cliRuns is how `rewynd show` folds a request's queries and outbound calls: every run, the single ones included. */
export function cliRuns(r: Pick<ModelRequest, "queries" | "outbound">): { queries: Run[]; outbound: Run[] } {
  const runs = <T extends { duration_ms: number }>(xs: readonly T[], key: (x: T) => string): Run[] => {
    const out: Run[] = [];
    collapse(xs, key, (start, n) => out.push({ start, n, totalMs: xs.slice(start, start + n).reduce((s, x) => s + x.duration_ms, 0) }));
    return out;
  };
  return { queries: runs(r.queries ?? [], queryKey), outbound: runs(r.outbound ?? [], outboundKey) };
}

/** What a span is to the grouping rule: a query, an outbound call, or neither (never grouped). */
export type Grouped = { kind: "query"; query: Query } | { kind: "outbound"; call: Outbound };

/** groupedBySpan indexes a request's queries and outbound calls by their span. */
export function groupedBySpan(r: Pick<ModelRequest, "queries" | "outbound">): Map<string, Grouped> {
  const by = new Map<string, Grouped>();
  for (const q of r.queries ?? []) by.set(q.span_id, { kind: "query", query: q });
  for (const o of r.outbound ?? []) by.set(o.span_id, { kind: "outbound", call: o });
  return by;
}

/** spanKey is a span's grouping key, "q…" or "o…", or null for a span that is neither a query nor an outbound call. */
export function spanKey(g: Grouped | undefined): string | null {
  if (!g) return null;
  return g.kind === "query" ? `q${queryKey(g.query)}` : `o${outboundKey(g.call)}`;
}

/** A group: a run of 2 or more consecutive sibling spans with one key. */
export type Group = {
  /** Stable across refreshes: "g:" and the run's first span id. */
  key: string;
  kind: "query" | "outbound";
  /** The member spans, in order. */
  spans: Span[];
  count: number;
  totalMs: number;
  avgMs: number;
  nPlusOne: boolean;
  /** The normalized statement, or "<METHOD> <url>". */
  label: string;
  service: string | undefined;
};

/** One sibling after folding: a span on its own, or a group. */
export type Folded = { kind: "span"; span: Span } | { kind: "group"; group: Group };

/**
 * fold folds a parent's children (in start order) by the CLI rule: each maximal run of 2 or more
 * consecutive siblings sharing a key becomes one group; everything else stays in its place.
 */
export function fold(children: readonly Span[], by: Map<string, Grouped>): Folded[] {
  const out: Folded[] = [];
  // A span with no key is a run of its own, even beside another with the same (recorded, untrusted) id.
  const keys = children.map((s, i) => spanKey(by.get(s.span_id)) ?? `\x01${i}`);
  collapse(
    children.map((_, i) => i),
    (i) => keys[i]!,
    (start, n) => {
      if (n === 1) {
        out.push({ kind: "span", span: children[start]! });
        return;
      }
      const spans = children.slice(start, start + n);
      const g = by.get(spans[0]!.span_id)!;
      const totalMs = spans.reduce((s, x) => s + x.duration_ms, 0);
      out.push({
        kind: "group",
        group: {
          key: `g:${spans[0]!.span_id}`,
          kind: g.kind,
          spans,
          count: n,
          totalMs,
          avgMs: totalMs / n,
          nPlusOne: n >= N_PLUS_ONE_THRESHOLD,
          label: g.kind === "query" ? normStmt(g.query) : `${g.call.method ?? ""} ${g.call.url}`.trim(),
          service: g.kind === "query" ? g.query.service : g.call.service,
        },
      });
    },
  );
  return out;
}

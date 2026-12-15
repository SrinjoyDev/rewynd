// The waterfall's span tree (REQ-021, REQ-022, REQ-028, REQ-030; Technical Design §5.9). build()
// indexes a trace's spans by span_id, attaches each to its parent, and sends a span whose parent is
// not in the trace to the top level with the orphan flag: never dropped (REQ-021 criterion 4).
// Children run in start order, and consecutive siblings fold into groups by the CLI's rule
// (groups.ts). The tree is laid out once, depth first, in flat arrays, so that rows() can lay out
// the visible rows for a collapse set in one pass, skipping a collapsed subtree in one step, and a
// find or a service filter is one backward pass over the spans.
//
// Recorded data is untrusted: duplicate span ids, a span that is its own parent and parent cycles
// are laid out once each (a cycle is broken at the top level, flagged orphan), and nothing recurses,
// so no trace can overflow the stack. Pure: spanTree.test.ts.

import type { ModelRequest, QueryParam, Span } from "../api/types.ts";
import { dur, fixed } from "./format.ts";
import { fold, groupedBySpan, type Group, type Grouped } from "./groups.ts";

export type Tree = {
  /** The spans, depth first: a parent before its children, children in start order. */
  spans: Span[];
  /** The index of each span's parent in spans, -1 at the top level. */
  parent: Int32Array;
  /** How deep each span is drawn: its parent's depth + 1, one more inside a group, 0 at the top. */
  depth: Int32Array;
  /** The index just after each span's subtree. */
  end: Int32Array;
  orphan: Uint8Array;
  /** The group each span belongs to, and its 1-based place in it (0 when it has none). */
  group: (Group | null)[];
  groupPos: Int32Array;
  /** Each span's place among its siblings as the tree shows them (a group counts once), and how many there are. */
  posInSet: Int32Array;
  setSize: Int32Array;
  /** Each group's place among its siblings, and the index just after its last member's subtree. */
  groups: Map<string, { group: Group; first: number; end: number; posInSet: number; setSize: number }>;
  /** Where each span id sits in spans. */
  index: Map<string, number>;
  /** The queries and outbound calls, by span. */
  grouped: Map<string, Grouped>;
  orphans: number;
};

/** build lays out a trace's spans as a tree, in one pass over them (children are sorted only when they arrive out of order). */
export function build(r: Pick<ModelRequest, "spans" | "queries" | "outbound">): Tree {
  const input = r.spans ?? [];
  const grouped = groupedBySpan(r);
  const byId = new Map<string, Span>();
  for (const s of input) if (!byId.has(s.span_id)) byId.set(s.span_id, s);

  // Attach each span to its parent; a span whose parent is missing (or itself) is an orphan at the top level.
  const kids = new Map<string, Span[]>();
  const top: Span[] = [];
  const orphaned = new Set<Span>();
  const unsorted = new Set<Span[]>();
  const attach = (list: Span[], s: Span) => {
    const last = list.at(-1);
    if (last && s.started_at < last.started_at) unsorted.add(list);
    list.push(s);
  };
  for (const s of input) {
    const p = s.parent_span_id;
    if (!p) attach(top, s);
    else if (p === s.span_id || !byId.has(p)) {
      orphaned.add(s);
      attach(top, s);
    } else {
      let list = kids.get(p);
      if (!list) kids.set(p, (list = []));
      attach(list, s);
    }
  }
  for (const list of unsorted) list.sort((a, b) => a.started_at - b.started_at); // stable: ties keep their order

  const spans: Span[] = [];
  const parent: number[] = [];
  const depth: number[] = [];
  const orphan: number[] = [];
  const group: (Group | null)[] = [];
  const groupPos: number[] = [];
  const posInSet: number[] = [];
  const setSize: number[] = [];
  const groups: Tree["groups"] = new Map();
  const index = new Map<string, number>();
  const done = new Set<Span>();

  type Pending = { span: Span; parent: number; group: Group | null; gpos: number; pos: number; size: number; orphan: boolean };
  const stack: Pending[] = [];
  // pushChildren queues a parent's children, folded, so that they come off the stack in order.
  const pushChildren = (list: Span[] | undefined, at: number, extraOrphan: Set<Span> | null) => {
    if (!list) return;
    const todo = list.filter((s) => !done.has(s));
    const items = fold(todo, grouped);
    for (let k = items.length - 1; k >= 0; k--) {
      const it = items[k]!;
      if (it.kind === "span") {
        stack.push({ span: it.span, parent: at, group: null, gpos: 0, pos: k + 1, size: items.length, orphan: extraOrphan?.has(it.span) ?? false });
        continue;
      }
      const g = it.group;
      groups.set(g.key, { group: g, first: -1, end: -1, posInSet: k + 1, setSize: items.length });
      for (let j = g.spans.length - 1; j >= 0; j--) {
        const m = g.spans[j]!;
        stack.push({ span: m, parent: at, group: g, gpos: j + 1, pos: j + 1, size: g.count, orphan: extraOrphan?.has(m) ?? false });
      }
    }
  };
  const drain = () => {
    while (stack.length > 0) {
      const p = stack.pop()!;
      if (done.has(p.span)) continue;
      done.add(p.span);
      const i = spans.length;
      spans.push(p.span);
      parent.push(p.parent);
      depth.push((p.parent < 0 ? 0 : depth[p.parent]! + 1) + (p.group ? 1 : 0));
      orphan.push(p.orphan ? 1 : 0);
      group.push(p.group);
      groupPos.push(p.gpos);
      posInSet.push(p.pos);
      setSize.push(p.size);
      if (!index.has(p.span.span_id)) index.set(p.span.span_id, i);
      if (p.group && p.gpos === 1) groups.get(p.group.key)!.first = i;
      // Only the first span with an id takes that id's children.
      if (byId.get(p.span.span_id) === p.span) pushChildren(kids.get(p.span.span_id), i, null);
    }
  };
  pushChildren(top, -1, orphaned);
  drain();
  // Spans no path from the top reaches are in a parent cycle: each is broken at the top level, as an orphan.
  for (const s of input) {
    if (done.has(s)) continue;
    stack.push({ span: s, parent: -1, group: null, gpos: 0, pos: 1, size: 1, orphan: true });
    drain();
  }

  const n = spans.length;
  const end = new Int32Array(n);
  for (let i = n - 1; i >= 0; i--) {
    end[i] = Math.max(end[i]!, i + 1);
    const p = parent[i]!;
    if (p >= 0) end[p] = Math.max(end[p]!, end[i]!);
  }
  for (const g of groups.values()) {
    const last = index.get(g.group.spans.at(-1)!.span_id);
    g.end = last === undefined ? g.first + 1 : end[last]!;
  }
  return {
    spans,
    parent: Int32Array.from(parent),
    depth: Int32Array.from(depth),
    end,
    orphan: Uint8Array.from(orphan),
    group,
    groupPos: Int32Array.from(groupPos),
    posInSet: Int32Array.from(posInSet),
    setSize: Int32Array.from(setSize),
    groups,
    index,
    grouped,
    orphans: orphan.reduce((a, b) => a + b, 0),
  };
}

/** hasChildren reports whether the span at i has children. */
export const hasChildren = (t: Tree, i: number): boolean => t.end[i]! > i + 1;

/** One row of the waterfall: a span (alone, or one execution of an open group), or a group. */
export type Row =
  | {
      kind: "span";
      /** The span's index in the tree. */
      i: number;
      span: Span;
      /** aria-level: 1 at the top. */
      level: number;
      expandable: boolean;
      expanded: boolean;
      posInSet: number;
      setSize: number;
      /** The span's 1-based place in its group, 0 when it is not in one. */
      exec: number;
      /** The row of its parent (or of its group), -1 at the top. */
      parentRow: number;
    }
  | { kind: "group"; i: number; group: Group; level: number; expanded: boolean; posInSet: number; setSize: number; parentRow: number };

/** rowKey is a row's key in the collapse sets and the DOM: the span id, or the group's key. */
export const rowKey = (r: Row): string => (r.kind === "span" ? r.span.span_id : r.group.key);

export type Layout = {
  /** Span ids whose subtrees are collapsed. Spans are open by default. */
  collapsed: ReadonlySet<string>;
  /** Group keys that are open. Groups are closed by default. */
  openGroups: ReadonlySet<string>;
  /** A find's matches and their ancestors (find()), or null: with a find, collapse is ignored. */
  keep?: Uint8Array | null;
};

/** rows lays out the visible rows: one pass, skipping collapsed subtrees and closed groups, or everything a find does not keep. */
export function rows(t: Tree, l: Layout): Row[] {
  const out: Row[] = [];
  const rowOf = new Int32Array(t.spans.length).fill(-1);
  const groupRow = new Map<string, number>();
  const keep = l.keep ?? null;
  const n = t.spans.length;
  let i = 0;
  while (i < n) {
    if (keep && !keep[i]) {
      i = t.end[i]!; // nothing below a span the find does not keep is kept
      continue;
    }
    const g = t.group[i];
    const p = t.parent[i]!;
    if (g && !groupRow.has(g.key)) {
      const meta = t.groups.get(g.key)!;
      const open = keep !== null || l.openGroups.has(g.key);
      groupRow.set(g.key, out.length);
      out.push({ kind: "group", i, group: g, level: t.depth[i]!, expanded: open, posInSet: meta.posInSet, setSize: meta.setSize, parentRow: p < 0 ? -1 : rowOf[p]! });
      if (!open) {
        i = meta.end;
        continue;
      }
    }
    const kids = hasChildren(t, i) && (keep === null || keptChild(t, keep, i));
    const expanded = kids && (keep !== null || !l.collapsed.has(t.spans[i]!.span_id));
    rowOf[i] = out.length;
    out.push({
      kind: "span",
      i,
      span: t.spans[i]!,
      level: t.depth[i]! + 1,
      expandable: kids,
      expanded,
      posInSet: t.posInSet[i]!,
      setSize: t.setSize[i]!,
      exec: t.groupPos[i]!,
      parentRow: g ? groupRow.get(g.key)! : p < 0 ? -1 : rowOf[p]!,
    });
    i = kids && !expanded ? t.end[i]! : i + 1;
  }
  return out;
}

function keptChild(t: Tree, keep: Uint8Array, i: number): boolean {
  for (let j = i + 1; j < t.end[i]!; j = t.end[j]!) if (keep[j]) return true;
  return false;
}

/** The attribute keys the attribute panel hides: the shim's carriers (rewynd.*) and the core's derived db.statement.norm (REQ-021 criterion 6). */
export const isInternalKey = (key: string): boolean => key.startsWith("rewynd.") || key === "db.statement.norm";

/** attrText is an attribute value as text: a string as it is, anything else as its JSON. */
export function attrText(v: unknown): string {
  if (typeof v === "string") return v;
  try {
    return JSON.stringify(v) ?? String(v);
  } catch {
    return String(v);
  }
}

/**
 * spanSub is a span's second line in the waterfall: the statement of a query, the URL of an
 * outbound call, the path of a server span that has no name; "" otherwise.
 */
export function spanSub(t: Tree, s: Span): string {
  const g = t.grouped.get(s.span_id);
  if (g?.kind === "query") return g.query.statement;
  if (g?.kind === "outbound") return g.call.url;
  if (s.type === "db_query") return attrText(s.attributes?.["db.statement"] ?? s.attributes?.["db.query.text"] ?? "");
  if (s.type === "http_client") return attrText(s.attributes?.["url.full"] ?? s.attributes?.["http.url"] ?? "");
  if (s.name.trim() === "" && (s.type === "http_server" || s.type === "consumer")) return attrText(s.attributes?.["url.path"] ?? s.attributes?.["http.target"] ?? "");
  return "";
}

/**
 * paramName is how a parameter's key reads: a 0-based position as its 1-based placeholder ("0" is
 * "$1"), a name as itself; "" for the "…" entry that counts the parameters past 100 ("+N more").
 */
export const paramName = (key: string): string => (/^\d+$/.test(key) ? `$${Number(key) + 1}` : key === "…" ? "" : key);

/** formatParams is a query's parameters on one line, never interpolated into the SQL: "$1 = 1, $2 = x", named as "name = value". */
export function formatParams(params: readonly QueryParam[]): string {
  return params.map((p) => (paramName(p.key) === "" ? p.value : `${paramName(p.key)} = ${p.value}`)).join(", ");
}

/** paramsText is an execution's parameters as the waterfall shows them: "$1 = 1, $2 = x", named as "name = value". */
export function paramsText(t: Tree, s: Span): string {
  const g = t.grouped.get(s.span_id);
  const params = g?.kind === "query" ? g.query.params : undefined;
  if (!params || params.length === 0) return "";
  return formatParams(params);
}

/**
 * searchTexts is what a find looks in for each span, lower-cased once per trace: its name, its
 * second line, its service and its attribute values (REQ-028).
 */
export function searchTexts(t: Tree): string[] {
  return t.spans.map((s) => {
    const parts = [s.name, spanSub(t, s), s.service ?? ""];
    const g = t.grouped.get(s.span_id);
    if (g?.kind === "query") parts.push(g.query.statement_normalized, paramsText(t, s));
    for (const [k, v] of Object.entries(s.attributes ?? {})) if (!isInternalKey(k)) parts.push(attrText(v));
    return parts.join("\x00").toLowerCase();
  });
}

/**
 * find keeps the spans whose text holds term (case-insensitive) and their ancestors: one backward
 * pass, since a span's children come after it. Null for an empty term: no find.
 */
export function find(t: Tree, texts: readonly string[], term: string): Uint8Array | null {
  const q = term.toLowerCase();
  if (q === "") return null;
  const keep = new Uint8Array(t.spans.length);
  for (let i = t.spans.length - 1; i >= 0; i--) {
    if (!keep[i] && texts[i]!.includes(q)) keep[i] = 1;
    const p = t.parent[i]!;
    if (keep[i] && p >= 0) keep[p] = 1;
  }
  return keep;
}

/** strong marks the spans of service and their ancestors: everything else is dimmed by the detail's service filter (REQ-030 criterion 2). */
export function strong(t: Tree, service: string): Uint8Array {
  const out = new Uint8Array(t.spans.length);
  for (let i = t.spans.length - 1; i >= 0; i--) {
    if (t.spans[i]!.service === service) out[i] = 1;
    const p = t.parent[i]!;
    if (out[i] && p >= 0) out[p] = 1;
  }
  return out;
}

/** services are the trace's services in order of first appearance, the entry service first (REQ-030; the CLI's `services a -> b`). */
export function services(r: Pick<ModelRequest, "service" | "spans">): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  const add = (s: string | undefined) => {
    if (s && !seen.has(s)) {
      seen.add(s);
      out.push(s);
    }
  };
  const spans = r.spans ?? [];
  if (spans.some((s) => s.service === r.service)) add(r.service);
  for (const s of spans) add(s.service);
  return out;
}

/** fineDur is the waterfall's duration: one decimal below 10 ms ("4.2ms"), else the CLI's dur ("97ms", "1.24s"). */
export function fineDur(ms: number): string {
  const one = fixed(ms, 1);
  return Math.abs(Number(one)) < 10 ? `${one}ms` : dur(ms);
}

/** A bar in the request window, in percent: where it starts, how wide it is, and whether it was clamped to the window. */
export type Bar = { left: number; width: number; clamped: boolean };

/**
 * bar places a span in the request's start-to-end window (REQ-021 criterion 3): never outside it.
 * A span that starts before the request or ends after it (clock skew between services) is clamped.
 */
export function bar(r: Pick<ModelRequest, "started_at" | "ended_at">, s: Pick<Span, "started_at" | "ended_at">): Bar {
  const span = Math.max(1, r.ended_at - r.started_at);
  const at = (ns: number) => Math.min(1, Math.max(0, (ns - r.started_at) / span)) * 100;
  const left = at(s.started_at);
  const right = at(Math.max(s.started_at, s.ended_at));
  return { left, width: Math.max(0, right - left), clamped: s.started_at < r.started_at || s.ended_at > r.ended_at };
}

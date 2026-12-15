// The span waterfall (prototype component waterfall; REQ-021, REQ-022, REQ-028, REQ-030, NFR-010,
// NFR-014): every span of the trace nested under its parent in start order, as a tree
// (role=tree, aria-level, aria-expanded), with a bar in the request's window; repeated queries and
// calls under one parent folded into one ×N group (N+1 at 5 or more), its executions listed with
// their parameters when it is opened; orphans at the top level, marked; clamped bars marked.
//
// Rows have one height and are virtualized: only the rows in view, plus OVERSCAN above and below,
// are in the DOM, each placed with translateY set through the CSSOM (never a style attribute, so
// style-src 'self' holds), as are the name cell's indent and the bars. The focused row is kept
// rendered, so focus never falls out of the DOM. The tree's keys: Up and Down move, Right opens (or
// goes to the first child), Left closes (or goes to the parent), Enter selects a span or opens a
// group, Home and End go to the ends.
//
// Find hides what does not match and keeps the ancestors of what does, ignoring collapse; the
// service filter dims what did not run in the chosen service and keeps its ancestors at full
// strength. Recorded names, statements and URLs are text, and recorded URLs are never links (NFR-005).

import type { RefObject } from "preact";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import type { ModelRequest, Span } from "../../api/types.ts";
import type { Group } from "../../logic/groups.ts";
import { plural } from "../../logic/format.ts";
import { bar, fineDur, find as findIn, hasChildren, paramsText, rowKey, rows as layoutRows, searchTexts, spanSub, strong, type Row, type Tree } from "../../logic/spanTree.ts";
import { collapseAll, collapsed, expandAll, find, flashKey, openGroups, selectedSpan, selectSpan, serviceFilter, setCollapsed, setGroupOpen } from "../../state/detail.ts";
import { WarnIcon } from "../../components/WarnIcon.tsx";

export const WF_ROW_H = 28;
const OVERSCAN = 12;
/** How much of the scroller the sticky index covers at its top. */
const STICKY_PX = 56;
/** A group draws at most this many teeth: beyond it they are sampled evenly. */
const MAX_TEETH = 400;

export type Reveal = { key: string; mode: "nearest" | "center"; focus: boolean; flash?: boolean };
let pending: Reveal | null = null;
const listeners = new Set<() => void>();

/** revealRow scrolls the waterfall to a row once it is laid out, focusing (and, for Show evidence, highlighting) it. */
export function revealRow(r: Reveal): void {
  pending = r;
  for (const f of listeners) f();
}

/** The labels of the ruler: 0, 25, 50, 75 and 100 % of the request's duration. */
export function rulerLabels(durationMs: number): string[] {
  return [0, 0.25, 0.5, 0.75, 1].map((f) => (f === 0 ? "0" : fineDur(durationMs * f)));
}

/** orphanNote is the note above the rows when spans arrived before their parents. */
export function orphanNote(n: number): string {
  return n === 1
    ? "1 span's parent is not in this trace yet — it may arrive in a later batch. It is shown at the top level, never dropped."
    : `${n} spans' parents are not in this trace yet — they may arrive in a later batch. They are shown at the top level, never dropped.`;
}

export function Waterfall({ r, tree, multi, scroller }: { r: ModelRequest; tree: Tree; multi: boolean; scroller: RefObject<HTMLElement> }) {
  const term = find.value;
  const svc = serviceFilter.value;
  const closed = collapsed.value;
  const open = openGroups.value;
  const sel = selectedSpan.value;
  const flashing = flashKey.value;

  // What a find looks in is read once per trace, and only once a find is typed.
  const texts = useMemo(() => (term === "" ? null : searchTexts(tree)), [tree, term === ""]);
  const keep = useMemo(() => (texts === null ? null : findIn(tree, texts, term)), [tree, texts, term]);
  const shown = useMemo(() => layoutRows(tree, { collapsed: closed, openGroups: open, keep }), [tree, closed, open, keep]);
  const full = useMemo(() => (svc === null ? null : strong(tree, svc)), [tree, svc]);

  const box = useRef<HTMLDivElement>(null);
  const [focusKey, setFocusKey] = useState<string | null>(null);
  const focusAt = focusKey === null ? -1 : shown.findIndex((x) => rowKey(x) === focusKey);
  const tabAt = focusAt >= 0 ? focusAt : 0;
  const range = useWindow(scroller, box, shown.length, tabAt);
  const wantFocus = useRef(false);

  useLayoutEffect(() => {
    if (box.current) box.current.style.height = `${shown.length * WF_ROW_H}px`;
  }, [shown.length]);

  // A reveal (Show evidence, a key) scrolls its row into view once the rows are laid out.
  useEffect(() => {
    const go = () => {
      const p = pending;
      const el = scroller.current;
      if (!p || !el || !box.current) return;
      const at = shown.findIndex((x) => rowKey(x) === p.key);
      if (at < 0) return;
      pending = null;
      scrollToRow(el, box.current, at, p.mode);
      setFocusKey(p.key);
      if (p.focus) wantFocus.current = true;
    };
    listeners.add(go);
    go();
    return () => void listeners.delete(go);
  }, [shown, scroller]);

  useLayoutEffect(() => {
    if (!wantFocus.current || focusKey === null || !box.current) return;
    const el = box.current.querySelector<HTMLElement>(`[data-key="${CSS.escape(focusKey)}"]`);
    if (el) {
      wantFocus.current = false;
      el.focus({ preventScroll: true });
    }
  });

  const moveTo = (i: number) => {
    const row = shown[Math.max(0, Math.min(shown.length - 1, i))];
    if (!row) return;
    revealRow({ key: rowKey(row), mode: "nearest", focus: true });
  };
  const toggle = (row: Row, on?: boolean) => {
    if (row.kind === "group") setGroupOpen(row.group.key, on ?? !row.expanded);
    else if (row.expandable) setCollapsed(row.span.span_id, !(on ?? !row.expanded));
  };

  const onKey = (e: KeyboardEvent) => {
    if (e.altKey || e.ctrlKey || e.metaKey) return;
    const at = focusAt >= 0 ? focusAt : 0;
    const row = shown[at];
    if (!row) return;
    let handled = true;
    switch (e.key) {
      case "ArrowDown":
        moveTo(at + 1);
        break;
      case "ArrowUp":
        moveTo(at - 1);
        break;
      case "Home":
        moveTo(0);
        break;
      case "End":
        moveTo(shown.length - 1);
        break;
      case "ArrowRight":
        if ((row.kind === "group" || row.expandable) && !row.expanded) toggle(row, true);
        else if (row.expanded) moveTo(at + 1);
        break;
      case "ArrowLeft":
        if ((row.kind === "group" || row.expandable) && row.expanded && keep === null) toggle(row, false);
        else if (row.parentRow >= 0) moveTo(row.parentRow);
        break;
      case "Enter":
        if (row.kind === "span") selectSpan(row.span.span_id);
        else toggle(row);
        break;
      default:
        handled = false;
    }
    if (handled) e.preventDefault();
  };

  // The window can be one render behind the rows (a subtree just collapsed): it never reaches past them.
  const start = Math.min(range.start, shown.length);
  const end = Math.min(range.end, shown.length);
  const indices: number[] = [];
  if (tabAt < start && tabAt < shown.length) indices.push(tabAt);
  for (let i = start; i < end; i++) indices.push(i);
  if (tabAt >= end && tabAt < shown.length) indices.push(tabAt);

  const labels = rulerLabels(r.duration_ms);
  return (
    <section class="sec" id="det-waterfall" aria-labelledby="h-waterfall" data-testid="det-waterfall">
      <div class="sec-head">
        <h2 class="sec-h" id="h-waterfall" tabIndex={-1}>
          Spans <span class="num">{tree.spans.length}</span>
        </h2>
        <div class="sec-tools">
          <button
            type="button"
            class="ghost"
            data-testid="det-collapse-all"
            onClick={() => collapseAll(tree.spans.filter((_, i) => hasChildren(tree, i)).map((s) => s.span_id))}
          >
            Collapse all
          </button>
          <button type="button" class="ghost" data-testid="det-expand-all" onClick={expandAll}>
            Expand all
          </button>
        </div>
      </div>
      <div class="wf" role="tree" aria-label="Span tree" data-testid="wf" onKeyDown={onKey}>
        <div class="wf-ruler" aria-hidden="true">
          <span>span</span>
          <span class="wf-axis">
            {labels.map((l, i) => (
              <i key={i} class={`t${i}`}>
                <b>{l}</b>
              </i>
            ))}
          </span>
          <span class="r">dur</span>
        </div>
        {tree.orphans > 0 && (
          <div class="wf-note" data-testid="wf-orphans">
            <WarnIcon />
            {orphanNote(tree.orphans)}
          </div>
        )}
        <div class="wf-rows" ref={box}>
          {indices.map((i) => {
            const row = shown[i]!;
            const key = rowKey(row);
            const dim = full !== null && !(row.kind === "span" ? full[row.i] : row.group.spans.some((s) => full[tree.index.get(s.span_id) ?? -1]));
            const common = { index: i, focusable: i === tabAt, dim, flash: flashing === key, multi, r, tree, onFocus: () => setFocusKey(key) };
            return row.kind === "span" ? (
              <SpanRow key={key} row={row} selected={sel === row.span.span_id} onToggle={() => toggle(row)} {...common} />
            ) : (
              <GroupRow key={key} row={row} onToggle={() => toggle(row)} {...common} />
            );
          })}
        </div>
        <div class="wf-legend" aria-hidden="true">
          <span>
            <i class="lg" /> span
          </span>
          <span>
            <i class="lg is-err" /> error status
          </span>
          <span>
            <i class="lg is-comb" /> repeated query group
          </span>
          <span>
            <i class="lg is-clamped" /> dashed edge = outside request window
          </span>
        </div>
      </div>
    </section>
  );
}

type RowProps = {
  index: number;
  focusable: boolean;
  dim: boolean;
  flash: boolean;
  multi: boolean;
  r: ModelRequest;
  tree: Tree;
  onFocus: () => void;
  onToggle: () => void;
};

/**
 * place puts a mark at a percentage of the request window through the CSSOM. A mark has a minimum
 * width so it stays visible; its start is held back by that much at the window's end, so even a
 * span wholly after the window (clamped to 100 %) stays inside the track.
 */
function place(el: HTMLElement, b: { left: number; width: number }, minPx: number): void {
  el.style.left = `min(${b.left}%, calc(100% - ${minPx}px))`;
  el.style.width = `${b.width}%`;
}

/** usePlace sets a row's offset and its name cell's indent through the CSSOM. */
function usePlace(index: number, level: number) {
  const root = useRef<HTMLDivElement>(null);
  const name = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (root.current) root.current.style.transform = `translateY(${index * WF_ROW_H}px)`;
  }, [index]);
  useLayoutEffect(() => {
    if (name.current) name.current.style.paddingLeft = `${(level - 1) * 16}px`;
  }, [level]);
  return { root, name };
}

function SpanRow({ row, selected, index, focusable, dim, flash, multi, r, tree, onFocus, onToggle }: RowProps & { row: Extract<Row, { kind: "span" }>; selected: boolean }) {
  const s = row.span;
  const { root, name } = usePlace(index, row.level);
  const exec = row.exec > 0 ? (tree.group[row.i] ?? null) : null;
  const g = tree.grouped.get(s.span_id);
  const sub = exec ? (exec.kind === "query" ? paramsText(tree, s) || "no params recorded" : g?.kind === "outbound" ? `status ${g.call.status_code ?? 0}` : "") : spanSub(tree, s);
  const err = s.status === "error";
  const orphan = tree.orphan[row.i] === 1;
  const cls = ["wf-row", exec && "wf-exec", selected && "is-sel", dim && "is-dim", flash && "flash"].filter(Boolean).join(" ");
  const label = exec ? `#${row.exec}` : s.name || s.type;
  return (
    <div
      ref={root}
      class={cls}
      role="treeitem"
      id={`sp-${s.span_id}`}
      data-key={s.span_id}
      data-testid="wf-row"
      aria-level={row.level}
      aria-expanded={row.expandable ? row.expanded : undefined}
      aria-selected={selected}
      aria-setsize={row.setSize}
      aria-posinset={row.posInSet}
      tabIndex={focusable ? 0 : -1}
      onFocus={onFocus}
      onClick={() => selectSpan(s.span_id)}
    >
      <div class="wf-name" ref={name}>
        {row.expandable ? (
          <button
            type="button"
            class="wf-tg"
            tabIndex={-1}
            aria-expanded={row.expanded}
            aria-label={`${row.expanded ? "Collapse" : "Expand"} ${label}`}
            onClick={(e) => {
              e.stopPropagation();
              onToggle();
            }}
          >
            <Caret />
          </button>
        ) : (
          <span class="wf-tg-sp" />
        )}
        <button type="button" class="wf-label" tabIndex={-1} title={exec ? undefined : s.name}>
          {label}
        </button>
        <span class="wf-sub" title={sub || undefined}>
          {sub}
        </span>
        {!exec && <span class="ty">{s.type}</span>}
        {multi && s.service && <span class="svc-tag">{s.service}</span>}
        {err && <span class="err-word">error</span>}
        {orphan && (
          <span class="orphan" title="Its parent span is not in this trace — an uninstrumented hop, or a batch not exported yet">
            orphan
          </span>
        )}
      </div>
      <SpanBar r={r} s={s} err={err} />
      <span class="wf-dur num">{fineDur(s.duration_ms)}</span>
    </div>
  );
}

function SpanBar({ r, s, err }: { r: ModelRequest; s: Span; err: boolean }) {
  const el = useRef<HTMLElement>(null);
  const b = bar(r, s);
  useLayoutEffect(() => {
    if (!el.current) return;
    place(el.current, b, 3);
  }, [b.left, b.width]);
  const cls = ["wf-bar", err && "is-err", b.clamped && "is-clamped"].filter(Boolean).join(" ");
  return (
    <div class="wf-track">
      <i ref={el} class={cls} title={b.clamped ? "Outside request window — clock skew between services; clamped" : undefined} />
    </div>
  );
}

function GroupRow({ row, index, focusable, dim, flash, multi, r, onFocus, onToggle }: RowProps & { row: Extract<Row, { kind: "group" }> }) {
  const g = row.group;
  const { root, name } = usePlace(index, row.level);
  const what = g.kind === "query" ? plural(g.count, "repeated query", "repeated queries") : plural(g.count, "repeated call");
  const cls = ["wf-row", "wf-group", dim && "is-dim", flash && "flash"].filter(Boolean).join(" ");
  return (
    <div
      ref={root}
      class={cls}
      role="treeitem"
      id={`sg-${g.spans[0]!.span_id}`}
      data-key={g.key}
      data-testid="wf-group"
      aria-level={row.level}
      aria-expanded={row.expanded}
      aria-setsize={row.setSize}
      aria-posinset={row.posInSet}
      tabIndex={focusable ? 0 : -1}
      onFocus={onFocus}
      onClick={onToggle}
    >
      <div class="wf-name" ref={name}>
        <button
          type="button"
          class="wf-tg"
          tabIndex={-1}
          aria-expanded={row.expanded}
          aria-label={`${row.expanded ? "Collapse" : "Expand"} ${what}`}
          onClick={(e) => {
            e.stopPropagation();
            onToggle();
          }}
        >
          <Caret />
        </button>
        <span class="x">×{g.count}</span>
        <button type="button" class="wf-label" tabIndex={-1} title={g.label}>
          {g.label}
        </button>
        <span class="wf-sub">avg {fineDur(g.avgMs)}</span>
        <span class="ty">{g.spans[0]!.type}</span>
        {multi && g.service && <span class="svc-tag">{g.service}</span>}
        {g.nPlusOne && <span class="flag flag-n1">N+1</span>}
      </div>
      <Comb r={r} g={g} />
      <span class="wf-dur num" title={`total of ${g.count}`}>
        Σ {fineDur(g.totalMs)}
      </span>
    </div>
  );
}

function Comb({ r, g }: { r: ModelRequest; g: Group }) {
  const comb = useRef<HTMLElement>(null);
  const track = useRef<HTMLDivElement>(null);
  const step = Math.max(1, Math.ceil(g.spans.length / MAX_TEETH));
  const teeth = g.spans.filter((_, i) => i % step === 0);
  useLayoutEffect(() => {
    const first = g.spans[0]!;
    const last = g.spans.reduce((a, s) => (s.ended_at > a ? s.ended_at : a), first.ended_at);
    const b = bar(r, { started_at: first.started_at, ended_at: last });
    if (comb.current) {
      place(comb.current, b, 3);
    }
    const ts = track.current?.querySelectorAll<HTMLElement>(".tooth") ?? [];
    ts.forEach((el, i) => {
      const t = bar(r, teeth[i]!);
      place(el, t, 2);
    });
  });
  return (
    <div class="wf-track" ref={track}>
      <span class="wf-comb" ref={comb} />
      {teeth.map((s) => (
        <i key={s.span_id} class="tooth" />
      ))}
    </div>
  );
}

function Caret() {
  return (
    <svg viewBox="0 0 12 12" aria-hidden="true" focusable="false">
      <path d="M4.2 2.5 8 6l-3.8 3.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

/** The rows the scroller shows of the waterfall's box, plus OVERSCAN above and below. */
function useWindow(scroller: RefObject<HTMLElement>, box: RefObject<HTMLElement>, count: number, pin: number): { start: number; end: number } {
  const [range, setRange] = useState({ start: 0, end: Math.min(count, 60) });
  useLayoutEffect(() => {
    const el = scroller.current;
    const b = box.current;
    if (!el || !b) return;
    const measure = () => {
      const top = b.getBoundingClientRect().top - el.getBoundingClientRect().top;
      const start = Math.max(0, Math.min(count, Math.floor(-top / WF_ROW_H) - OVERSCAN));
      const end = Math.max(start, Math.min(count, Math.ceil((el.clientHeight - top) / WF_ROW_H) + OVERSCAN));
      setRange((r) => (r.start === start && r.end === end ? r : { start, end }));
    };
    measure();
    el.addEventListener("scroll", measure, { passive: true });
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => {
      el.removeEventListener("scroll", measure);
      ro.disconnect();
    };
  }, [scroller, box, count, pin]);
  return range;
}

/** scrollToRow scrolls the detail so the row at index is in view below the sticky index: just enough, or centred. */
function scrollToRow(scroller: HTMLElement, box: HTMLElement, index: number, mode: "nearest" | "center"): void {
  const boxTop = box.getBoundingClientRect().top - scroller.getBoundingClientRect().top + scroller.scrollTop;
  const rowTop = boxTop + index * WF_ROW_H;
  let top = scroller.scrollTop;
  if (mode === "center") top = rowTop + WF_ROW_H / 2 - scroller.clientHeight / 2;
  else if (rowTop < top + STICKY_PX) top = rowTop - STICKY_PX;
  else if (rowTop + WF_ROW_H > top + scroller.clientHeight) top = rowTop + WF_ROW_H - scroller.clientHeight;
  scroller.scrollTop = Math.max(0, top);
}

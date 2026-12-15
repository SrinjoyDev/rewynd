// Fixed-height row virtualization with grid semantics (Technical Design §5.9, NFR-010, NFR-014).
// Only the rows in view, plus `overscan` above and below, are in the DOM; each row places itself
// with translateY set through the CSSOM (useRowPosition), never a style attribute, so style-src
// 'self' holds. The grid announces the true row count (aria-rowcount) and each row its place
// (aria-rowindex), so a screen reader knows the list's size although most rows are not rendered.
//
// A scroll anchor keeps the first row in view where it is when rows are inserted or removed above
// it: away from the top, the row under the pointer does not move (REQ-010 criterion 4). At the top
// the list stays at the top and new rows flow in.
//
// The scroller holds a sticky column header exactly as tall as the grid's offset in it, so the
// first row in view is floor(scrollTop / rowHeight).

import type { RefObject, VNode } from "preact";
import { useLayoutEffect, useRef, useState } from "preact/hooks";

export type VirtualRowsProps = {
  /** The scrolling element the grid sits in. */
  scroller: RefObject<HTMLElement>;
  /** Row keys in order; a new array whenever the order changes. */
  keys: readonly string[];
  rowHeight: number;
  label: string;
  /** renderRow renders the row at index; the row positions itself with useRowPosition. */
  renderRow: (index: number) => VNode;
  /** An index to keep rendered outside the window: the selected row, so focus never falls out of the DOM. */
  pin?: number;
  overscan?: number;
  /** Told whether the list is scrolled to its top, on every scroll (not on mount or resize). */
  onAtTop?: (atTop: boolean) => void;
};

/** A row is at the top when the list is scrolled less than this. */
const TOP_SLACK_PX = 2;

export function VirtualRows({ scroller, keys, rowHeight, label, renderRow, pin, overscan = 10, onAtTop }: VirtualRowsProps) {
  const grid = useRef<HTMLDivElement>(null);
  const [view, setView] = useState({ top: 0, height: 0 });
  const anchor = useRef<{ key: string; delta: number; top: number } | null>(null);
  const keysRef = useRef(keys);
  keysRef.current = keys;

  // Measure on scroll and resize; remember the first row in view as the anchor.
  useLayoutEffect(() => {
    const el = scroller.current;
    if (!el) return;
    const measure = () => {
      const top = el.scrollTop;
      const first = Math.floor(top / rowHeight);
      const key = keysRef.current[first];
      anchor.current = top > TOP_SLACK_PX && key !== undefined ? { key, delta: top - first * rowHeight, top } : null;
      setView((v) => (v.top === top && v.height === el.clientHeight ? v : { top, height: el.clientHeight }));
      return top;
    };
    const scrolled = () => onAtTop?.(measure() <= TOP_SLACK_PX);
    measure();
    el.addEventListener("scroll", scrolled, { passive: true });
    const resize = new ResizeObserver(measure);
    resize.observe(el);
    return () => {
      el.removeEventListener("scroll", scrolled);
      resize.disconnect();
    };
  }, [scroller, rowHeight, onAtTop]);

  // The grid is as tall as every row; rows inserted or removed above the anchor keep it in place.
  useLayoutEffect(() => {
    if (grid.current) grid.current.style.height = `${keys.length * rowHeight}px`;
    const el = scroller.current;
    const a = anchor.current;
    // Scrolled by code since the anchor was taken (to the top, or to a row): that position stands.
    if (!el || !a || el.scrollTop !== a.top) return;
    const at = keys.indexOf(a.key);
    if (at < 0) return;
    const top = at * rowHeight + a.delta;
    if (Math.abs(el.scrollTop - top) < 1) return;
    el.scrollTop = top;
    a.top = el.scrollTop;
    // Render the rows now in view before the browser paints, not after the scroll event.
    setView({ top: el.scrollTop, height: el.clientHeight });
  }, [keys, rowHeight, scroller]);

  const gridTop = grid.current?.offsetTop ?? 0;
  const start = Math.max(0, Math.floor(view.top / rowHeight) - overscan);
  const end = Math.min(keys.length, Math.ceil((view.top + Math.max(0, view.height - gridTop)) / rowHeight) + overscan);
  const indices: number[] = [];
  if (pin !== undefined && pin >= 0 && pin < start) indices.push(pin);
  for (let i = start; i < end; i++) indices.push(i);
  if (pin !== undefined && pin >= end && pin < keys.length) indices.push(pin);

  return (
    <div ref={grid} class="rows" role="grid" aria-label={label} aria-rowcount={keys.length}>
      {indices.map((i) => renderRow(i))}
    </div>
  );
}

/** useRowPosition places a row at its index through the CSSOM. */
export function useRowPosition(ref: RefObject<HTMLElement>, index: number, rowHeight: number): void {
  useLayoutEffect(() => {
    if (ref.current) ref.current.style.transform = `translateY(${index * rowHeight}px)`;
  }, [ref, index, rowHeight]);
}

/**
 * revealRow scrolls the row at index into view below the sticky header: just enough ("nearest"),
 * to the middle ("center"), or to the very top ("top").
 */
export function revealRow(scroller: HTMLElement, index: number, rowHeight: number, mode: "nearest" | "center" | "top"): void {
  const gridTop = scroller.querySelector<HTMLElement>('[role="grid"]')?.offsetTop ?? 0;
  const rowsHeight = scroller.clientHeight - gridTop;
  const rowTop = index * rowHeight;
  let top = scroller.scrollTop;
  if (mode === "top") top = rowTop;
  else if (mode === "center") top = rowTop + rowHeight / 2 - rowsHeight / 2;
  else if (rowTop < top) top = rowTop;
  else if (rowTop + rowHeight > top + rowsHeight) top = rowTop + rowHeight - rowsHeight;
  scroller.scrollTop = Math.max(0, top);
}

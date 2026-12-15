// The detail's side list (prototype component request-row in compact form): the list's rows, in
// its current filtered order, around the open request, with up to SIDE_ABOVE newer ones above it;
// the open request is the selected row. A row opens its request in the detail, as j and k step to
// the next and previous (REQ-015). When every row the list held has left the buffer, it says so,
// and how many new requests wait for the list. Hidden below 1360 px, where the keys still step.

import { useLayoutEffect, useRef } from "preact/hooks";
import type { Item } from "../../api/types.ts";
import { revealRow } from "../../components/VirtualRows.tsx";
import { plural } from "../../logic/format.ts";
import { dataStale } from "../../state/connection.ts";
import { list, pendingNew } from "../../state/list.ts";
import { RequestRow, ROW_HEIGHT } from "../RequestRow.tsx";

/** At most this many newer requests show above the open one. */
export const SIDE_ABOVE = 60;
export const SIDE_BELOW = 60;

/** sideWindow is the part of the list's order the side list shows around id: [from, to), and where id is in the order (-1 when it is not). */
export function sideWindow(order: readonly string[], id: string | null): { from: number; to: number; at: number } {
  const at = id === null ? -1 : order.indexOf(id);
  const from = at < 0 ? 0 : Math.max(0, at - SIDE_ABOVE);
  const to = Math.min(order.length, (at < 0 ? 0 : at) + SIDE_BELOW + 1);
  return { from, to, at };
}

export function SideList({ currentId, onOpen }: { currentId: string | null; onOpen: (item: Item) => void }) {
  const s = list.value;
  const { from, to, at } = sideWindow(s.order, currentId);
  const ids = s.order.slice(from, to);
  const scroller = useRef<HTMLElement>(null);
  const grid = useRef<HTMLDivElement>(null);

  useLayoutEffect(() => {
    if (grid.current) grid.current.style.height = `${ids.length * ROW_HEIGHT}px`;
  }, [ids.length]);
  // The open request stays in view as j and k step.
  useLayoutEffect(() => {
    if (scroller.current && at >= 0) revealRow(scroller.current, at - from, ROW_HEIGHT, "center");
  }, [currentId, at >= 0]);

  return (
    <aside class={`det-list${dataStale.value ? " is-stale" : ""}`} aria-label="Requests" ref={scroller} data-testid="det-list">
      {ids.length === 0 && !s.needsFirstPage && (
        // Every row the list held has left the buffer; what arrived meanwhile waits for the list (REQ-010 criterion 4).
        <p class="sec-note" data-testid="det-list-empty">
          {pendingNew.value > 0 ? (
            <>
              {plural(pendingNew.value, "new request", "new requests")} arrived while this detail was open — <kbd>Esc</kbd> to see them
            </>
          ) : (
            "No requests in the list"
          )}
        </p>
      )}
      {from > 0 && (
        <p class="sec-note" data-testid="det-list-above">
          {plural(from, "newer request", "newer requests")} above — <kbd>k</kbd> to step up
        </p>
      )}
      <div class="rows" role={ids.length > 0 ? "grid" : undefined} aria-label={ids.length > 0 ? "Recorded requests around this one" : undefined} aria-rowcount={ids.length > 0 ? ids.length : undefined} ref={grid}>
        {ids.map((id, i) => (
          <RequestRow
            key={id}
            compact
            item={s.rows.get(id)!}
            index={i}
            selected={id === currentId}
            tabbable={at < 0 ? i === 0 : id === currentId}
            fresh={false}
            onOpen={onOpen}
          />
        ))}
      </div>
    </aside>
  );
}

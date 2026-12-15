// One recorded flow in the list (prototype component request-row; REQ-011). Every recorded value
// reaches the DOM as JSX text or a title/aria value, which Preact escapes (NFR-005); the duration
// bar's width and the row's offset are set through the CSSOM. Status is a word as well as a colour
// (NFR-014). The row reads the clock signal, so @preact/signals skips re-rendering it unless its
// props change (its item, place, selection or newness; onOpen must be stable) or the clock ticks,
// once a second, for its relative start time.
//
// The detail's side list (REWYND-021) shows the same row in compact form: the request, its status
// and its duration only. The full row ends with its hand-to-agent control (REWYND-023), which opens
// the agent menu for the row and shows on hover, on the selected row and when focused.

import { signal } from "@preact/signals";
import { useLayoutEffect, useRef } from "preact/hooks";
import type { Item } from "../api/types.ts";
import { useRowPosition } from "../components/VirtualRows.tsx";
import {
  ago,
  countsOf,
  dur,
  flags,
  isJob,
  localTime,
  miniWidth,
  routeNote,
  rowEdge,
  rowLabel,
  SLOW_MS,
  startedMs,
  statusText,
  statusTone,
} from "../logic/format.ts";
import { AgentIcon, openAgentMenu } from "./AgentMenu.tsx";

/** The clock relative start times read; the list ticks it once a second while it is on screen. */
export const now = signal(Date.now());

export const ROW_HEIGHT = 32; // --row-h

export type RequestRowProps = {
  item: Item;
  index: number;
  selected: boolean;
  /** The row's button is the grid's one tab stop. */
  tabbable: boolean;
  fresh: boolean;
  onOpen: (item: Item) => void;
  /** The side list's form: request, status and duration only. */
  compact?: boolean;
};

export function RequestRow({ item, index, selected, tabbable, fresh, onOpen, compact = false }: RequestRowProps) {
  const root = useRef<HTMLDivElement>(null);
  const bar = useRef<HTMLElement>(null);
  const r = item.request;
  useRowPosition(root, index, ROW_HEIGHT);
  useLayoutEffect(() => {
    if (bar.current) bar.current.style.width = `${miniWidth(r.duration_ms)}%`;
  }, [r.duration_ms]);

  const started = startedMs(r);
  const agoText = ago(now.value, started);
  const absolute = localTime(started);
  const route = routeNote(r);
  const job = isJob(r);
  const cls = ["ri", rowEdge(r), selected && "is-sel", fresh && "is-new"].filter(Boolean).join(" ");

  // The row opens on a click anywhere. Its one control is the request cell's button, whose visible
  // text (JOB, method, path) begins its accessible name, as WCAG 2.5.3 asks of a labelled control.
  const request = (
    <span class="c-req" title={route || undefined}>
      <button
        type="button"
        class="req"
        tabIndex={tabbable ? 0 : -1}
        aria-label={rowLabel(r, agoText)}
        aria-describedby={selected && !compact ? "row-tip" : undefined}
      >
        {/* The spaces keep the words apart in the text; flex layout does not draw them. */}
        {job && <span class="badge-job">JOB</span>} <span class="m">{r.method}</span> <span class="p mono">{r.path}</span>
      </button>
    </span>
  );
  if (compact) {
    return (
      <div ref={root} class={cls} role="row" aria-rowindex={index + 1} aria-selected={selected} data-id={r.id} onClick={() => onOpen(item)}>
        <div class="row-cell" role="gridcell">
          <div class="row">
            {request}
            <span class={`c-st num ${statusTone(r)}`}>{statusText(r)}</span>
            <span class="c-dur num">{dur(r.duration_ms)}</span>
          </div>
        </div>
      </div>
    );
  }
  return (
    <div ref={root} class={cls} role="row" aria-rowindex={index + 1} aria-selected={selected} data-id={r.id} onClick={() => onOpen(item)}>
      <div class="row-cell" role="gridcell">
        <div class="row">
          <span class="c-id mono">{item.short_id}</span>
          {request}
          <span class={`c-st num ${statusTone(r)}`}>{statusText(r)}</span>
          <span class="c-dur num">
            <span class="mini" aria-hidden="true">
              <i ref={bar} class={r.duration_ms >= SLOW_MS ? "is-slow" : undefined} />
            </span>
            {dur(r.duration_ms)}
          </span>
          <span class="c-svc mono" title={r.service || undefined}>
            {r.service}
          </span>
          <Counts values={countsOf(r)} />
          <span class="c-flags">
            {flags(r).map((f) => (
              <span key={f} class={`flag ${f === "error" ? "flag-err" : f === "N+1" ? "flag-n1" : "flag-slow"}`}>
                {f}
              </span>
            ))}
          </span>
          <span class="c-ago" title={absolute}>
            {agoText}
          </span>
        </div>
        {selected && (
          <span class="row-tip mono" id="row-tip">
            started {absolute}
            {route && ` · ${route}`}
          </span>
        )}
      </div>
      <div class="c-agent" role="gridcell">
        <button
          type="button"
          class="icon-btn row-agent"
          tabIndex={tabbable ? 0 : -1}
          aria-label={`Hand ${item.short_id} to your agent`}
          aria-haspopup="dialog"
          aria-keyshortcuts="a"
          data-testid="req-row-agent"
          onClick={(e) => {
            e.stopPropagation();
            openAgentMenu(item, e.currentTarget);
          }}
        >
          <AgentIcon />
        </button>
      </div>
    </div>
  );
}

/** The four counts, "queries · outbound · logs · exceptions" (named in its title): non-zero in weight, zero faint, exceptions red. */
function Counts({ values }: { values: [number, number, number, number] }) {
  const parts = values.flatMap((n, i) => [
    i > 0 ? " · " : null,
    n === 0 ? <span class="z">0</span> : i === 3 ? <span class="e">{n}</span> : <b>{n}</b>,
  ]);
  return (
    <span class="c-cnt mono num" title={`queries ${values[0]} · outbound ${values[1]} · logs ${values[2]} · exceptions ${values[3]}`}>
      {parts}
    </span>
  );
}

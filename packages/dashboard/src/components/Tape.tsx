// The tape (prototype signature component; design language v1): one tick per recorded flow for the
// newest TAPE_FLOWS flows, oldest on the left and newest on the right. Height is duration on the log
// scale, set through the CSSOM; 4xx ticks are yellow, 5xx and failed jobs red with a cap, N+1 striped
// mauve, jobs outlined. Ticks outside the active filters fade. Clicking a tick selects its request.

import { useLayoutEffect, useRef } from "preact/hooks";
import type { Item } from "../api/types.ts";
import { dur, hasNPlusOne, isError, isJob, statusText, tickHeight } from "../logic/format.ts";

export const TAPE_FLOWS = 220;

export type TapeProps = {
  /** The newest flows first; the tape draws at most TAPE_FLOWS of them. */
  items: readonly Item[];
  selectedId: string | null;
  fresh: ReadonlySet<string>;
  /** Whether a flow matches the active filters; ticks that do not are faded. All match without filters. */
  matches?: (item: Item) => boolean;
  onPick: (id: string) => void;
};

/** tickClass is a tick's encoding: one of t-5xx, t-n1 or t-4xx (errors first), and t-job for a job. */
export function tickClass(item: Item): string {
  const r = item.request;
  const cls = ["tk"];
  if (isError(r)) cls.push("t-5xx");
  else if (hasNPlusOne(r)) cls.push("t-n1");
  else if (!isJob(r) && r.status_code >= 400) cls.push("t-4xx");
  if (isJob(r)) cls.push("t-job");
  return cls.join(" ");
}

/** tapeLabel is the tape's accessible name. */
export function tapeLabel(items: readonly Item[]): string {
  let errors = 0;
  let n1 = 0;
  for (const it of items) {
    if (isError(it.request)) errors++;
    if (hasNPlusOne(it.request)) n1++;
  }
  return (
    `Tape of the last ${items.length} recorded flows: ${errors} ${errors === 1 ? "error" : "errors"}, ` +
    `${n1} with N+1 in the buffer. Each tick is one flow, taller is slower, newest on the right.`
  );
}

export function Tape({ items, selectedId, fresh, matches, onPick }: TapeProps) {
  const shown = items.slice(0, TAPE_FLOWS).reverse();
  return (
    <div
      class="tape"
      role="img"
      aria-label={tapeLabel(shown)}
      data-testid="tape"
      onClick={(e) => {
        const id = (e.target as HTMLElement).dataset.id;
        if (id) onPick(id);
      }}
    >
      {shown.map((it) => (
        <Tick
          key={it.request.id}
          item={it}
          selected={it.request.id === selectedId}
          fresh={fresh.has(it.request.id)}
          out={matches ? !matches(it) : false}
        />
      ))}
    </div>
  );
}

function Tick({ item, selected, fresh, out }: { item: Item; selected: boolean; fresh: boolean; out: boolean }) {
  const el = useRef<HTMLElement>(null);
  const r = item.request;
  useLayoutEffect(() => {
    if (el.current) el.current.style.height = `${tickHeight(r.duration_ms)}px`;
  }, [r.duration_ms]);
  const cls = [tickClass(item), selected && "is-sel", fresh && "is-new", out && "is-out"].filter(Boolean).join(" ");
  return <i ref={el} class={cls} data-id={r.id} title={`${r.method} ${r.path} · ${statusText(r)} · ${dur(r.duration_ms)}`} />;
}

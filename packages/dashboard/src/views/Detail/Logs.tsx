// The Logs section (prototype component log-line; REQ-026, REQ-046, REQ-041 criterion 6): the
// request's logs in time order, each with its offset from the request's start ("+12.4ms",
// "+1.24s"), its level, its source (console, pino, winston, bunyan, logging, a scope name or otel)
// and its service when the trace has several, and its full message with its line breaks; a message
// over 20 lines shows its first 20 until "Show all". Its attributes follow, sorted, as key=JSON,
// redactions as the chip. A log recorded on a span of the trace links to it in the waterfall.
//
// The level filter narrows the section to the chosen levels; the heading then reads "<shown> of
// <total>". Levels compare lower-cased, "warning" is warn and "critical" fatal; a log with no level
// reads "log", and a level outside the six is always shown. Find hides a log whose message,
// attributes and source do not hold the term; the service filter dims a log of another service.

import { useState } from "preact/hooks";
import type { Log, ModelRequest } from "../../api/types.ts";
import { Value } from "../../components/Redacted.tsx";
import { fixed } from "../../logic/format.ts";
import type { Tree } from "../../logic/spanTree.ts";
import { hiddenLevels, matches, showLevel } from "../../state/detail.ts";
import { itemClass, NoneLine, Section } from "./Sections.tsx";

/** The levels the filter offers, in severity order. */
export const LEVELS = ["trace", "debug", "info", "warn", "error", "fatal"] as const;

/** A message longer than this shows its first MESSAGE_LINES lines until "Show all". */
export const MESSAGE_LINES = 20;

/** levelOf is a recorded level as the section reads it: lower-cased, warning as warn, critical as fatal, none as "log". */
export function levelOf(level: string | undefined): string {
  const l = (level ?? "").toLowerCase();
  return l === "" ? "log" : l === "warning" ? "warn" : l === "critical" ? "fatal" : l;
}

/** levelClass is a level's colour class: one of the six or log, else lvl-other. */
const levelClass = (level: string): string => ((LEVELS as readonly string[]).includes(level) || level === "log" ? `lvl-${level}` : "lvl-other");

/** byTime is the logs in time order (stable, so logs recorded at the same moment keep their order). */
export const byTime = (logs: readonly Log[]): Log[] => [...logs].sort((a, b) => a.at - b.at);

/** shownLogs are the logs the level filter keeps: a level it does not offer (log, or another word) is never filtered out. */
export const shownLogs = (logs: readonly Log[], hidden: ReadonlySet<string>): Log[] => logs.filter((l) => !hidden.has(levelOf(l.level)));

/** logCount is the heading's count: the total, or "<shown> of <total>" while the level filter hides a level. */
export const logCount = (shown: number, total: number, filtered: boolean): string => (filtered ? `${shown} of ${total}` : String(total));

/** logOffset is when a log was written, from the request's start: "+12.4ms" below 1 s, "+1.24s" from 1 s; "−" before the start. */
export function logOffset(r: Pick<ModelRequest, "started_at">, l: Pick<Log, "at">): string {
  const ms = (l.at - r.started_at) / 1e6;
  const abs = Math.abs(ms);
  const tenths = fixed(abs, 1);
  const text = Number(tenths) < 1000 ? `${tenths}ms` : `${fixed(abs / 1000, 2)}s`;
  return `${ms < 0 ? "−" : "+"}${text}`;
}

/** logAttrs are a log's attributes as key=JSON pairs, sorted by key. */
export function logAttrs(attrs: Log["attributes"]): string {
  const json = (v: unknown) => {
    try {
      return JSON.stringify(v) ?? String(v);
    } catch {
      return String(v);
    }
  };
  return Object.keys(attrs ?? {})
    .sort()
    .map((k) => `${k}=${json(attrs![k])}`)
    .join(" ");
}

/** logText is what the find looks in: the message, the attributes and the source. */
export const logText = (l: Log): string => [l.message, logAttrs(l.attributes), l.source ?? ""].join("\n");

export function Logs({ r, count, multi, tree, onSpan }: { r: ModelRequest; count: number; multi: boolean; tree: Tree; onSpan: (spanId: string) => void }) {
  const hidden = hiddenLevels.value;
  const all = byTime(r.logs ?? []);
  const shown = shownLogs(all, hidden);
  const filtered = hidden.size > 0;
  const tools =
    all.length === 0 ? undefined : (
      <fieldset class="lvl-filter" aria-label="Log levels" data-testid="det-log-level">
        <legend class="sr-only">Show log levels</legend>
        {LEVELS.map((level) => (
          <label key={level} class="chk chk-sm">
            <input type="checkbox" checked={!hidden.has(level)} onChange={(e) => showLevel(level, e.currentTarget.checked)} />
            {level}
          </label>
        ))}
      </fieldset>
    );
  return (
    <Section id="logs" title="Logs" count={logCount(shown.length, count, filtered)} tools={tools}>
      {all.length === 0 ? (
        <NoneLine testid="log-none">No logs recorded for this request.</NoneLine>
      ) : shown.length === 0 ? (
        <NoneLine testid="log-none">No logs at the chosen levels.</NoneLine>
      ) : (
        <div class="logs" data-testid="logs">
          {shown.map((l) => (
            <LogLine key={l.id} l={l} r={r} multi={multi} tree={tree} onSpan={onSpan} />
          ))}
        </div>
      )}
    </Section>
  );
}

function LogLine({ l, r, multi, tree, onSpan }: { l: Log; r: ModelRequest; multi: boolean; tree: Tree; onSpan: (spanId: string) => void }) {
  const [all, setAll] = useState(false);
  const level = levelOf(l.level);
  const lines = l.message.split(/\r?\n/);
  const long = lines.length > MESSAGE_LINES;
  const message = long && !all ? lines.slice(0, MESSAGE_LINES).join("\n") : l.message;
  const attrs = logAttrs(l.attributes);
  const at = l.span_id ? tree.index.get(l.span_id) : undefined;
  const span = at === undefined ? undefined : tree.spans[at];
  const m = matches(logText(l), l.service);
  return (
    <div class={itemClass("log", m)} data-testid="log">
      <span class="off num">{logOffset(r, l)}</span>
      <span class={`lvl ${levelClass(level)}`}>{level}</span>
      <span class="src">
        {l.source}
        {multi && l.service ? ` · ${l.service}` : ""}
      </span>
      <span class="msg">
        {message}
        {long && (
          <span class="msg-more">
            <button type="button" class="btn btn-sm" aria-expanded={all} data-testid="log-showall" onClick={() => setAll(!all)}>
              {all ? `Show first ${MESSAGE_LINES} lines` : `Show all ${lines.length} lines`}
            </button>
          </span>
        )}
        {attrs !== "" && (
          <span class="attrs">
            <Value text={attrs} />
          </span>
        )}
      </span>
      <span class="tools">
        {span && (
          <button type="button" class="linkish" aria-label={`Show span ${span.name || span.type}`} data-testid="log-span" onClick={() => onSpan(span.span_id)}>
            span
          </button>
        )}
      </span>
    </div>
  );
}

// Baselines in the load view (REQ-036 to REQ-038, NFR-009, threat T9; prototype screen `load`):
// the name rule the save dialog checks before anything is sent (the server's baseline.ValidName
// stays the authority), the words a comparison is read in, the scopes a baseline and the current
// figures cover, and how long ago a baseline was saved. Pure functions, unit-tested in
// baselines.test.ts.
//
// A comparison reads as `rewynd stats --baseline <name>` prints it (cli.go printStatsDiff and
// deltaDur): durations in the CLI's format, the percent change rounded to whole percent, the error
// rate in percentage points. Lower latency and a lower error rate are better; throughput carries
// no judgement, because more requests can mean more load or a faster system (REQ-037 criterion 2).

import type { BaselineInfo, EndpointDelta, Scope, StatsDiff } from "../api/types.ts";
import { dur, fixed, plural } from "./format.ts";

// ---- the name rule ---------------------------------------------------------------------------

/** The longest name the dashboard saves. */
export const NAME_MAX = 64;

/** baseline.ValidName's pattern; the name must also not hold "..". */
const NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;

/** What every refusal ends with: a refused name never reaches the server. */
export const NOTHING_WRITTEN = " Nothing was written.";

/** validName is baseline.ValidName: 1 to 64 letters, digits, ".", "_" or "-", starting with a letter or digit, never "..". */
export function validName(name: string): boolean {
  return NAME_PATTERN.test(name) && !name.includes("..");
}

/**
 * nameRefusal is why the dashboard refuses a name, checked in the prototype's order, or null for a
 * name it saves. Every name it accepts passes validName, and every name validName refuses gets a
 * reason.
 */
export function nameRefusal(name: string): string | null {
  if (name === "") return "Enter a name.";
  if (/[/\\]/.test(name) || name.includes("..")) return "Slashes and “..” are not allowed — the name becomes one file inside snapshots/.";
  if (/\s/.test(name)) return "Spaces are not allowed — use - or _ instead.";
  if (/^[._-]/.test(name)) return "Start with a letter or a digit.";
  const n = [...name].length;
  if (n > NAME_MAX) return `Use at most ${NAME_MAX} characters (${n} now).`;
  if (!validName(name)) return "Use only letters, digits, “.”, “_” and “-”.";
  return null;
}

/** snapshotFile is where a name is saved: "snapshots/before.json", or "snapshots/<name>.json" while the name is not valid. */
export function snapshotFile(name: string): string {
  return `snapshots/${validName(name) ? name : "<name>"}.json`;
}

// ---- a comparison's words --------------------------------------------------------------------

export type Judgement = "better" | "worse" | "neutral";

/** A change: its text ("+97ms (+12%) · worse") and how it is judged, which is also its class. */
export type Delta = { text: string; judgement: Judgement };

const MINUS = "−";
const signOf = (x: number): string => (x < 0 ? MINUS : "+");
const judged = (text: string, judgement: Judgement): Delta => ({ text: judgement === "neutral" ? text : `${text} · ${judgement}`, judgement });

/**
 * latencyDelta is a duration's change, as deltaDur: the sign, the absolute change in the CLI's
 * format and, when the base is not zero, the percent change: "+97ms (+12%) · worse", "−40ms (−32%)
 * · better". Lower is better; a change under 1 % is neither and carries no word.
 */
export function latencyDelta(base: number, cur: number): Delta {
  const d = cur - base;
  const pct = base > 0 ? (d / base) * 100 : null;
  const text = `${signOf(d)}${dur(Math.abs(d))}${pct === null ? "" : ` (${signOf(pct)}${fixed(Math.abs(pct), 0)}%)`}`;
  const neutral = pct === null ? d === 0 : Math.abs(pct) < 1;
  return judged(text, neutral ? "neutral" : d < 0 ? "better" : "worse");
}

/** errorRateDelta is an error rate's change in percentage points: "+1.2 pp · worse"; under 0.05 pp is neither. */
export function errorRateDelta(base: number, cur: number): Delta {
  const pp = (cur - base) * 100;
  return judged(`${signOf(pp)}${fixed(Math.abs(pp), 1)} pp`, Math.abs(pp) < 0.05 ? "neutral" : pp < 0 ? "better" : "worse");
}

/** throughputDelta is a throughput's change, never judged: "+0.05 req/s". */
export function throughputDelta(base: number, cur: number): Delta {
  const d = cur - base;
  return judged(`${signOf(d)}${fixed(Math.abs(d), 2)} req/s`, "neutral");
}

/** rate is an error rate as a percentage with the given decimals, rounded as the CLI's %.<n>f does. */
const rate = (r: number, digits: number): string => `${fixed(r * 100, digits)}%`;

/** throughput is a rate of requests: "0.12/s". */
const throughput = (rps: number): string => `${fixed(rps, 2)}/s`;

/** One figure of the comparison: its name, its base and current values, and the change. */
export type CompareCell = { id: "p50" | "p95" | "p99" | "error-rate" | "throughput"; label: string; base: string; cur: string; delta: Delta };

/** compareCells are the comparison's five figures, in the prototype's order. */
export function compareCells(d: StatsDiff): CompareCell[] {
  const b = d.base;
  const c = d.cur;
  const latency = (id: "p50" | "p95" | "p99", key: "p50_ms" | "p95_ms" | "p99_ms"): CompareCell => ({
    id,
    label: id,
    base: dur(b.latency[key]),
    cur: dur(c.latency[key]),
    delta: latencyDelta(b.latency[key], c.latency[key]),
  });
  return [
    latency("p50", "p50_ms"),
    latency("p95", "p95_ms"),
    latency("p99", "p99_ms"),
    { id: "error-rate", label: "Error rate", base: rate(b.error_rate, 1), cur: rate(c.error_rate, 1), delta: errorRateDelta(b.error_rate, c.error_rate) },
    { id: "throughput", label: "Throughput", base: throughput(b.req_per_sec), cur: throughput(c.req_per_sec), delta: throughputDelta(b.req_per_sec, c.req_per_sec) },
  ];
}

export type Change = "changed" | "new" | "gone";

/** One endpoint of the comparison as its row reads it; a figure that does not exist reads "—". */
export type CompareRow = {
  key: string;
  service: string | null;
  endpoint: string;
  change: Change;
  baseP95: string;
  curP95: string;
  /** The p95 change; none for a new or gone endpoint. */
  delta: Delta | null;
  errors: string;
};

const ABSENT = "—";

/** compareRow is an endpoint of stats.Compare as its row reads: what changed, p95 then and now, and the error rate then → now. */
export function compareRow(e: EndpointDelta): CompareRow {
  const change: Change = e.new ? "new" : e.gone ? "gone" : "changed";
  return {
    key: `${e.service ?? ""}\u0000${e.method} ${e.route}`,
    service: e.service ?? null,
    endpoint: `${e.method} ${e.route}`,
    change,
    baseP95: e.new ? ABSENT : dur(e.base_p95_ms),
    curP95: e.gone ? ABSENT : dur(e.cur_p95_ms),
    delta: change === "changed" ? latencyDelta(e.base_p95_ms, e.cur_p95_ms) : null,
    errors: `${e.new ? ABSENT : rate(e.base_error_rate, 0)} → ${e.gone ? ABSENT : rate(e.cur_error_rate, 0)}`,
  };
}

// ---- scopes ----------------------------------------------------------------------------------

/** A scope as the API (stats.Scope) or the load view (LoadScope) holds it; null and empty are the whole buffer and all services. */
type ScopeLike = { services?: readonly string[]; last?: number | null };

const servicesText = (s: ScopeLike | null): string => (s?.services?.length ? s.services.join(", ") : "all services");

/** scopeWords is a scope as the list and the save dialog say it: "last 100 flows · all services", "whole buffer · billing". */
export function scopeWords(s: ScopeLike | null): string {
  return `${s?.last ? `last ${plural(s.last, "flow")}` : "whole buffer"} · ${servicesText(s)}`;
}

/**
 * mismatchText is the scope-mismatch warning (REQ-037 criterion 4): both scopes named, a baseline
 * without one read as the whole buffer and all services. "Scopes differ: baseline “before” covers
 * the last 100 flows, all services; now: whole buffer, all services. Deltas compare different
 * windows."
 */
export function mismatchText(name: string, base: Scope | null, now: ScopeLike): string {
  const then = `${base?.last ? `the last ${plural(base.last, "flow")}` : "the whole buffer"}, ${servicesText(base)}`;
  const cur = `${now.last ? `last ${plural(now.last, "flow")}` : "whole buffer"}, ${servicesText(now)}`;
  return `Scopes differ: baseline “${name}” covers ${then}; now: ${cur}. Deltas compare different windows.`;
}

// ---- when it was saved -----------------------------------------------------------------------

const MINUTE = 60_000;

/**
 * since is how long ago something happened, as the baseline list says it: "just now", "16 min ago"
 * under an hour, "5 h ago" under 36 hours, else "3 days ago". With long, the words are whole:
 * "16 minutes ago", "5 hours ago". A time in the future reads "just now".
 */
export function since(ms: number, long = false): string {
  const min = Math.floor(Math.max(0, ms) / MINUTE);
  if (min < 1) return "just now";
  if (min < 60) return long ? `${plural(min, "minute")} ago` : `${min} min ago`;
  const h = Math.floor(min / 60);
  if (h < 36) return long ? `${plural(h, "hour")} ago` : `${h} h ago`;
  return `${plural(Math.floor(h / 24), "day")} ago`;
}

/** savedAt is when a baseline was saved (or its file last changed), in ms since the epoch, or null when the core could not tell. */
export function savedAt(b: Pick<BaselineInfo, "saved_at">): number | null {
  const t = Date.parse(b.saved_at);
  return Number.isNaN(t) ? null : t;
}

/**
 * baseMeta is a baseline's line in the list: "saved 16 min ago · last 100 flows · all services";
 * a baseline without a scope reads "whole buffer · all services (no scope recorded)", and a file
 * that is no snapshot says so.
 */
export function baseMeta(b: BaselineInfo, nowMs: number): string {
  if (!b.readable) return "unreadable — not a snapshot file; comparison disabled";
  const at = savedAt(b);
  return `${at === null ? "" : `saved ${since(nowMs - at)} · `}${scopeWords(b.scope)}${b.scope === null ? " (no scope recorded)" : ""}`;
}

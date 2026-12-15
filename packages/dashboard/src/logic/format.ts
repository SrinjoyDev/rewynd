// How a recorded flow reads in the list (REQ-011): durations, flags and status as the CLI and the
// HTML export write them, the relative and absolute start times, and the tape's and duration bar's
// log scale. Pure functions over the list shape of model.Request, unit-tested in format.test.ts.

import type { ModelRequest } from "../api/types.ts";

/**
 * fixed formats x with the given decimals exactly as Go's fmt does (%.<digits>f): correctly
 * rounded from the double's exact value, with an exact half rounded to even. JavaScript's toFixed
 * rounds an exact half up instead, so 2.5 ms would read "3ms" where `rewynd ls` prints "2ms".
 */
export function fixed(x: number, digits: number): string {
  const rounded = x.toFixed(digits);
  if (!Number.isFinite(x) || Math.abs(x) >= 1e21) return rounded;
  const exact = x.toFixed(100); // every double used here has at most 100 decimals, so this is exact
  const dot = exact.indexOf(".");
  if (!/^50*$/.test(exact.slice(dot + 1 + digits))) return rounded;
  const down = exact.slice(0, digits > 0 ? dot + 1 + digits : dot);
  return Number(down.at(-1)) % 2 === 0 ? down : rounded;
}

/** plural is a count and its noun, singular for one: "1 error", "2 errors", "0 flows". */
export function plural(n: number, one: string, many = `${one}s`): string {
  return `${n} ${n === 1 ? one : many}`;
}

/** dur is the CLI's duration (cli.go dur): whole milliseconds below 1 s ("97ms"), else seconds with two decimals ("1.24s"). */
export function dur(ms: number): string {
  return ms >= 1000 ? `${fixed(ms / 1000, 2)}s` : `${fixed(ms, 0)}ms`;
}

export const isJob = (r: ModelRequest): boolean => r.kind === "job";

/** isError is the CLI's error flag: error is set, or the status is 500 or above. */
export const isError = (r: ModelRequest): boolean => r.error || r.status_code >= 500;

export const hasNPlusOne = (r: ModelRequest): boolean => (r.detections ?? []).some((d) => d.type === "n_plus_one");

/** SLOW_MS is the slow flag's threshold: the slow_request detection's 1,000 ms (detect.go), not the 500 ms slow filter. */
export const SLOW_MS = 1000;

export type Flag = "error" | "N+1" | "slow";

/**
 * flags are the CLI's flags() words for a row, in the CLI's order: error, N+1, slow. The CLI's
 * "job" word is the row's JOB badge instead, and an N+1 shows once however many statements repeat.
 */
export function flags(r: ModelRequest): Flag[] {
  const out: Flag[] = [];
  if (isError(r)) out.push("error");
  if (hasNPlusOne(r)) out.push("N+1");
  if (r.duration_ms >= SLOW_MS) out.push("slow");
  return out;
}

/** statusText is a status code, or ok/fail for a job; never a colour alone (NFR-014). */
export function statusText(r: ModelRequest): string {
  if (isJob(r)) return r.error ? "fail" : "ok";
  return r.status_code > 0 ? String(r.status_code) : "—";
}

export type Tone = "s-ok" | "s-warn" | "s-err" | "s-na";

/** codeTone is a status code's colour: red from 500, yellow from 400, green from 200, neutral below (none recorded). */
export function codeTone(c: number): Tone {
  return c >= 500 ? "s-err" : c >= 400 ? "s-warn" : c >= 200 ? "s-ok" : "s-na";
}

/** statusTone is the export's status colour (export.go statusClass): green for 2xx and job ok, yellow 4xx, red 5xx and job fail, else neutral. */
export function statusTone(r: ModelRequest): Tone {
  if (isJob(r)) return r.error ? "s-err" : "s-ok";
  return codeTone(r.status_code);
}

/** rowEdge is the row's 3 px status edge (design language v1): as the export, except that an ok job is mauve. */
export function rowEdge(r: ModelRequest): Tone | "s-job" {
  return isJob(r) && !r.error ? "s-job" : statusTone(r);
}

/** startedMs is a start time in milliseconds since the epoch; started_at is unix nanoseconds, approximate in JavaScript. */
export const startedMs = (r: Pick<ModelRequest, "started_at">): number => Math.floor(r.started_at / 1e6);

/** ago is how long ago a flow started: "14s ago", "3m ago", "1h 2m ago", "2d 5h ago". A start in the future reads "0s ago". */
export function ago(nowMs: number, startMs: number): string {
  const s = Math.max(0, Math.floor((nowMs - startMs) / 1000));
  if (s < 60) return `${s}s ago`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ago`;
  const h = Math.floor(m / 60);
  if (h < 24) return `${h}h ${m % 60}m ago`;
  return `${Math.floor(h / 24)}d ${h % 24}h ago`;
}

const pad = (n: number, w = 2) => String(n).padStart(w, "0");

/** localTime is the absolute local time with milliseconds: "2026-10-29 10:04:05.123". */
export function localTime(ms: number): string {
  const d = new Date(ms);
  return (
    `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ` +
    `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}.${pad(d.getMilliseconds(), 3)}`
  );
}

/** routeNote is "route <route>" when the route differs from the path (REQ-011 criterion 5), else "". */
export function routeNote(r: ModelRequest): string {
  return r.route && r.route !== r.path ? `route ${r.route}` : "";
}

// The design language's duration scale: log10(dur + 1) / log10(1241), so 1,240 ms fills it.
const SCALE = Math.log10(1241);

/** durScale is a duration's place on the log scale, from 0 to 1. */
export function durScale(ms: number): number {
  return Math.min(1, Math.max(0, Math.log10(Math.max(0, ms) + 1) / SCALE));
}

/** miniWidth is the row's duration bar width in percent: the log scale, at least 4. */
export const miniWidth = (ms: number): number => Math.max(4, durScale(ms) * 100);

/** tickHeight is a tape tick's height in pixels: 4 + 22 on the log scale. */
export const tickHeight = (ms: number): number => 4 + 22 * durScale(ms);

/** The four counts a row shows, titled "queries · outbound · logs · exceptions". */
export function countsOf(r: ModelRequest): [number, number, number, number] {
  const c = r.counts;
  return [c.queries, c.outbound, c.logs, c.exceptions];
}

/**
 * rowLabel is a row's accessible name:
 * "[Job ]<method> <path>, <status>, <duration>, <service>[, flagged error N+1 slow], <ago>".
 */
export function rowLabel(r: ModelRequest, agoText: string): string {
  const f = flags(r);
  const parts = [`${isJob(r) ? "Job " : ""}${r.method} ${r.path}`, statusText(r), dur(r.duration_ms)];
  if (r.service) parts.push(r.service);
  if (f.length > 0) parts.push(`flagged ${f.join(" ")}`);
  parts.push(agoText);
  return parts.join(", ");
}

/** arrivalSummary is the live region's summary of new arrivals: "4 new requests, 1 error". */
export function arrivalSummary(count: number, errors: number): string {
  const s = `${count} new ${count === 1 ? "request" : "requests"}`;
  return errors > 0 ? `${s}, ${errors} ${errors === 1 ? "error" : "errors"}` : s;
}

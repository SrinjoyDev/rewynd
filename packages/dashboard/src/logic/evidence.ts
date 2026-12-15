// Show evidence (REQ-020 criterion 4): what in the page a diagnosed problem points at. diag.Problem
// carries no pointer, so each problem's target is found again from its type and summary, by the
// rules diag.Diagnose (core/internal/diag/diag.go) and the detectors (core/internal/detect) wrote
// it with:
//
//   exception       the first exception whose "<type>: <message>" (or message) equals the summary,
//                   then its span
//   outbound_error  the outbound call whose "<METHOD> <url> -> <status>" equals it
//   query_error     the failed query whose "query failed: <statement>" equals it
//   n_plus_one      the group whose normalized statement is the detection's
//                   evidence.statement_normalized (else the first such query)
//   slow_query      that query's span
//   slow_request    the root span
//   any other type  its detection's row
//
// Problems list the detections first, in order, then exceptions, failed calls and failed queries,
// so the problem at index i < detections.length is detection i. A target that is not in the trace
// is null, and the page disables the control. Pure: evidence.test.ts.

import type { Detection, DiagProblem, Exception, ModelRequest, Outbound } from "../api/types.ts";
import { attrText, type Tree } from "./spanTree.ts";

export type Target =
  /** An exception: its own entry once the Exceptions section shows it, else its span. */
  | { kind: "exception"; exceptionId: string; spanId: string | null }
  | { kind: "span"; spanId: string }
  /** An N+1 group, by its key, and its first span. */
  | { kind: "group"; groupKey: string; spanId: string }
  /** A detection's row in the Problems block. */
  | { kind: "detection"; index: number };

// Go's unicode.IsSpace, which strings.Fields splits on (JavaScript's \s differs: it has U+FEFF, not U+0085).
const GO_SPACE = /[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+/;
const utf8 = new TextEncoder();
const fromUTF8 = new TextDecoder();

/**
 * oneLine is diag.go's oneLine: whitespace runs as one space, cut at 120 bytes with "...". A cut
 * inside a character leaves its bytes, which Go's JSON encoder writes as one U+FFFD each.
 */
export function oneLine(s: string): string {
  const joined = s.split(GO_SPACE).filter((w) => w !== "").join(" ");
  const bytes = utf8.encode(joined);
  if (bytes.length <= 120) return joined;
  let b = 120;
  while (b > 0 && (bytes[b]! & 0xc0) === 0x80) b--;
  return `${fromUTF8.decode(bytes.subarray(0, b))}${"\ufffd".repeat(120 - b)}...`;
}

/** exceptionSummary is how diag sums up an exception: "<type>: <message>", or the message alone. */
export const exceptionSummary = (e: Pick<Exception, "type" | "message">): string => (e.type ? `${e.type}: ${oneLine(e.message)}` : oneLine(e.message));

/** outboundSummary is diag.go's outboundSummary: "<METHOD> <url> -> <status>", GET when no method is recorded. */
export function outboundSummary(o: Pick<Outbound, "method" | "url" | "status_code">): string {
  const s = `${o.method || "GET"} ${o.url}`;
  return o.status_code && o.status_code > 0 ? `${s} -> ${o.status_code}` : s;
}

/** detectionOf is the detection a problem was made from, when it was made from one. */
export function detectionOf(p: DiagProblem, i: number, detections: readonly Detection[]): Detection | null {
  const d = detections[i];
  return d && d.type === p.type && (d.summary || d.title) === p.summary ? d : null;
}

/** evidenceTarget is what problem i of a request points at in the page, or null when the trace holds nothing to show. */
export function evidenceTarget(p: DiagProblem, i: number, r: ModelRequest, t: Tree): Target | null {
  const detections = r.detections ?? [];
  const d = detectionOf(p, i, detections);
  const inTrace = (spanId: string | undefined | null): spanId is string => !!spanId && t.index.has(spanId);
  if (d) {
    switch (d.type) {
      case "n_plus_one": {
        const stmt = d.evidence?.statement_normalized;
        if (typeof stmt !== "string") return null;
        for (const g of t.groups.values()) {
          if (g.group.kind === "query" && g.group.label === stmt && g.first >= 0) return { kind: "group", groupKey: g.group.key, spanId: g.group.spans[0]!.span_id };
        }
        const q = (r.queries ?? []).find((x) => (x.statement_normalized || x.statement) === stmt && inTrace(x.span_id));
        return q ? { kind: "span", spanId: q.span_id } : null;
      }
      case "slow_query": {
        // Several slow queries can share a statement and a duration: the m-th such detection is the m-th such query.
        const same = (x: Detection) => x.type === "slow_query" && x.evidence?.statement === d.evidence?.statement && x.evidence?.duration_ms === d.evidence?.duration_ms;
        const m = detections.slice(0, i).filter(same).length;
        const q = (r.queries ?? []).filter((x) => x.statement === d.evidence?.statement && x.duration_ms === d.evidence?.duration_ms)[m];
        return q && inTrace(q.span_id) ? { kind: "span", spanId: q.span_id } : null;
      }
      case "slow_request": {
        const root = rootIndex(t);
        return root < 0 ? null : { kind: "span", spanId: t.spans[root]!.span_id };
      }
      default:
        return { kind: "detection", index: i };
    }
  }
  switch (p.type) {
    case "exception": {
      const e = (r.exceptions ?? []).find((x) => exceptionSummary(x) === p.summary);
      return e ? { kind: "exception", exceptionId: e.id, spanId: inTrace(e.span_id) ? e.span_id : null } : null;
    }
    case "outbound_error": {
      const o = (r.outbound ?? []).find((x) => (x.error || (x.status_code ?? 0) >= 400) && outboundSummary(x) === p.summary);
      return o && inTrace(o.span_id) ? { kind: "span", spanId: o.span_id } : null;
    }
    case "query_error": {
      const q = (r.queries ?? []).find((x) => x.error && `query failed: ${oneLine(x.statement)}` === p.summary);
      return q && inTrace(q.span_id) ? { kind: "span", spanId: q.span_id } : null;
    }
    default:
      return null;
  }
}

/** rootIndex is the request's root span: the first top-level span that is not an orphan, else the first span; -1 with none. */
export function rootIndex(t: Tree): number {
  for (let i = 0; i < t.spans.length; i = t.end[i]!) if (!t.orphan[i]) return i;
  return t.spans.length > 0 ? 0 : -1;
}

/**
 * detectionFields are a detection's fields as the page lists them (REQ-024): its summary, its
 * suggestion, and every evidence key, sorted, each as text. Any type reads the same way, so a type
 * the dashboard does not know still shows everything it carries.
 */
export function detectionFields(d: Detection): [string, string][] {
  const out: [string, string][] = [["summary", d.summary]];
  if (d.suggestion) out.push(["suggestion", d.suggestion]);
  const ev = d.evidence ?? {};
  for (const k of Object.keys(ev).sort()) out.push([k, attrText(ev[k])]);
  return out;
}

// The Outbound section (prototype component outbound-table; REQ-025): every outbound HTTP call in
// start order, with its status in the list's colours ("—" when none was recorded), its method, its
// full URL as text (never a link: a recorded URL is untrusted, NFR-005), its service when the trace
// has several, and its duration. A call that answered 400 or more, or failed, is marked "failed":
// the same calls diag reports as outbound_error. Show in waterfall reveals, highlights and selects
// its span. The o key steps through the calls' spans, failed ones first (outboundOrder).
//
// Find hides a call whose method, URL and service do not hold the term; the service filter dims a
// call made by another service.

import type { Outbound as Call } from "../../api/types.ts";
import { codeTone } from "../../logic/format.ts";
import { fineDur, type Tree } from "../../logic/spanTree.ts";
import { matches } from "../../state/detail.ts";
import { itemClass, NoneLine, Section } from "./Sections.tsx";

/** isFailedCall is diag's outbound_error rule: a status of 400 or more, or an error. */
export const isFailedCall = (o: Pick<Call, "status_code" | "error">): boolean => !!o.error || (o.status_code ?? 0) >= 400;

/** callText is what the find looks in: the method, the URL and the service. */
export const callText = (o: Call): string => [o.method ?? "", o.url, o.service ?? ""].join(" ");

/**
 * outboundOrder is the order the o key visits the calls' spans in: the failed calls first, then the
 * rest, each in start order; calls whose span is not in the trace are skipped.
 */
export function outboundOrder(calls: readonly Call[], tree: Pick<Tree, "index">): string[] {
  const inTrace = calls.filter((o) => tree.index.has(o.span_id));
  return [...inTrace.filter(isFailedCall), ...inTrace.filter((o) => !isFailedCall(o))].map((o) => o.span_id);
}

/** nextOutbound is the span o goes to: the one after the selected span in order, wrapping, or the first; null with no calls. */
export function nextOutbound(order: readonly string[], selected: string | null): string | null {
  if (order.length === 0) return null;
  const at = selected === null ? -1 : order.indexOf(selected);
  return order[(at + 1) % order.length]!;
}

export function Outbound({ calls, count, multi, tree, onSpan }: { calls: readonly Call[]; count: number; multi: boolean; tree: Tree; onSpan: (spanId: string) => void }) {
  return (
    <Section id="outbound" title="Outbound" count={count}>
      {calls.length === 0 ? (
        <NoneLine testid="out-none">No outbound HTTP calls recorded.</NoneLine>
      ) : (
        <table class="out-table" data-testid="out-table">
          <thead>
            <tr>
              <th scope="col">Status</th>
              <th scope="col">Method</th>
              <th scope="col">URL</th>
              {multi && <th scope="col">Service</th>}
              <th scope="col" class="r">
                Duration
              </th>
              <th scope="col">
                <span class="sr-only">Waterfall</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {calls.map((o, i) => {
              const failed = isFailedCall(o);
              const status = o.status_code ?? 0;
              const m = matches(callText(o), o.service);
              return (
                <tr key={`${i}:${o.span_id}`} class={itemClass(failed ? "is-err" : "", m).trim() || undefined} data-testid="out-row">
                  <td class={`out-st ${codeTone(status)}`}>
                    {status > 0 ? status : "—"}
                    {failed && (
                      <>
                        {" "}
                        <span class="err-word">failed</span>
                      </>
                    )}
                  </td>
                  <td class="mono">{o.method}</td>
                  <td class="out-url">{o.url}</td>
                  {multi && <td>{o.service && <span class="svc-tag">{o.service}</span>}</td>}
                  <td class="r">{fineDur(o.duration_ms)}</td>
                  <td>
                    <button
                      type="button"
                      class="btn btn-sm"
                      data-testid="det-outbound-select"
                      disabled={!tree.index.has(o.span_id)}
                      onClick={() => onSpan(o.span_id)}
                    >
                      Show in waterfall
                    </button>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </Section>
  );
}

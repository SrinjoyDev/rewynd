// The Problems block (prototype component problems-block; REQ-020 criteria 2 to 4, REQ-024): right
// under the header, the problems of `rewynd diagnose <id> --json` in its order, item for item, each
// with its suggestion and a Show evidence control; "No problems detected" when there are none, which
// stays, because a clean result is information. Below them, every detection of the request, with its
// severity, title and type, and its summary, suggestion and evidence as key/value pairs, sorted: a
// detection type the dashboard does not know reads the same way, so nothing it carries is lost.

import type { Detection, RequestDetail } from "../../api/types.ts";
import { detectionFields, evidenceTarget, type Target } from "../../logic/evidence.ts";
import type { Tree } from "../../logic/spanTree.ts";
import { flashKey, sectionElement, sectionsVersion } from "../../state/detail.ts";

/** The title of Show evidence when the trace holds nothing to point at. */
export const NO_EVIDENCE = "Nothing in this trace to point at";

// A class names a type only by its letters, digits and underscores.
const cssName = (s: string) => s.replace(/[^a-z0-9_]/gi, "");

/** canShow reports whether a target is in the page now: an exception needs its own entry (REWYND-022's section) or its span. */
export function canShow(t: Target | null): t is Target {
  if (t === null) return false;
  return t.kind !== "exception" || t.spanId !== null || sectionElement(`exception:${t.exceptionId}`) !== null;
}

export function Problems({ d, tree, onEvidence }: { d: RequestDetail; tree: Tree; onEvidence: (t: Target) => void }) {
  const r = d.request;
  const problems = d.problems;
  const detections = r.detections ?? [];
  void sectionsVersion.value; // a section's entries make more targets reachable
  const flashing = flashKey.value;
  return (
    <section class="sec" id="det-problems" aria-labelledby="h-problems" data-testid="det-problems">
      <h2 class="sec-h" id="h-problems" tabIndex={-1}>
        Problems <span class="num">{problems.length}</span>
      </h2>
      {problems.length === 0 ? (
        <div class="prob-clean" data-testid="prob-clean">
          <CheckIcon />
          <p class="prob-clean-text">
            <strong>No problems detected.</strong> No exception, failed call, failed query, N+1 or slow request in this trace — the same answer{" "}
            <code class="mono">rewynd diagnose {d.short_id}</code> gives.
          </p>
        </div>
      ) : (
        <div class="probs" data-testid="probs">
          {problems.map((p, i) => {
            const target = evidenceTarget(p, i, r, tree);
            const ok = canShow(target);
            return (
              <div key={i} class={`prob p-${cssName(p.type)}`} data-testid="prob">
                <span class="prob-type">{p.type}</span>
                <div>
                  <div class="prob-sum mono" id={`prob-sum-${i}`}>
                    {p.summary}
                  </div>
                  {p.suggestion && <div class="prob-sugg">{p.suggestion}</div>}
                </div>
                <button
                  type="button"
                  class="btn btn-sm"
                  data-testid="det-problem-evidence"
                  aria-describedby={`prob-sum-${i}`}
                  disabled={!ok}
                  title={ok ? undefined : NO_EVIDENCE}
                  onClick={() => ok && onEvidence(target)}
                >
                  Show evidence
                </button>
              </div>
            );
          })}
        </div>
      )}
      {detections.length > 0 && (
        <div class="dets" role="group" aria-label="Detections" data-testid="dets">
          {detections.map((det, i) => (
            <DetectionItem key={i} d={det} index={i} flashing={flashing === `det-d-${i}`} />
          ))}
        </div>
      )}
    </section>
  );
}

const SEVERITIES = new Set(["high", "warn", "info"]);

function DetectionItem({ d, index, flashing }: { d: Detection; index: number; flashing: boolean }) {
  return (
    <details class={`det-d${flashing ? " flash" : ""}`} id={`det-d-${index}`} data-testid="det-d">
      <summary>
        <span class={`sev${SEVERITIES.has(d.severity) ? ` sev-${d.severity}` : ""}`}>{d.severity}</span>
        <span class="det-title">{d.title}</span>
        <span class="sec-note mono">{d.type}</span>
      </summary>
      <dl class="kv">
        {detectionFields(d).map(([k, v]) => (
          <div key={k} class="kv-row">
            <dt>{k}</dt>
            <dd>{v}</dd>
          </div>
        ))}
      </dl>
    </details>
  );
}

function CheckIcon() {
  return (
    <svg class="btn-icon ok-icon" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      <circle cx="8" cy="8" r="6.5" fill="none" stroke="currentColor" stroke-width="1.5" />
      <path d="M5 8.2l2 2 4-4.2" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

// The detail's sticky index (REQ-028, REQ-030): one link per section with its count, hot when there
// is something wrong in it; the services of a distributed trace and the service filter; and Find in
// trace. And what the sections share (REWYND-022): a section's frame (section.sec#det-<id> with its
// h2#h-<id> heading and count, the targets of the index, the find and Show evidence), the line an
// empty section reads, the "Not captured" note, and how an item meets the find and the service
// filter: hidden when it does not match the find, dimmed when it ran in another service.

import type { ComponentChildren, RefObject } from "preact";
import type { RequestDetail } from "../../api/types.ts";
import { clearFind, FIND_MAX, findDraft, serviceFilter, typeFind } from "../../state/detail.ts";

export type SectionId = "problems" | "exceptions" | "waterfall" | "queries" | "outbound" | "logs" | "request" | "response";

/** The detail's sections in page order, with the index's word for each. */
export const SECTIONS: readonly { id: SectionId; label: string }[] = [
  { id: "problems", label: "Problems" },
  { id: "exceptions", label: "Exceptions" },
  { id: "waterfall", label: "Spans" },
  { id: "queries", label: "Queries" },
  { id: "outbound", label: "Outbound" },
  { id: "logs", label: "Logs" },
  { id: "request", label: "Request" },
  { id: "response", label: "Response" },
];

/** sectionCounts is each section's count: problems, exceptions, spans, queries, calls, logs, and the request's and response's recorded headers. */
export function sectionCounts(d: RequestDetail): Record<SectionId, number> {
  const r = d.request;
  return {
    problems: d.problems.length,
    exceptions: r.counts.exceptions,
    waterfall: r.spans?.length ?? 0,
    queries: r.counts.queries,
    outbound: r.counts.outbound,
    logs: r.counts.logs,
    request: Object.keys(r.request?.headers ?? {}).length,
    response: Object.keys(r.response?.headers ?? {}).length,
  };
}

/** hotSections are the sections with something wrong in them: problems, exceptions, a failed outbound call. */
export function hotSections(d: RequestDetail): Set<SectionId> {
  const hot = new Set<SectionId>();
  if (d.problems.length > 0) hot.add("problems");
  if (d.request.counts.exceptions > 0) hot.add("exceptions");
  if ((d.request.outbound ?? []).some((o) => o.error || (o.status_code ?? 0) >= 400)) hot.add("outbound");
  return hot;
}

/** goToSection scrolls a section to the top of the detail and focuses its heading. */
export function goToSection(id: SectionId): void {
  const sec = document.getElementById(`det-${id}`);
  if (!sec) return;
  sec.scrollIntoView({ block: "start" });
  document.getElementById(`h-${id}`)?.focus({ preventScroll: true });
}

export function Index({ d, services, scroller }: { d: RequestDetail; services: readonly string[]; scroller: RefObject<HTMLElement> }) {
  const counts = sectionCounts(d);
  const hot = hotSections(d);
  const svc = serviceFilter.value;
  return (
    <div class="det-index" role="navigation" aria-label="Sections of this request" data-testid="det-index">
      <div class="det-index-links">
        {SECTIONS.map((s) => (
          <button key={s.id} type="button" class={`idx${hot.has(s.id) ? " is-hot" : ""}`} data-testid={`idx-${s.id}`} onClick={() => goToSection(s.id)}>
            {s.label} <span class="num">{counts[s.id]}</span>
          </button>
        ))}
      </div>
      {services.length > 1 && (
        <div class="det-services">
          <span class="svc-chain mono">{services.join(" → ")}</span>
          <label class="sr-only" for="det-svc-filter">
            Show one service
          </label>
          <select
            id="det-svc-filter"
            class="sel"
            data-testid="det-service-filter"
            value={svc ?? ""}
            onChange={(e) => (serviceFilter.value = e.currentTarget.value === "" ? null : e.currentTarget.value)}
          >
            <option value="">All services</option>
            {services.map((s) => (
              <option key={s} value={s}>
                Only {s}
              </option>
            ))}
          </select>
        </div>
      )}
      <div class="search det-find">
        <label class="sr-only" for="det-find">
          Find in this trace
        </label>
        <input
          id="det-find"
          type="search"
          maxLength={FIND_MAX}
          placeholder="Find in trace"
          autocomplete="off"
          spellcheck={false}
          data-testid="det-find"
          value={findDraft.value}
          onInput={(e) => typeFind(e.currentTarget.value)}
          onKeyDown={(e) => {
            if (e.key !== "Escape") return;
            // Esc clears the find and leaves the field; it never closes the detail from here.
            e.preventDefault();
            clearFind();
            scroller.current?.focus({ preventScroll: true });
          }}
        />
      </div>
    </div>
  );
}

/** Section is one of the detail's sections: its frame, its heading with its count (and, beside it, its tools), then what it shows. */
export function Section({ id, title, count, tools, children }: { id: SectionId; title: string; count: ComponentChildren; tools?: ComponentChildren; children?: ComponentChildren }) {
  const heading = (
    <h2 class="sec-h" id={`h-${id}`} tabIndex={-1}>
      {title} <span class="num">{count}</span>
    </h2>
  );
  return (
    <section class="sec" id={`det-${id}`} aria-labelledby={`h-${id}`} data-testid={`det-${id}`}>
      {tools === undefined ? (
        heading
      ) : (
        <div class="sec-head">
          {heading}
          {tools}
        </div>
      )}
      {children}
    </section>
  );
}

/** NoneLine is what a section reads when it has nothing to show. */
export function NoneLine({ children, testid }: { children: ComponentChildren; testid?: string }) {
  return (
    <p class="none-line" data-testid={testid}>
      {children}
    </p>
  );
}

/** NotCaptured says why a payload is not in the trace: its lead ("Not captured."), then the reason. */
export function NotCaptured({ lead, children, testid }: { lead: string; children: ComponentChildren; testid?: string }) {
  return (
    <div class="not-captured" data-testid={testid}>
      <strong>{lead}</strong> {children}
    </div>
  );
}

/** itemClass is a section item's class under the find and the service filter (matches()): hidden when not found, dimmed when from another service. */
export function itemClass(base: string, m: { found: boolean; inService: boolean }): string {
  return `${base}${m.found ? "" : " is-hidden"}${m.inService ? "" : " is-dim"}`;
}

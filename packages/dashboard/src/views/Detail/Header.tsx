// The detail's header (prototype component detail-header; REQ-020 criterion 1, REQ-030): the
// method or JOB operation, the path or job label, the status code or ok/fail (a word as well as a
// colour, NFR-014), the duration, and below them the entry service, the services of a distributed
// trace in order of first appearance, the absolute local start with milliseconds, the full trace
// id with a copy control, the route when it differs from the path, and what was recorded. The
// "updated" marker says what a later batch added (REQ-031 criterion 2). The action row (REWYND-023's
// Actions.tsx) comes last, after the metadata, when the detail gives it. Every recorded value is
// text (NFR-005).

import type { ComponentChildren } from "preact";
import type { RequestDetail } from "../../api/types.ts";
import { CopyButton } from "../../components/CopyButton.tsx";
import { ago, dur, isJob, localTime, plural, startedMs, statusText, statusTone } from "../../logic/format.ts";
import { updated } from "../../state/detail.ts";
import { now } from "../RequestRow.tsx";

/** recordedText is what a request recorded: "1 query · 0 outbound · 2 logs · 1 exception". */
export function recordedText(c: RequestDetail["request"]["counts"]): string {
  return [plural(c.queries, "query", "queries"), plural(c.outbound, "outbound", "outbound"), plural(c.logs, "log"), plural(c.exceptions, "exception")].join(" · ");
}

export function Header({ d, services, actions }: { d: RequestDetail; services: readonly string[]; actions?: ComponentChildren }) {
  const r = d.request;
  const job = isJob(r);
  const tone = job ? "s-job" : statusTone(r);
  const started = startedMs(r);
  const u = updated.value;
  return (
    <article class={`det-header ${tone}${job && r.error ? " is-fail" : ""}`} aria-labelledby="det-title" data-testid="det-header">
      <div class="dh-line">
        {/* The spaces keep the words apart in the heading's text; flex layout does not draw them. */}
        <h1 class="dh-h" id="det-title">
          {job && <span class="badge-job">JOB</span>} <span class="dh-method">{r.method}</span> <span class="dh-path mono">{r.path}</span>
        </h1>
        <span class="dh-status num" data-testid="det-status">
          {statusText(r)}
        </span>
        <span class="dh-dur num" data-testid="det-dur">
          {dur(r.duration_ms)}
        </span>
        {u && (
          <span class="updated" data-testid="det-updated">
            {u.text}
          </span>
        )}
      </div>
      <dl class="dh-meta">
        {r.service && (
          <div>
            <dt>entry service</dt>
            <dd class="mono" data-testid="det-entry">
              {r.service}
            </dd>
          </div>
        )}
        {services.length > 1 && (
          <div>
            <dt>services</dt>
            <dd class="mono svc-chain" data-testid="det-services">
              {services.join(" → ")}
            </dd>
          </div>
        )}
        <div>
          <dt>started</dt>
          <dd class="mono" data-testid="det-started">
            {localTime(started)} <span class="sec-note">({ago(now.value, started)})</span>
          </dd>
        </div>
        <div>
          <dt>trace</dt>
          <dd class="mono" data-testid="det-trace">
            {r.trace_id}
            <CopyButton text={r.trace_id} icon="full trace id" testid="det-copy-trace" />
          </dd>
        </div>
        {r.route && r.route !== r.path && (
          <div>
            <dt>route</dt>
            <dd class="mono" data-testid="det-route">
              {r.route}
            </dd>
          </div>
        )}
        <div>
          <dt>recorded</dt>
          <dd data-testid="det-recorded">{recordedText(r.counts)}</dd>
        </div>
      </dl>
      {actions}
    </article>
  );
}

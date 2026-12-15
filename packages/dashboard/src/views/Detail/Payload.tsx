// The Request and Response sections (prototype component payload-panel; REQ-029, REQ-041 criterion
// 6, NFR-005): the recorded headers sorted by key, each value with its copy control, a redacted
// value as the chip (and nothing to copy); the recorded query parameters; and the body, which a
// JSON body shows pretty-printed (logic/prettyJson.ts: its own tokens re-indented, so numbers and
// key order stay exact) with a raw view, anything else raw. A body the capture shim cut at 16 KB
// (truncated, or ending "...[truncated]") is always raw and says so. When nothing was recorded, the
// section says why: a job has no HTTP request or response; an OpenTelemetry SDK without rewynd's
// shim sends no headers or bodies; response bodies are never captured in this release.
//
// Every recorded header, parameter and body is text, never markup, a link or a style (NFR-005).

import { useMemo, useState } from "preact/hooks";
import type { HTTPPayload, ModelRequest } from "../../api/types.ts";
import { CopyButton } from "../../components/CopyButton.tsx";
import { isRedacted, Value } from "../../components/Redacted.tsx";
import { fixed } from "../../logic/format.ts";
import { format } from "../../logic/prettyJson.ts";
import { NotCaptured, Section } from "./Sections.tsx";

/** How the Node shim ends a body it cut at 16 KB (core/internal/redact/json.go truncatedSuffix). */
export const TRUNCATED_SUFFIX = "...[truncated]";

export const NOT_CAPTURED = "This trace came through an OpenTelemetry SDK that does not send rewynd's header and body attributes.";
export const NO_RESPONSE_BODY = "Response bodies are not captured in this release — rewynd records response headers only.";
export const TRUNCATED_NOTE = "truncated at 16 KB by the capture shim — shown raw, because it no longer parses as JSON";

/** notApplicable is why a job's request or response section is empty. */
export const notApplicable = (side: "request" | "response"): string =>
  `A job has no HTTP ${side} — its context is the consumer span's messaging attributes (select the span above).`;

/** noBodyLine is what a request with headers and no body reads: GET and HEAD send none; anything else recorded none. */
export const noBodyLine = (method: string): string => (/^(GET|HEAD)$/i.test(method) ? `No body was sent with this ${method.toUpperCase()}.` : "No body was recorded.");

/** isTruncated reports whether the shim cut a body: its truncated flag, or the suffix it appends. */
export const isTruncated = (p: Pick<HTTPPayload, "truncated" | "body">): boolean => !!p.truncated || (p.body ?? "").endsWith(TRUNCATED_SUFFIX);

/** sortedPairs are a map's entries sorted by key. */
export const sortedPairs = (m: Record<string, string> | undefined): [string, string][] =>
  Object.entries(m ?? {}).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));

/** bodyKB is a body's size in KB with one decimal, from its UTF-8 bytes. */
export const bodyKB = (body: string): string => fixed(new TextEncoder().encode(body).length / 1024, 1);

/** What a request's or response's section shows: not applicable (a job), not captured (nothing recorded), or the payload. */
export type PayloadState = { kind: "job" } | { kind: "none" } | { kind: "payload"; p: HTTPPayload };

/** payloadState is what a request's or response's section shows. */
export function payloadState(r: Pick<ModelRequest, "kind" | "request" | "response">, side: "request" | "response"): PayloadState {
  if (r.kind === "job") return { kind: "job" };
  const p = side === "request" ? r.request : r.response;
  return p ? { kind: "payload", p } : { kind: "none" };
}

export function Payload({ r, side, count }: { r: ModelRequest; side: "request" | "response"; count: number }) {
  const st = payloadState(r, side);
  return (
    <Section id={side} title={side === "request" ? "Request" : "Response"} count={count}>
      {st.kind === "job" ? (
        <NotCaptured lead="Not applicable." testid={`${side}-na`}>
          {notApplicable(side)}
        </NotCaptured>
      ) : st.kind === "none" ? (
        <NotCaptured lead="Not captured." testid={`${side}-none`}>
          {NOT_CAPTURED}
        </NotCaptured>
      ) : (
        <Shown key={r.id} p={st.p} side={side} method={r.method} />
      )}
    </Section>
  );
}

function Shown({ p, side, method }: { p: HTTPPayload; side: "request" | "response"; method: string }) {
  const headers = sortedPairs(p.headers);
  const query = sortedPairs(p.query);
  const body = p.body ?? "";
  return (
    <div class="pay" data-testid={`${side}-pay`}>
      {headers.length > 0 && (
        <div>
          <p class="pay-sub">Headers · {headers.length}</p>
          <Pairs pairs={headers} testid={`${side}-headers`} />
        </div>
      )}
      {query.length > 0 && (
        <div>
          <p class="pay-sub">Query parameters</p>
          <Pairs pairs={query} testid={`${side}-query`} />
        </div>
      )}
      {body !== "" ? (
        <Body body={body} truncated={isTruncated(p)} side={side} />
      ) : side === "response" ? (
        <NotCaptured lead="Body not captured." testid="response-no-body">
          {NO_RESPONSE_BODY}
        </NotCaptured>
      ) : (
        <p class="pay-sub" data-testid="request-no-body">
          {noBodyLine(method)}
        </p>
      )}
    </div>
  );
}

/** Pairs is a key/value table: the key heads its row, a redacted value is the chip and has no copy control. */
function Pairs({ pairs, testid }: { pairs: [string, string][]; testid: string }) {
  return (
    <table class="hdr-table" data-testid={testid}>
      <tbody>
        {pairs.map(([k, v]) => (
          <tr key={k}>
            <th scope="row">{k}</th>
            <td>
              <Value text={v} />
            </td>
            <td>{!isRedacted(v) && <CopyButton text={v} icon={`${k} value`} />}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function Body({ body, truncated, side }: { body: string; truncated: boolean; side: "request" | "response" }) {
  const pretty = useMemo(() => (truncated ? null : format(body)), [body, truncated]);
  const [raw, setRaw] = useState(false);
  const text = pretty !== null && !raw ? pretty : body;
  return (
    <div>
      <p class="pay-sub">
        <span>Body · {bodyKB(body)} KB</span>
        {truncated && (
          <span class="trunc" data-testid={`${side}-trunc`}>
            {TRUNCATED_NOTE}
          </span>
        )}
        {pretty !== null && (
          <span class="pay-view" role="group" aria-label="Body view">
            <button type="button" class="btn btn-sm" aria-pressed={!raw} data-testid="det-body-pretty" onClick={() => setRaw(false)}>
              Pretty JSON
            </button>
            <button type="button" class="btn btn-sm" aria-pressed={raw} data-testid="det-body-raw" onClick={() => setRaw(true)}>
              Raw
            </button>
          </span>
        )}
        <CopyButton text={body} shows="body" what="body" testid={`${side}-copy-body`} />
      </p>
      <pre
        class={`body-pre${truncated ? " is-trunc" : ""}`}
        data-testid={`${side}-body`}
        // A cut body scrolls in its box: the keyboard reaches it there.
        tabIndex={truncated ? 0 : undefined}
        role={truncated ? "region" : undefined}
        aria-label={truncated ? `${side === "request" ? "Request" : "Response"} body` : undefined}
      >
        <Value text={text} />
      </pre>
    </div>
  );
}

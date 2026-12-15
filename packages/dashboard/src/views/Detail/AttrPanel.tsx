// The selected span's attributes (prototype component attr-panel; REQ-021 criterion 6): what the
// span is (type, service, status, start with its offset from the request's start, duration, ids),
// then every attribute sorted by key, with the shim's carriers (rewynd.*) and the core's derived
// db.statement.norm hidden, because their own sections show them. A redacted value ([redacted], or
// a [redacted:<kind>] the core left in a text) is marked as a redaction, never shown as if it were
// the value (REQ-041 criterion 6). Esc closes the panel before it closes the detail.

import type { ModelRequest, Span } from "../../api/types.ts";
import { Value } from "../../components/Redacted.tsx";
import { XIcon } from "../../components/XIcon.tsx";
import { localTime } from "../../logic/format.ts";
import { attrText, fineDur, isInternalKey } from "../../logic/spanTree.ts";
import { selectSpan } from "../../state/detail.ts";

/** attributesOf is a span's shown attributes, sorted by key, and the internal keys it hides. */
export function attributesOf(s: Pick<Span, "attributes">): { shown: [string, string][]; hidden: string[] } {
  const keys = Object.keys(s.attributes ?? {}).sort();
  return {
    shown: keys.filter((k) => !isInternalKey(k)).map((k) => [k, attrText(s.attributes![k])]),
    hidden: keys.filter(isInternalKey),
  };
}

/** offsetText is a span's start relative to the request's: "+12.4ms", "−3.0ms" before it. */
export function offsetText(r: Pick<ModelRequest, "started_at">, s: Pick<Span, "started_at">): string {
  const ms = (s.started_at - r.started_at) / 1e6;
  return ms < 0 ? `−${fineDur(-ms)}` : `+${fineDur(ms)}`;
}

export function AttrPanel({ r, s }: { r: ModelRequest; s: Span }) {
  const { shown, hidden } = attributesOf(s);
  return (
    <aside class="det-attrs" aria-labelledby="h-attrs" data-testid="det-attrs">
      <div class="attrs-head">
        <h2 class="sec-h" id="h-attrs">
          Span
        </h2>
        <button type="button" class="icon-btn" aria-label="Close span attributes" data-testid="det-attrs-close" onClick={() => selectSpan(null)}>
          <XIcon />
        </button>
      </div>
      <p class="attrs-name" data-testid="attrs-name">
        {s.name}
      </p>
      <dl class="kv" data-testid="attrs-span">
        <Pair k="type" v={s.type} />
        <Pair k="service" v={s.service ?? "—"} />
        <Pair k="status" v={s.status ?? "unset"} />
        <Pair k="start" v={`${localTime(Math.floor(s.started_at / 1e6))} (${offsetText(r, s)})`} />
        <Pair k="duration" v={fineDur(s.duration_ms)} />
        <Pair k="span_id" v={s.span_id} />
        <Pair k="parent_span_id" v={s.parent_span_id || "—"} />
      </dl>
      <h3 class="sec-h">Attributes · {shown.length}</h3>
      <dl class="kv" data-testid="attrs-list">
        {shown.map(([k, v]) => (
          <div key={k} class="kv-row">
            <dt>{k}</dt>
            <dd>
              <Value text={v} />
            </dd>
          </div>
        ))}
      </dl>
      {hidden.length > 0 && (
        <p class="attrs-note" data-testid="attrs-note">
          {hidden.length} internal {hidden.length === 1 ? "key" : "keys"} hidden ({hidden.join(", ")}) — shown in their own sections.
        </p>
      )}
    </aside>
  );
}

function Pair({ k, v }: { k: string; v: string }) {
  return (
    <div class="kv-row">
      <dt>{k}</dt>
      <dd>{v}</dd>
    </div>
  );
}

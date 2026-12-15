// The redaction chip (REQ-041 criterion 6, REQ-029 criterion 1): a value the core redacted before
// it stored it ([redacted] for a whole value, [redacted:jwt] and its kin inside a text) is marked
// as a redaction, never shown as if it were the value, so the developer knows a value existed and
// was hidden. The chip carries its words and a title, never colour alone. The attribute panel,
// the queries' parameters, the logs' attributes, the headers and the bodies all show it this way.

/** What the chip's title says. */
export const REDACTED_TITLE = "Redacted before it reached disk — the value existed and is hidden";

// The core's redaction markers.
const MARKER = /\[redacted(?::[a-z_]+)?\]/g;

/** isRedacted reports whether a recorded value is a redaction marker and nothing else. */
export const isRedacted = (text: string): boolean => /^\[redacted(?::[a-z_]+)?\]$/.test(text);

/** redactedParts splits a recorded text into its plain runs and its redaction markers, in order. */
export function redactedParts(text: string): { text: string; redacted: boolean }[] {
  const out: { text: string; redacted: boolean }[] = [];
  let at = 0;
  for (const m of text.matchAll(MARKER)) {
    if (m.index > at) out.push({ text: text.slice(at, m.index), redacted: false });
    out.push({ text: m[0], redacted: true });
    at = m.index + m[0].length;
  }
  if (at < text.length || out.length === 0) out.push({ text: text.slice(at), redacted: false });
  return out;
}

/** Redacted is the chip for one marker. */
export function Redacted({ text = "[redacted]" }: { text?: string }) {
  return (
    <span class="redacted" title={REDACTED_TITLE}>
      {text}
    </span>
  );
}

/** Value is a recorded value as text, its redaction markers as chips. */
export function Value({ text }: { text: string }) {
  return (
    <>
      {redactedParts(text).map((p, i) => (p.redacted ? <Redacted key={i} text={p.text} /> : p.text))}
    </>
  );
}

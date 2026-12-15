// The Exceptions section (prototype component exception-card; REQ-027, REQ-020 criterion 4): the
// request's exceptions grouped by type and message, as diag groups them, each group once with
// "×n" when it was recorded more than once; its message and its full stack in monospace, line
// breaks kept, the application's frames brighter than the libraries'; a stack over 30 lines shows
// its first 30 until "Show all"; the span it was recorded on, as a link that reveals and selects it
// in the waterfall; and a copy of the full stack. Each card is Show evidence's target for its
// exceptions (registerSection "exception:<id>").
//
// Find hides a card whose type, message and stack do not hold the term; the service filter dims a
// card recorded on a span of another service. Recorded text stays text (NFR-005).

import { useLayoutEffect, useRef, useState } from "preact/hooks";
import type { Exception } from "../../api/types.ts";
import { CopyButton } from "../../components/CopyButton.tsx";
import type { Tree } from "../../logic/spanTree.ts";
import { matches, registerSection } from "../../state/detail.ts";
import { itemClass, NoneLine, Section } from "./Sections.tsx";

/** A stack longer than this shows its first STACK_LINES lines until "Show all". */
export const STACK_LINES = 30;

// A library's frame: Node's own modules, node_modules, Python's standard library and site-packages.
const LIB = /node_modules|node:internal|node:events|site-packages|\/lib\/python/;
// A frame with its file and line: JavaScript, Java and .NET ("at …:12", "at … in …:line 12"),
// Python ('File "…", line 12'), Go ("\t/app/main.go:42 +0x1d").
const FRAME = /^\s*(?:at\s.*:(?:line )?\d+|File ".*", line \d+|[^\s:]+:\d+(?::\d+)?(?:[\s)]|$))/;

/** frameClass is how a stack line reads: a library's frame faint, the application's bright, anything else (the message) as it is. */
export function frameClass(line: string): "fr-lib" | "fr-app" | "" {
  if (LIB.test(line)) return "fr-lib";
  return FRAME.test(line) ? "fr-app" : "";
}

/** stackLines are a stack's lines; none for an empty stack. */
export const stackLines = (stack: string | undefined): string[] => (stack ? stack.split(/\r?\n/) : []);

export type ExceptionGroup = { key: string; exceptions: Exception[] };

/** exceptionGroups groups exceptions by type and message (diag's rule, not the export's message alone), in the order each was first recorded. */
export function exceptionGroups(xs: readonly Exception[]): ExceptionGroup[] {
  const by = new Map<string, ExceptionGroup>();
  for (const e of xs) {
    const key = `${e.type ?? ""}\x00${e.message}`;
    const g = by.get(key);
    if (g) g.exceptions.push(e);
    else by.set(key, { key, exceptions: [e] });
  }
  return [...by.values()];
}

/** exceptionText is what the find looks in: the type, the message and the stack. */
export const exceptionText = (e: Exception): string => [e.type ?? "", e.message, e.stack ?? ""].join("\n");

export function Exceptions({ exceptions, count, tree, onSpan }: { exceptions: readonly Exception[]; count: number; tree: Tree; onSpan: (spanId: string) => void }) {
  const groups = exceptionGroups(exceptions);
  return (
    <Section id="exceptions" title="Exceptions" count={count}>
      {groups.length === 0 ? (
        <NoneLine testid="exc-none">No exceptions recorded.</NoneLine>
      ) : (
        groups.map((g) => <ExceptionCard key={g.exceptions[0]!.id} g={g} tree={tree} onSpan={onSpan} />)
      )}
    </Section>
  );
}

function ExceptionCard({ g, tree, onSpan }: { g: ExceptionGroup; tree: Tree; onSpan: (spanId: string) => void }) {
  const card = useRef<HTMLDivElement>(null);
  const [all, setAll] = useState(false);
  const e = g.exceptions[0]!;
  const ids = g.exceptions.map((x) => x.id).join("\x00");
  // Show evidence finds the card under each of its exceptions' ids.
  useLayoutEffect(() => {
    const el = card.current;
    if (!el) return;
    const drops = g.exceptions.map((x) => registerSection(`exception:${x.id}`, el));
    return () => drops.forEach((drop) => drop());
  }, [ids]);

  const at = e.span_id ? tree.index.get(e.span_id) : undefined;
  const span = at === undefined ? undefined : tree.spans[at];
  // The group stays while any of its exceptions matches the find.
  const each = g.exceptions.map((x) => matches(exceptionText(x), span?.service));
  const m = { found: each.some((x) => x.found), inService: each[0]!.inService };
  const lines = stackLines(e.stack);
  const long = lines.length > STACK_LINES;
  const shown = long && !all ? lines.slice(0, STACK_LINES) : lines;
  const stackId = `exc-stack-${e.id}`;
  return (
    <div ref={card} class={itemClass("exc", m)} tabIndex={-1} data-testid="exc">
      <div class="exc-head">
        <span class="exc-type">{e.type}</span>
        <span class="exc-msg">{e.message}</span>
        {g.exceptions.length > 1 && <span class="exc-x">×{g.exceptions.length}</span>}
      </div>
      {lines.length > 0 && (
        <pre class="stack" id={stackId} data-testid="exc-stack">
          {shown.map((line, i) => (
            <span key={i} class={frameClass(line) || undefined}>
              {line}
              {i < shown.length - 1 ? "\n" : ""}
            </span>
          ))}
        </pre>
      )}
      <div class="exc-meta">
        {span && (
          <span>
            recorded on span{" "}
            <button type="button" class="linkish" data-testid="exc-span" onClick={() => onSpan(span.span_id)}>
              {span.name || span.type}
            </button>
          </span>
        )}
        {lines.length > 0 && <span data-testid="exc-lines">{lines.length === 1 ? "1 line" : `${lines.length} lines`}</span>}
        {long && (
          <button type="button" class="btn btn-sm" aria-expanded={all} aria-controls={stackId} data-testid="det-stack-showall" onClick={() => setAll(!all)}>
            {all ? `Show first ${STACK_LINES} lines` : `Show all ${lines.length} lines`}
          </button>
        )}
        {lines.length > 0 && <CopyButton text={e.stack!} shows="stack" what="stack" testid="exc-copy" />}
      </div>
    </div>
  );
}

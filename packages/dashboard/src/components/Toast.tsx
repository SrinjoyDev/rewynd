// The toast (prototype component toast; NFR-014): a short confirmation of what an action did, such
// as "Saved baseline ‘before’ — snapshots/before.json". The page has one, mounted once by the shell:
// one polite live region (div.toast, role=status), so a screen reader hears each message once and
// is never interrupted. One message at a time: a new one replaces the one shown and restarts its
// 2.6 s. show() is the whole interface; any view may call it (REWYND-023 does).

import { useEffect, useState } from "preact/hooks";

/** How long a message stays. */
export const TOAST_MS = 2600;
/** How long the text stays after the toast fades, so it fades out with its words. */
const FADE_MS = 300;

type Shown = { text: string; error: boolean; on: boolean; n: number };

let shown: Shown | null = null;
let listener: ((s: Shown | null) => void) | null = null;
let hideTimer: ReturnType<typeof setTimeout> | null = null;
let clearTimer: ReturnType<typeof setTimeout> | null = null;
let n = 0;

function publish(s: Shown | null): void {
  shown = s;
  listener?.(s);
}

/** show puts a message in the toast for 2.6 s, replacing any shown; error marks a failure. */
export function show(message: string, opts: { error?: boolean } = {}): void {
  if (hideTimer !== null) clearTimeout(hideTimer);
  if (clearTimer !== null) clearTimeout(clearTimer);
  const s: Shown = { text: message, error: opts.error ?? false, on: true, n: ++n };
  publish(s);
  hideTimer = setTimeout(() => {
    hideTimer = null;
    publish({ ...s, on: false });
    clearTimer = setTimeout(() => {
      clearTimer = null;
      publish(null);
    }, FADE_MS);
  }, TOAST_MS);
}

/** Toast is the page's one toast region; the shell renders it once. */
export function Toast() {
  const [s, setS] = useState<Shown | null>(shown);
  useEffect(() => {
    listener = setS;
    setS(shown);
    return () => {
      if (listener === setS) listener = null;
    };
  }, []);
  const cls = `toast${s?.on ? " is-on" : ""}${s?.error ? " is-err" : ""}`;
  return (
    <div class={cls} role="status" aria-live="polite" data-testid="toast">
      {/* A new node per message, so the same words twice are announced twice. */}
      {s && <span key={s.n}>{s.text}</span>}
    </div>
  );
}

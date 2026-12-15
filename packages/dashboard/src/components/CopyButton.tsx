// The dashboard's one copy control and its one clipboard path (prototype actions onb-copy,
// req-copy-start-cmd, se-copy-status, agent-copy, det-copy-agent, det-copy-json, det-copy-link;
// REQ-052, REQ-053, REQ-070 criterion 2, REQ-071 criterion 1, REQ-073): it copies its text, reads
// "Copied" for 2 s, and says so in the page's one toast, which a screen reader hears.
//
// When the clipboard refuses (a denied permission, an insecure context, or no Clipboard API), every
// copy falls back the same way (REQ-052 criterion 3): the fallback dialog (#ov-json, mounted once by
// the shell) shows the text in a read-only text area, focused and fully selected, with "Select and
// copy", and gives focus back to the control when it closes.
//
// Text that is still being fetched when the control is pressed (Copy JSON's ?format=cli bytes) is
// written inside the click, as Safari requires: where ClipboardItem exists it is handed the fetch's
// promise; otherwise the text is written once it has arrived. A failed fetch is the caller's to say.
//
// The control's accessible name starts with its visible words ("Copy", "Copy rewynd ui", "Copy for
// agent") and names what it copies, so several Copy controls on one page tell themselves apart (WCAG
// 2.5.3). An icon-only control (the detail's trace id) shows no words, and names what it copies in
// its own words instead ("Copy full trace id"). A control that copies a long text (a statement, a
// stack, a body, the JSON) names it in words too ("Copy stack"), so neither its name nor the toast
// reads the text out.

import type { ComponentChildren } from "preact";
import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { show } from "./Toast.tsx";
import { XIcon } from "./XIcon.tsx";

/** How long the control reads "Copied". */
export const COPIED_MS = 2000;

/** copyText writes text to the clipboard, and reports whether the browser let it. */
export async function copyText(text: string): Promise<boolean> {
  try {
    if (typeof navigator === "undefined" || !navigator.clipboard) return false;
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}

/**
 * copy puts text on the clipboard, or, when the browser refuses, shows it selected in the fallback
 * dialog; it reports whether the clipboard took it.
 */
export async function copy(text: string): Promise<boolean> {
  if (await copyText(text)) return true;
  showFallback(text);
  return false;
}

/**
 * copyFetched copies text that is still arriving. Call it inside the click: the clipboard write
 * starts before anything is awaited. It rejects as text does (the fetch failed), and otherwise
 * reports whether the clipboard took the text, the fallback dialog showing it when not.
 */
export async function copyFetched(text: Promise<string>): Promise<boolean> {
  const write = writeLater(text);
  if (write !== null && (await write)) return true;
  return copy(await text);
}

// writeLater starts a clipboard write of text before it arrives, where the browser can (ClipboardItem
// with a promise); null where it cannot. It reports false when the write did not happen.
function writeLater(text: Promise<string>): Promise<boolean> | null {
  if (typeof ClipboardItem === "undefined" || typeof navigator === "undefined" || !navigator.clipboard?.write) return null;
  const blob = text.then((t) => new Blob([t], { type: "text/plain" }));
  blob.catch(() => undefined); // a failed fetch is reported through text, never as an unhandled rejection here
  try {
    const item = new ClipboardItem({ "text/plain": blob });
    return navigator.clipboard.write([item]).then(
      () => true,
      () => false,
    );
  } catch {
    return null;
  }
}

type Fallback = { text: string; opener: HTMLElement | null; n: number };

let fallback: Fallback | null = null;
let fallbackListener: ((f: Fallback | null) => void) | null = null;
let fallbacks = 0;

/** showFallback opens the fallback dialog with text selected; focus goes back where it was when it closes. */
export function showFallback(text: string): void {
  const opener = typeof document !== "undefined" && document.activeElement instanceof HTMLElement ? document.activeElement : null;
  fallback = { text, opener, n: ++fallbacks };
  fallbackListener?.(fallback);
}

/** CopyFallback is the page's one fallback dialog (#ov-json); the shell renders it once. */
export function CopyFallback() {
  const [f, setF] = useState<Fallback | null>(fallback);
  const dialog = useRef<HTMLDialogElement>(null);
  const area = useRef<HTMLTextAreaElement>(null);
  useEffect(() => {
    fallbackListener = setF;
    setF(fallback);
    return () => {
      if (fallbackListener === setF) fallbackListener = null;
    };
  }, []);
  useLayoutEffect(() => {
    const d = dialog.current;
    if (!d || f === null) return;
    if (!d.open) d.showModal();
    const a = area.current;
    if (!a) return;
    a.focus();
    a.select();
    a.scrollTop = 0; // all of it selected, read from its start
  }, [f?.n]);

  const close = () => dialog.current?.close();
  return (
    <dialog
      ref={dialog}
      id="ov-json"
      class="dlg dlg-wide"
      aria-labelledby="ov-json-h"
      data-testid="ov-json"
      onClose={() => {
        const opener = fallback?.opener;
        fallback = null;
        setF(null);
        if (opener?.isConnected) opener.focus();
      }}
    >
      <div class="dlg-head">
        <h2 id="ov-json-h">Select and copy</h2>
        <button type="button" class="icon-btn" aria-label="Close" onClick={close}>
          <XIcon />
        </button>
      </div>
      <p class="dlg-note">
        The browser did not allow clipboard access. The text is selected — press <kbd>Ctrl</kbd>/<kbd>⌘</kbd> <kbd>C</kbd>.
      </p>
      <label class="sr-only" for="ov-json-ta">
        Text to copy
      </label>
      <textarea ref={area} id="ov-json-ta" class="mono" rows={16} readOnly value={f?.text ?? ""} onFocus={(e) => e.currentTarget.select()} />
    </dialog>
  );
}

export type CopyButtonProps = {
  /** What is copied, or how to fetch it when pressed (the fetch's failure goes to onFail). */
  text: string | (() => Promise<string>);
  /** What the control shows after "Copy", such as <span class="mono">rewynd ui</span>; nothing for a bare "Copy". */
  shows?: ComponentChildren;
  /** Keep those words after "Copied" too: "Copied for agent", "Copied JSON". */
  keep?: boolean;
  class?: string;
  id?: string;
  testid?: string;
  /** An icon-only control: no words, and this as what its accessible name says it copies ("full trace id"). */
  icon?: string;
  /** What its accessible name and the toast say it copies ("stack"), instead of the text itself. */
  what?: string;
  /** The icon before the words, instead of the copy icon. */
  glyph?: ComponentChildren;
  /** What the toast says once the text is copied, instead of "Copied …". */
  toast?: (text: string) => string;
  /** Why the control cannot copy now: it is disabled, with this as its title. */
  blocked?: string | null;
  describedBy?: string;
  /** A fetched text did not arrive. */
  onFail?: (err: unknown) => void;
};

export function CopyButton(props: CopyButtonProps) {
  const { text, shows, keep = false, class: cls = "btn btn-sm", id, testid, icon, what, glyph, toast, blocked = null, describedBy, onFail } = props;
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    if (!copied) return;
    const t = setTimeout(() => setCopied(false), COPIED_MS);
    return () => clearTimeout(t);
  }, [copied]);

  const named = what ?? (typeof text === "string" ? text : "");
  const confirm = (t: string) => {
    setCopied(true);
    show(toast ? toast(t) : what === undefined ? `Copied ‘${t}’` : `Copied ${what}`);
  };
  const onClick = () => {
    if (typeof text === "string") {
      void copy(text).then((ok) => ok && confirm(text));
      return;
    }
    // The fetch starts and the clipboard write is handed its promise inside this click.
    const fetched = text();
    copyFetched(fetched).then(
      async (ok) => ok && confirm(await fetched),
      (err: unknown) => onFail?.(err),
    );
  };

  const words = icon === undefined && (
    <span data-label="">
      {copied ? "Copied" : "Copy"}
      {shows !== undefined && (keep || !copied) && <> {shows}</>}
    </span>
  );
  return (
    <button
      type="button"
      class={icon === undefined ? cls : "icon-btn"}
      id={id}
      data-testid={testid}
      aria-label={`${copied ? "Copied" : "Copy"} ${icon ?? named}`}
      aria-describedby={describedBy}
      title={blocked ?? (icon === undefined ? undefined : `${copied ? "Copied" : "Copy"} ${icon}`)}
      disabled={blocked !== null}
      onClick={onClick}
    >
      {glyph ?? <CopyIcon />}
      {words}
    </button>
  );
}

/** The copy icon: two sheets. Decorative: the control's words carry it. */
export function CopyIcon() {
  return (
    <svg class="btn-icon" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      <rect x="5.5" y="5.5" width="8" height="8" rx="1.5" fill="none" stroke="currentColor" stroke-width="1.5" />
      <path d="M10.5 3.5v-.5A1.5 1.5 0 0 0 9 1.5H4A1.5 1.5 0 0 0 2.5 3v5A1.5 1.5 0 0 0 4 9.5h.5" fill="none" stroke="currentColor" stroke-width="1.5" />
    </svg>
  );
}

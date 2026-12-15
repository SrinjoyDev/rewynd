// The hand-to-agent menu (prototype overlay ov-agent, component agent-menu, actions req-row-agent,
// det-copy-menu and agent-copy; REQ-053, Journey C): for one request, the agent prompt with its own
// Copy for agent, then the short id, the full id, the show, diagnose and export commands and the
// dashboard link, each with a copy control that reads "Copied" for 2 s. Opened from a list row's
// agent button, from a detail's "Copy id, command or link…", and by a in the list.
//
// The page has one, mounted once by the shell. A modal dialog: focus stays inside it, Esc or Close
// closes it, and focus goes back to the control that opened it. Every text is built when it opens,
// with the short id lengthened against the ids the page holds (logic/agentText.ts). Recorded values
// (the method, the path, the service) are JSX text only (NFR-005).

import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import type { Meta, ModelRequest } from "../api/types.ts";
import { CopyButton } from "../components/CopyButton.tsx";
import { XIcon } from "../components/XIcon.tsx";
import { promptPreview, summary, texts, type AgentTexts } from "../logic/agentText.ts";
import { ago, startedMs } from "../logic/format.ts";
import { list } from "../state/list.ts";

/** What the menu is opened for: a list row or a detail. */
export type AgentSubject = { short_id: string; request: ModelRequest };

type Shown = { subject: AgentSubject; opener: HTMLElement | null; n: number };

let shown: Shown | null = null;
let listener: ((s: Shown | null) => void) | null = null;
let opened = 0;

/**
 * openAgentMenu opens the menu for subject; focus goes back to opener (by default the element
 * focused now) when it closes.
 */
export function openAgentMenu(subject: AgentSubject, opener?: HTMLElement | null): void {
  const focused = typeof document !== "undefined" && document.activeElement instanceof HTMLElement ? document.activeElement : null;
  shown = { subject, opener: opener ?? focused, n: ++opened };
  listener?.(shown);
}

/** The agent icon: a terminal prompt. Decorative: the control's words or name carry it. */
export function AgentIcon() {
  return (
    <svg class="btn-icon" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      <rect x="1.5" y="2.5" width="13" height="11" rx="2" fill="none" stroke="currentColor" stroke-width="1.5" />
      <path d="M4.5 6l2 2-2 2M8.5 10.5h3" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

export function AgentMenu({ meta }: { meta: Meta }) {
  const [s, setS] = useState<Shown | null>(shown);
  const dialog = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    listener = setS;
    setS(shown);
    return () => {
      if (listener === setS) listener = null;
    };
  }, []);
  useLayoutEffect(() => {
    const d = dialog.current;
    if (d && s !== null && !d.open) d.showModal();
  }, [s?.n]);

  const r = s?.subject.request;
  const sum = r ? summary(r) : "";
  // The ids the page holds are the list's rows: a copied short id must not share a prefix with any of them.
  const t: AgentTexts | null = s && r ? texts(s.subject, sum, meta.ui_url, list.peek().order) : null;
  return (
    <dialog
      ref={dialog}
      id="ov-agent"
      class="dlg dlg-wide"
      aria-labelledby="ov-agent-h"
      data-testid="ov-agent"
      onClose={() => {
        const opener = shown?.opener;
        shown = null;
        setS(null);
        if (opener?.isConnected) opener.focus();
      }}
    >
      {r && t && (
        <>
          <div class="dlg-head">
            {/* The spaces keep the words apart in the heading's accessible name. */}
            <h2 id="ov-agent-h">
              Hand <span class="mono">{t.short}</span> to your agent
            </h2>
            <button type="button" class="icon-btn" aria-label="Close" onClick={() => dialog.current?.close()}>
              <XIcon />
            </button>
          </div>
          <p class="dlg-note" data-testid="ag-sum">
            {sum}
            {r.service ? ` · ${r.service}` : ""} · {ago(Date.now(), startedMs(r))}
          </p>
          <div class="ag-block">
            <span class="ag-k">For your coding agent</span>
            <pre class="ag-prompt mono" data-testid="ag-prompt">
              {t.prompt}
            </pre>
            <CopyButton
              text={t.prompt}
              shows="for agent"
              what="for agent"
              class="btn btn-primary btn-sm"
              glyph={<AgentIcon />}
              toast={promptPreview}
              testid="ag-copy-prompt"
            />
          </div>
          <ul class="ag-list" data-testid="ag-list">
            <Row k="Short id" text={t.short} shows="id" what={`id ${t.short}`} id="short" />
            <Row k="Full id" text={t.full} shows="full id" what={`full id ${t.full}`} id="full" />
            <Row k="Show" text={t.show} id="show" />
            <Row k="Diagnose" text={t.diagnose} id="diagnose" />
            <Row k="Export" text={t.export} id="export" />
            <Row k="Link" text={t.link} shows="link" what={`link ${t.link}`} id="link" />
          </ul>
          <p class="dlg-note">
            Agents connected through <code class="mono">rewynd mcp</code> return this same link as <code class="mono">dashboard_url</code>, so you can check
            their reading of the trace.
          </p>
        </>
      )}
    </dialog>
  );
}

function Row({ k, text, shows, what, id }: { k: string; text: string; shows?: string; what?: string; id: string }) {
  return (
    <li data-testid={`ag-${id}`}>
      <span class="ag-k">{k}</span>
      <code class="mono">{text}</code>
      <CopyButton text={text} shows={shows} what={what} testid={`ag-copy-${id}`} />
    </li>
  );
}

// The detail's action row (prototype actions det-copy-agent, det-copy-menu, det-copy-json,
// det-download and det-copy-link; REQ-051 to REQ-053, REQ-012 criterion 2, TD-19): Copy for agent,
// the detail's one primary action; the agent menu; Copy JSON, the exact bytes `rewynd show <id>
// --json` prints (?format=cli, never re-serialised); Download HTML, the exact bytes `rewynd export`
// writes, saved as rewynd-<short id>.html; and Copy link, the request's dashboard page.
//
// Copy JSON and Download HTML need the core's copy of the request, so they are disabled, with the
// reason as their title and beside them, while the request has been evicted or the core does not
// answer (state/detail.ts detailBlockedReason). Copy for agent, the menu and Copy link need nothing
// from the core and stay usable. Every confirmation goes through the page's one toast.
//
// a in a detail runs Copy for agent.

import { useEffect, useState } from "preact/hooks";
import { getRaw, reasonOf } from "../../api/client.ts";
import type { Meta, RequestDetail } from "../../api/types.ts";
import { COPIED_MS, CopyButton } from "../../components/CopyButton.tsx";
import { show } from "../../components/Toast.tsx";
import { promptPreview, summary, texts } from "../../logic/agentText.ts";
import { saveFile } from "../../logic/download.ts";
import { bind } from "../../logic/shortcuts.ts";
import { detailBlockedReason } from "../../state/detail.ts";
import { list } from "../../state/list.ts";
import { AgentIcon, openAgentMenu } from "../AgentMenu.tsx";

/** The note every export carries (REQ-051 criterion 3). */
export const EXPORT_NOTE = "Exports contain recorded headers, bodies and SQL after redaction — review before sharing.";

export function Actions({ d, meta }: { d: RequestDetail; meta: Meta }) {
  const r = d.request;
  const blocked = detailBlockedReason.value;
  // A short id another held request has come to share is lengthened in every text (REQ-053 criterion 4).
  const t = texts(d, summary(r), meta.ui_url, list.value.order);
  const [saving, setSaving] = useState(false);
  const [saved, setSaved] = useState(false);

  useEffect(() => {
    if (!saved) return;
    const timer = setTimeout(() => setSaved(false), COPIED_MS);
    return () => clearTimeout(timer);
  }, [saved]);
  // a: Copy for agent, as a click on it, so it reads "Copied for agent" and says so in the toast.
  useEffect(
    () =>
      bind({
        agent: () => {
          const copy = document.getElementById("det-copy-agent");
          if (!copy) return false;
          copy.click();
        },
      }),
    [],
  );

  const download = () => {
    const name = `rewynd-${t.short}.html`;
    setSaving(true);
    getRaw(`/api/v1/requests/${r.id}/export`)
      .then((res) => res.blob())
      .then(
        (bytes) => {
          saveFile(bytes, name);
          setSaved(true);
          show(`Downloaded ${name}`);
        },
        (err: unknown) => show(`Not downloaded: ${reasonOf(err)}.`, { error: true }),
      )
      .finally(() => setSaving(false));
  };

  return (
    <>
      <div class="dh-actions" data-testid="det-actions">
        <CopyButton
          text={t.prompt}
          shows="for agent"
          keep
          what="for agent"
          class="btn btn-primary"
          id="det-copy-agent"
          testid="det-copy-agent"
          glyph={<AgentIcon />}
          toast={promptPreview}
        />
        <button type="button" class="btn" aria-haspopup="dialog" data-testid="det-copy-menu" onClick={(e) => openAgentMenu(d, e.currentTarget)}>
          Copy id, command or link…
        </button>
        <span class="dh-sep" aria-hidden="true" />
        <CopyButton
          text={() => getRaw(`/api/v1/requests/${r.id}?format=cli`).then((res) => res.text())}
          shows="JSON"
          keep
          what="JSON"
          class="btn"
          testid="det-copy-json"
          blocked={blocked}
          onFail={(err) => show(`Not copied: ${reasonOf(err)}.`, { error: true })}
        />
        <button
          type="button"
          class="btn"
          aria-describedby="dl-note"
          data-testid="det-download"
          disabled={blocked !== null || saving}
          title={blocked ?? undefined}
          onClick={download}
        >
          <DownloadIcon />
          <span data-label="">{saved ? "Downloaded" : "Download HTML"}</span>
        </button>
        <CopyButton text={t.link} shows="link" keep what={`link ${t.link}`} class="btn" testid="det-copy-link" glyph={<LinkIcon />} />
        <span class="dh-reason" data-testid="det-blocked-reason">
          {blocked ?? ""}
        </span>
      </div>
      <p class="dh-note" id="dl-note">
        {EXPORT_NOTE}
      </p>
    </>
  );
}

/** The download icon: an arrow into a tray. Decorative. */
function DownloadIcon() {
  return (
    <svg class="btn-icon" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      <path d="M8 2v8M4.5 6.5 8 10l3.5-3.5M2.5 13.5h11" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}

/** The link icon: two links of a chain. Decorative. */
function LinkIcon() {
  return (
    <svg class="btn-icon" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      <path
        d="M6.5 9.5a2.5 2.5 0 0 0 3.5 0l2.5-2.5a2.5 2.5 0 0 0-3.5-3.5L8.5 4M9.5 6.5a2.5 2.5 0 0 0-3.5 0L3.5 9a2.5 2.5 0 0 0 3.5 3.5l.5-.5"
        fill="none"
        stroke="currentColor"
        stroke-width="1.5"
        stroke-linecap="round"
      />
    </svg>
  );
}

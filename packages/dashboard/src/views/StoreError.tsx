// The core cannot read its database (prototype screen store-error, component empty-state; REQ-073,
// NFR-014): on any route while the connection is store-error, in place of the view, and never an
// empty buffer, which would be false. The path is the one the core resolved, and the error is the
// one its store read returned (the 503 store-unavailable Problem). Retry polls head at once, and
// head is asked again every 500 ms meanwhile, so the page recovers by itself once the file is
// readable; a still-failing store shows the newest error. rewynd status shows the resolved path.

import type { Meta } from "../api/types.ts";
import { CopyButton } from "../components/CopyButton.tsx";
import { retryNow, storeProblem } from "../state/connection.ts";

export function StoreError({ meta }: { meta: Meta }) {
  const p = storeProblem.value;
  return (
    <div class="empty empty-card store-card" role="alert" data-testid="store-error">
      <div class="empty-tape is-snapped" aria-hidden="true" />
      <h1 class="empty-title">rewynd cannot read its database</h1>
      <p class="err-line mono" data-testid="store-error-path">
        <span class="err-k">at</span> {p?.db_path ?? meta.db_path}
      </p>
      <p class="err-line mono" data-testid="store-error-detail">
        <span class="err-k">error</span> {p?.detail ?? "unknown"}
      </p>
      <p class="empty-body">
        This is not an empty buffer — the core is running but cannot read what it recorded. Recording continues to be refused until the file is readable.{" "}
        <code>rewynd status</code> shows the path the core resolved, including <code>REWYND_DB</code> and <code>REWYND_HOME</code> overrides.
      </p>
      <div class="empty-actions">
        <button type="button" class="btn btn-primary" data-testid="se-retry" onClick={retryNow}>
          Retry
        </button>
        <CopyButton text="rewynd status" shows={<span class="mono">rewynd status</span>} class="btn" testid="se-copy-status" />
      </div>
    </div>
  );
}

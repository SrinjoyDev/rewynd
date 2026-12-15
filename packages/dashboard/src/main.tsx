// The dashboard's entry point: apply the remembered theme, boot from GET /api/v1/meta, start
// polling head, and mount the app. Everything the page renders goes through Preact's text and
// attribute escaping; the page runs under the core's CSP with Trusted Types enforced, and needs no
// Trusted Types policy because nothing in it writes HTML.

import { render } from "preact";
import { ApiError, loadMeta } from "./api/client.ts";
import { problemSlug } from "./api/types.ts";
import { App } from "./app.tsx";
import { startConnection } from "./state/connection.ts";
import { listSync } from "./state/list.ts";
import { applyTheme, theme } from "./state/prefs.ts";

applyTheme(theme.value);

const root = document.getElementById("app");
if (root) {
  loadMeta().then(
    (meta) => {
      startConnection(meta, { sync: listSync });
      render(<App meta={meta} />, root);
    },
    (err: unknown) => render(<BootError error={err} />, root),
  );
}

/** What the page says when it cannot boot: the database problem (REQ-073), or how to start the core. */
function BootError({ error }: { error: unknown }) {
  const problem = error instanceof ApiError ? error.problem : null;
  if (problem && problemSlug(problem) === "store-unavailable") {
    return (
      <main class="boot-error">
        <h1>rewynd cannot read its database</h1>
        <p>
          rewynd cannot read its database at <span class="mono">{problem.db_path ?? "its data directory"}</span>: {problem.detail}
        </p>
        <p>
          Run <code class="mono">rewynd status</code> for details, then reload this page.
        </p>
      </main>
    );
  }
  return (
    <main class="boot-error">
      <h1>The dashboard cannot reach the rewynd core</h1>
      <p>{error instanceof Error ? error.message : String(error)}</p>
      <p>
        Start it with <code class="mono">rewynd ui</code> or <code class="mono">rewynd serve</code>, then reload this page.
      </p>
    </main>
  );
}

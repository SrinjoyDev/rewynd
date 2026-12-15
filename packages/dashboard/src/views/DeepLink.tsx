// A deep link that does not open a request (prototype screen deeplink, states deeplink-missing and
// deeplink-ambiguous, actions dl-go-requests, dl-pick and dl-pick-feed; REQ-054 criteria 2, 3 and 5,
// D-15): the page /requests/<id> shows when the core answers its id with 404 or 409, in place of the
// detail, with only the address in the toolbar.
//
// Missing: nothing recorded has that id, or it was cleared or evicted. The page says so, explains
// why a link can outlive its request, and offers the list. It is not an error page.
//
// Ambiguous: the prefix matches several requests. The core's 409 names them (up to 20, newest first)
// and decides which rows show and in what order; one list call (q=<prefix>, which matches an id
// prefix) adds what the 409 does not carry, the duration and whether a job succeeded. A row that
// call did not bring shows its status code and no duration (Theo's ruling of 29 Oct). Choosing a row
// opens its detail at /requests/<its short id>. Recorded values are JSX text only (NFR-005).

import { useEffect, useState } from "preact/hooks";
import { useLocation } from "preact-iso/router";
import { get } from "../api/client.ts";
import { decodeRequestPage, problemSlug, type AmbiguousCandidate, type Item, type Meta, type Problem } from "../api/types.ts";
import { ago, codeTone, dur, isJob, localTime, rowEdge, startedMs, statusText } from "../logic/format.ts";
import { listPath } from "../logic/filtersUrl.ts";
import { callsAllowed, capacity } from "../state/connection.ts";
import { filters } from "../state/list.ts";
import { now } from "./RequestRow.tsx";
import { hostOf } from "./Shell.tsx";

/** How many list rows the ambiguous page asks for to fill in its candidates (the 409 names at most 20). */
export const PICK_ROWS = 100;

/** candidatesOf is the requests a 409 names, or none for any other answer. */
export function candidatesOf(problem: Problem | null): AmbiguousCandidate[] {
  return problem !== null && problemSlug(problem) === "ambiguous-id" ? (problem.candidates ?? []) : [];
}

/** The toolbar band of an unresolved deep link: only its address, as typed. */
export function DeepLinkCrumbs({ meta, id }: { meta: Meta; id: string }) {
  return (
    <div class="crumbs" data-testid="det-crumbs">
      <span class="crumb-url mono" data-testid="det-crumb-url">
        {hostOf(meta.ui_url)}/requests/{id}
      </span>
    </div>
  );
}

export function DeepLink({ id, problem }: { id: string; problem: Problem | null }) {
  const cands = candidatesOf(problem);
  return cands.length > 1 ? <Ambiguous id={id} candidates={cands} /> : <Missing id={id} />;
}

function Missing({ id }: { id: string }) {
  const { route } = useLocation();
  return (
    <div class="empty empty-card" data-testid="deeplink-missing">
      <div class="empty-tape is-snapped" aria-hidden="true" />
      <h1 class="empty-title">
        No request <span class="mono">{id}</span> in the buffer — it may have been cleared or evicted
      </h1>
      <p class="empty-body">
        Links point at this machine's recording. The buffer keeps the newest {capacity.value} flows and a clear removes all of them, so a link from an earlier
        session or from an agent's older answer can outlive its request.
      </p>
      <div class="empty-actions">
        <button type="button" class="btn btn-primary" data-testid="dl-go-requests" onClick={() => route(listPath(filters.peek()))}>
          Go to requests
        </button>
        <span class="empty-hint">
          Ask your agent to call <code class="mono">get_last_error</code> or <code class="mono">wait_for_request</code> for a fresh id.
        </span>
      </div>
    </div>
  );
}

function Ambiguous({ id, candidates }: { id: string; candidates: AmbiguousCandidate[] }) {
  const { route } = useLocation();
  const prefix = id.toLowerCase();
  const [rows, setRows] = useState<readonly Item[]>([]);
  useEffect(() => {
    if (!callsAllowed()) return;
    let live = true;
    get(`/api/v1/requests?q=${encodeURIComponent(prefix)}&limit=${PICK_ROWS}`, decodeRequestPage, { signal: AbortSignal.timeout(5000) }).then(
      (page) => live && setRows(page.items.filter((it) => it.request.id.startsWith(prefix))),
      () => undefined, // the rows keep what the 409 said
    );
    return () => void (live = false);
  }, [prefix]);

  return (
    <div class="empty empty-card" data-testid="deeplink-ambiguous">
      <h1 class="empty-title">
        <span class="mono">{id}</span> matches {candidates.length} requests
      </h1>
      <p class="empty-body">
        Short ids are prefixes of the 32-character trace id. Choose the one you meant; copied ids are lengthened automatically when a prefix stops being unique.
      </p>
      <ol class="pick-list" data-testid="pick-list">
        {candidates.map((c) => (
          <li key={c.short_id}>
            <PickRow c={c} item={rows.find((it) => it.request.id.startsWith(c.short_id))} onPick={() => route(`/requests/${c.short_id}`)} />
          </li>
        ))}
      </ol>
    </div>
  );
}

function PickRow({ c, item, onPick }: { c: AmbiguousCandidate; item: Item | undefined; onPick: () => void }) {
  const r = item?.request;
  const job = r !== undefined && isJob(r);
  const started = startedMs(c);
  return (
    <button type="button" class={`pick-row ${r ? rowEdge(r) : codeTone(c.status_code)}`} data-testid="dl-pick" onClick={onPick}>
      {/* The spaces keep the words apart in the button's name; the grid does not draw them. */}
      <span class="mono id">{c.short_id}</span> <span class="m">{job ? "JOB" : c.method}</span>{" "}
      <span class="mono p">{job ? `${c.method} ${c.path}` : c.path}</span>{" "}
      <span class="st num">{r ? statusText(r) : c.status_code > 0 ? String(c.status_code) : "—"}</span> <span class="num d">{r ? dur(r.duration_ms) : ""}</span>{" "}
      <span class="ago" title={localTime(started)}>
        {ago(now.value, started)}
      </span>
    </button>
  );
}

// The load view at /load (prototype screen `load`, states load-all, load-billing, load-compare and
// load-empty; REQ-033 to REQ-038, NFR-010, NFR-014): the scope's figures as tiles (rewynd stats'
// every figure and the latency spread), the comparison with a baseline when one is chosen, and
// every endpoint, worst first; beside them (below them under 1360 px) the saved baselines. The
// scope bar sits in the shell's toolbar band (Scope.tsx). With nothing recorded, the empty state
// stands in for the figures, never a table of zeros.
//
// The scope and the baseline compared with are in the address (REQ-054 criterion 4), so a
// comparison can be bookmarked: the view reads it when it opens and when history brings another
// entry back, and replaces the address as they change.
//
// While the core does not answer, or is another build, the figures keep their last values, marked
// stale (REQ-071 criterion 1): greyscale text and dimmed marks, at full text contrast.

import { useEffect, useLayoutEffect } from "preact/hooks";
import { useLocation } from "preact-iso/router";
import { loadPath } from "../../logic/filtersUrl.ts";
import { dataStale } from "../../state/connection.ts";
import { figures, leaveLoad, nothingRecorded, openScopeAddress, scope, scopeRead, selected, shownComparison, startLoad } from "../../state/load.ts";
import { Baselines } from "./Baselines.tsx";
import { Compare } from "./Compare.tsx";
import { EndpointTable } from "./EndpointTable.tsx";
import { Tiles } from "./Tiles.tsx";

export function LoadView() {
  const { url, route } = useLocation();
  const sc = scope.value;
  const sel = selected.value;
  const read = scopeRead.value;
  const f = figures.value;
  const c = shownComparison.value;

  useLayoutEffect(() => {
    const readAddress = () => {
      if (location.pathname === "/load") void openScopeAddress(location.search);
    };
    const stop = startLoad();
    readAddress();
    addEventListener("popstate", readAddress);
    return () => {
      removeEventListener("popstate", readAddress);
      stop();
      leaveLoad();
    };
  }, []);
  // A scope or baseline change replaces the address; it adds no history entry.
  useEffect(() => {
    const want = loadPath(sc, sel);
    if (read && url !== want) route(want, true);
  }, [sc, sel, read]);

  return (
    <div class={dataStale.value ? "load-main is-stale" : "load-main"} data-testid="load-main">
      {nothingRecorded.value ? (
        <LoadEmpty onStart={() => route("/")} />
      ) : f === null ? (
        <p class="sr-only" role="status">
          Computing the figures…
        </p>
      ) : (
        <div class="load-grid">
          <Tiles r={f} />
          {c && <Compare c={c} />}
          <EndpointTable r={f} />
          <Baselines />
        </div>
      )}
    </div>
  );
}

/** Nothing is recorded (prototype state load-empty, component empty-state): what the view will show, and the way to start. */
function LoadEmpty({ onStart }: { onStart: () => void }) {
  return (
    <div class="empty" id="load-empty" data-testid="load-empty">
      <div class="empty-tape" aria-hidden="true" />
      <h1 class="empty-title">Nothing to measure yet</h1>
      <p class="empty-body">
        The load view summarises what is in the buffer — throughput, p50/p95/p99, errors and the worst endpoints. Record a few requests and the figures appear here.
      </p>
      <button type="button" class="btn" data-testid="load-empty-start" onClick={onStart}>
        See how to start recording
      </button>
    </div>
  );
}

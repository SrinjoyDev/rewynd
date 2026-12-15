// The endpoint table (prototype component endpoint-table; REQ-033 criterion 2, REQ-034, REQ-035,
// NFR-014): every endpoint of the scope, worst first by default (the server's order: error rate,
// then p95), sortable by any figure through header buttons that carry aria-sort, the direction also
// said in a polite live region. With several entry services in scope each row names its service.
// A row's Requests opens the list filtered to its endpoint (019's chip), and Slowest opens the
// request whose duration is the endpoint's max.

import { useMemo, useState } from "preact/hooks";
import { useLocation } from "preact-iso/router";
import type { Endpoint, StatsResponse } from "../../api/types.ts";
import { listPath, NO_FILTERS } from "../../logic/filtersUrl.ts";
import { dur, fixed } from "../../logic/format.ts";
import { endpointKey, nextSort, requestsFilter, slowestIds, sort, sortEndpoints, type SortColumn } from "../../state/load.ts";

const COLUMNS: { id: SortColumn; label: string; right: boolean }[] = [
  { id: "endpoint", label: "Endpoint", right: false },
  { id: "count", label: "Count", right: true },
  { id: "errors", label: "Errors", right: true },
  { id: "p95", label: "p95", right: true },
  { id: "max", label: "Max", right: true },
];

/** endpointText is a row's endpoint as words: "billing GET /health", the service only when split. */
const endpointText = (e: Endpoint) => `${e.service ? `${e.service} ` : ""}${e.method} ${e.route}`;

export function EndpointTable({ r }: { r: StatsResponse }) {
  const { route } = useLocation();
  const s = sort.value;
  const [said, setSaid] = useState("");
  const rows = useMemo(() => sortEndpoints(r.stats.endpoints, s), [r, s]);
  const slowest = useMemo(() => slowestIds(r.max_request_ids), [r]);
  const split = r.split_by_service;

  const sortBy = (column: SortColumn) => {
    const next = nextSort(sort.peek(), column);
    sort.value = next;
    const label = COLUMNS.find((c) => c.id === column)!.label;
    setSaid(`Sorted by ${label}, ${next.dir}${next.column === "errors" && next.dir === "descending" ? ": worst first" : ""}`);
  };
  const openRequests = (e: Endpoint) => route(listPath({ ...NO_FILTERS, ...requestsFilter(e, r.scope.services) }));

  return (
    <section class="ep" aria-labelledby="h-ep" data-testid="load-endpoints">
      <div class="sec-head">
        <h2 class="sec-h" id="h-ep">
          Endpoints <span class="num">{r.stats.endpoints.length}</span>
        </h2>
        <span class="sec-note">Worst first: error rate, then p95. Activate a row to see its requests.</span>
      </div>
      <table class="ep-table" id="load-table" data-testid="load-table">
        <thead>
          <tr>
            {COLUMNS.map((c) => (
              <th key={c.id} scope="col" class={c.right ? "r" : undefined} aria-sort={s.column === c.id ? s.dir : "none"}>
                <button type="button" class="th-btn" data-testid={`load-sort-${c.id}`} onClick={() => sortBy(c.id)}>
                  {c.label}
                </button>
              </th>
            ))}
            <th scope="col">Flags</th>
            <th scope="col" class="r">
              <span class="sr-only">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.length === 0 && (
            <tr>
              <td colSpan={7} class="ep-none">
                No flows in this scope.
              </td>
            </tr>
          )}
          {rows.map((e) => {
            const key = endpointKey(e);
            const id = slowest.get(key);
            const what = endpointText(e);
            return (
              <tr
                key={key}
                data-testid="load-row"
                onClick={(ev) => {
                  // The row takes the pointer; its buttons are the keyboard's way in.
                  if (!(ev.target instanceof Element && ev.target.closest("button"))) openRequests(e);
                }}
              >
                <td>
                  <div class="ep-name">
                    {split && e.service && <span class="svc-tag">{e.service}</span>}
                    <span class="m">{e.method}</span>
                    <span class="p">{e.route}</span>
                  </div>
                </td>
                <td class="r num">{e.count}</td>
                <td class="r">
                  <span class={e.errors > 0 ? "ep-err is-bad" : "ep-err"}>{`${fixed(e.error_rate * 100, 0)}%`}</span>{" "}
                  <span class="sec-note num">({e.errors})</span>
                </td>
                <td class="r num mono">{dur(e.p95_ms)}</td>
                <td class="r num mono">{dur(e.max_ms)}</td>
                <td>{e.n_plus_one && <span class="flag flag-n1">N+1</span>}</td>
                <td class="r">
                  <span class="ep-acts">
                    <button type="button" class="btn btn-sm" data-testid="load-open-endpoint" aria-label={`Requests of ${what}`} onClick={() => openRequests(e)}>
                      Requests
                    </button>
                    <button
                      type="button"
                      class="btn btn-sm"
                      data-testid="load-open-slowest"
                      title={`Open the ${dur(e.max_ms)} request`}
                      aria-label={`Slowest ${what} request, ${dur(e.max_ms)}`}
                      disabled={id === undefined}
                      onClick={() => id !== undefined && route(`/requests/${id}`)}
                    >
                      Slowest
                    </button>
                  </span>
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      <div class="sr-only" aria-live="polite" data-testid="load-sort-said">
        {said}
      </div>
    </section>
  );
}

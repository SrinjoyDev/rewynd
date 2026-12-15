// The comparison with a baseline (prototype state load-compare; REQ-037 criteria 1 to 3, NFR-014):
// base, current and change for p50, p95, p99, the error rate and throughput, then every endpoint
// as changed, new or gone with its p95 and error rate then and now. The figures are the compare
// API's diff, which is `rewynd stats --baseline <name> --json` over the same scope. Better and
// worse are a word as well as a colour; throughput is never judged. Stop comparing leaves compare
// mode (the baseline leaves the address).

import type { CompareResponse } from "../../api/types.ts";
import { compareCells, compareRow, type Delta } from "../../logic/baselines.ts";
import { selectBaseline } from "../../state/load.ts";

export function Compare({ c }: { c: CompareResponse }) {
  const name = c.baseline.name;
  const rows = c.diff.endpoints.map(compareRow);
  return (
    <section class="cmp" id="load-compare-panel" aria-labelledby="h-cmp" data-testid="load-compare">
      <div class="sec-head">
        <h2 class="sec-h" id="h-cmp">
          Compared with <span class="mono">{name}</span>
        </h2>
        <button type="button" class="ghost" data-testid="load-stop-compare" onClick={() => selectBaseline(null)}>
          Stop comparing
        </button>
      </div>
      <div class="cmp-grid">
        {compareCells(c.diff).map((cell) => (
          <div class="cmp-cell" key={cell.id} data-testid={`cmp-${cell.id}`}>
            <div class="cmp-k">{cell.label}</div>
            <div class="cmp-vals" data-testid={`cmp-${cell.id}-vals`}>
              {cell.base} → <b>{cell.cur}</b>
            </div>
            <DeltaTag d={cell.delta} testid={`cmp-${cell.id}-delta`} />
          </div>
        ))}
      </div>
      <table class="cmp-ep" data-testid="cmp-endpoints">
        <thead>
          <tr>
            <th scope="col">Endpoint</th>
            <th scope="col">Change</th>
            <th scope="col" class="r">
              p95 base
            </th>
            <th scope="col" class="r">
              p95 now
            </th>
            <th scope="col">Δ p95</th>
            <th scope="col" class="r">
              Errors base → now
            </th>
          </tr>
        </thead>
        <tbody>
          {rows.length === 0 && (
            <tr>
              <td colSpan={6}>No endpoints in either.</td>
            </tr>
          )}
          {rows.map((r) => (
            <tr key={r.key} data-testid="cmp-row">
              <td>
                <span class="mono">{r.endpoint}</span>
                {r.service !== null && (
                  <>
                    {" "}
                    <span class="svc-tag">{r.service}</span>
                  </>
                )}
              </td>
              <td>
                <span class={`chg chg-${r.change}`}>{r.change}</span>
              </td>
              <td class="r">{r.baseP95}</td>
              <td class="r">{r.curP95}</td>
              <td>{r.delta && <DeltaTag d={r.delta} />}</td>
              <td class="r">{r.errors}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <p class="sec-note">
        Lower latency and error rate are marked better; throughput carries no judgement — more requests can mean more load or a faster system. Same figures as{" "}
        <code class="mono">rewynd stats --baseline {name} --json</code>.
      </p>
    </section>
  );
}

/** A change, its judgement a word in the text and a class for the colour. */
function DeltaTag({ d, testid }: { d: Delta; testid?: string }) {
  return (
    <span class={`delta ${d.judgement}`} data-testid={testid}>
      {d.text}
    </span>
  );
}

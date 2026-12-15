// The Queries section (prototype component query-card; REQ-023, REQ-022, REQ-040): every database
// query in start order, folded exactly as `rewynd show` folds them (logic/groups.ts collapse() with
// the CLI's key: service and normalized statement). A query on its own shows its database, its
// service when the trace has several, its duration, "slow query" at 100 ms or more, "failed" when it
// failed, its full statement and its parameters ($1 1-based, or name=value; never interpolated). A
// run of repeats shows ×n, its total and average, "N+1" at 5 or more and its normalized statement,
// and lists its executions in order, each with its parameters, on demand. Copy copies the raw
// statement; Copy with values the statement and then its parameter list.
//
// Find hides a query whose statement and parameters do not hold the term (a run stays while any of
// its executions does); the service filter dims a query of another service.

import { useState } from "preact/hooks";
import type { Query, QueryParam } from "../../api/types.ts";
import { CopyButton } from "../../components/CopyButton.tsx";
import { Value } from "../../components/Redacted.tsx";
import { cliRuns, N_PLUS_ONE_THRESHOLD, normStmt, SLOW_QUERY_MS } from "../../logic/groups.ts";
import { fineDur, formatParams, paramName } from "../../logic/spanTree.ts";
import { matches } from "../../state/detail.ts";
import { itemClass, NoneLine, Section } from "./Sections.tsx";

/** A run of the CLI's folding: one query on its own, or n consecutive repeats. */
export type QueryRun = { queries: Query[]; totalMs: number };

/** queryRuns are a request's queries in start order, folded as `rewynd show` folds them. */
export function queryRuns(queries: readonly Query[]): QueryRun[] {
  return cliRuns({ queries: [...queries] }).queries.map((run) => ({ queries: queries.slice(run.start, run.start + run.n), totalMs: run.totalMs }));
}

/** copyWithValues is a statement followed by its parameter list, never interpolated: "<statement>\n-- params: $1 = 1, $2 = null". */
export function copyWithValues(q: Pick<Query, "statement" | "params">): string {
  return `${q.statement}\n-- params: ${formatParams(q.params ?? [])}`;
}

/** queryText is what the find looks in: the statement, its normalized form and its parameters. */
export const queryText = (q: Query): string => [q.statement, q.statement_normalized, formatParams(q.params ?? [])].join("\n");

/** isSlowQuery is the slow_query detection's rule: 100 ms or more. */
export const isSlowQuery = (q: Pick<Query, "duration_ms">): boolean => q.duration_ms >= SLOW_QUERY_MS;

export function Queries({ queries, count, multi }: { queries: readonly Query[]; count: number; multi: boolean }) {
  const runs = queryRuns(queries);
  return (
    <Section id="queries" title="Queries" count={count}>
      {runs.length === 0 ? (
        <NoneLine testid="q-none">No database queries recorded.</NoneLine>
      ) : (
        <div class="qlist" data-testid="qlist">
          {runs.map((run) => (run.queries.length === 1 ? <QueryCard key={run.queries[0]!.span_id} q={run.queries[0]!} multi={multi} /> : <RunCard key={run.queries[0]!.span_id} run={run} multi={multi} />))}
        </div>
      )}
    </Section>
  );
}

function QueryCard({ q, multi }: { q: Query; multi: boolean }) {
  const params = q.params ?? [];
  const m = matches(queryText(q), q.service);
  return (
    <div class={itemClass(`q${q.error ? " is-err" : ""}`, m)} data-testid="q">
      <div class="q-head">
        {q.db_system && <span class="mono">{q.db_system}</span>}
        {multi && q.service && <span class="svc-tag">{q.service}</span>}
        <span class="num">{fineDur(q.duration_ms)}</span>
        {isSlowQuery(q) && <span class="flag flag-slow">slow query</span>}
        {q.error && <span class="flag flag-err">failed</span>}
        <span class="q-tools">
          <CopyButton text={q.statement} what="statement" testid="q-copy" />
          {params.length > 0 && <CopyButton text={copyWithValues(q)} shows="with values" what="with values" testid="q-copy-values" />}
        </span>
      </div>
      <pre class="q-stmt">{q.statement}</pre>
      {params.length > 0 && (
        <div class="q-params" role="group" aria-label="Parameters" data-testid="q-params">
          {params.map((p, i) => (
            <Param key={i} p={p} />
          ))}
        </div>
      )}
    </div>
  );
}

/** Param is one parameter: "$1 7", "email=a@b", "+3 more"; a null value marked, a redaction as the chip. */
function Param({ p }: { p: QueryParam }) {
  const name = paramName(p.key);
  const positional = name.startsWith("$");
  return (
    <span class={`q-param${p.value === "null" ? " is-null" : ""}`}>
      {name !== "" && <b>{positional ? name : `${name}=`}</b>}
      {positional ? " " : ""}
      <Value text={p.value} />
    </span>
  );
}

function RunCard({ run, multi }: { run: QueryRun; multi: boolean }) {
  const [open, setOpen] = useState(false);
  const qs = run.queries;
  const first = qs[0]!;
  const n = qs.length;
  // The run stays while any of its executions matches the find; its executions share a service.
  const each = qs.map((q) => matches(queryText(q), q.service));
  const m = { found: each.some((x) => x.found), inService: each[0]!.inService };
  const failed = qs.some((q) => q.error);
  const execs = `q-execs-${first.span_id}`;
  return (
    <div class={itemClass(`q is-group${failed ? " is-err" : ""}`, m)} data-testid="q">
      <div class="q-head">
        {first.db_system && <span class="mono">{first.db_system}</span>}
        {multi && first.service && <span class="svc-tag">{first.service}</span>}
        <span class="x">×{n}</span>
        <span>
          total <span class="num">{fineDur(run.totalMs)}</span> · avg <span class="num">{fineDur(run.totalMs / n)}</span>
        </span>
        {n >= N_PLUS_ONE_THRESHOLD && <span class="flag flag-n1">N+1</span>}
        {qs.some(isSlowQuery) && <span class="flag flag-slow">slow query</span>}
        {failed && <span class="flag flag-err">failed</span>}
        <span class="q-tools">
          <CopyButton text={first.statement} what="statement" testid="q-copy" />
        </span>
      </div>
      <pre class="q-stmt">{normStmt(first)}</pre>
      <button type="button" class="btn btn-sm q-toggle" aria-expanded={open} aria-controls={open ? execs : undefined} data-testid="q-toggle" onClick={() => setOpen(!open)}>
        {open ? `Hide the ${n} executions` : `Show the ${n} executions`}
      </button>
      {open && (
        <div class="q-execs" id={execs} data-testid="q-execs">
          {qs.map((q, i) => (
            <div key={q.span_id} class="q-exec" data-testid="q-exec">
              <span class="num">#{i + 1}</span>
              <span class="num">{fineDur(q.duration_ms)}</span>
              <span>{q.params && q.params.length > 0 ? <Value text={formatParams(q.params)} /> : "no params recorded"}</span>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

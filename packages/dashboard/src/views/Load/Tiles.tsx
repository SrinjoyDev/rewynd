// The load figures (prototype component stats-tiles; REQ-033 criterion 1, NFR-014): every figure of
// `rewynd stats --json` for the scope, durations in the CLI's own format, and the latency spread:
// the scope's durations in 28 log-scale buckets with p95's bucket highlighted. The error rate is a
// number and a colour, never a colour alone.

import { useLayoutEffect, useRef } from "preact/hooks";
import type { LatencyHistogram, StatsResponse } from "../../api/types.ts";
import { dur, fixed, plural } from "../../logic/format.ts";

/** pct is a rate as a percentage with the given decimals, rounded as the CLI's %.<n>f does. */
export const pct = (rate: number, digits: number): string => `${fixed(rate * 100, digits)}%`;

export function Tiles({ r }: { r: StatsResponse }) {
  const s = r.stats;
  const l = s.latency;
  const failing = s.errors > 0;
  return (
    <section class="tiles" id="load-tiles" aria-label="Load figures" data-testid="load-tiles">
      <Tile id="flows" k="Flows" v={String(s.total)} s={`over ${dur(s.window_ms)} · ${fixed(s.req_per_sec, 2)} req/s`} />
      <Tile id="p50" k="p50" v={dur(l.p50_ms)} s="median" />
      <Tile id="p95" k="p95" v={dur(l.p95_ms)} s="95% of flows faster" />
      <Tile id="p99" k="p99" v={dur(l.p99_ms)} s={`max ${dur(l.max_ms)}`} />
      <Tile
        id="error-rate"
        k="Error rate"
        v={pct(s.error_rate, 1)}
        s={`${plural(s.errors, "error")} · 5xx ${s.server_errors_5xx} · 4xx ${s.client_errors_4xx} · failed jobs ${s.failed_jobs}`}
        bad={failing}
      />
      <Tile id="n1" k="N+1" v={String(s.n_plus_one)} s="flows with an N+1 detection" />
      <Tile id="slow" k="Slow" v={String(s.slow)} s="flows ≥ 1000 ms (slow_request)" />
      <div class="tile" data-testid="tile-spread">
        <div class="tile-k">Latency spread</div>
        <Histogram h={r.latency_histogram} />
        <div class="tile-s">log scale · highlighted: p95</div>
      </div>
    </section>
  );
}

function Tile({ id, k, v, s, bad = false }: { id: string; k: string; v: string; s: string; bad?: boolean }) {
  return (
    <div class={bad ? "tile t-err" : "tile"} data-testid={`tile-${id}`}>
      <div class="tile-k">{k}</div>
      <div class={bad ? "tile-v is-err" : "tile-v"} data-testid={`tile-${id}-v`}>
        {v}
      </div>
      <div class="tile-s" data-testid={`tile-${id}-s`}>
        {s}
      </div>
    </div>
  );
}

/** barHeight is a bucket's height in percent: its share of the fullest bucket, at least 6 when it holds a flow, else a 2 % stub. */
export function barHeight(n: number, most: number): number {
  return n > 0 && most > 0 ? Math.max(6, (n / most) * 100) : 2;
}

/** The latency spread. Heights go through the CSSOM (style-src 'self' allows no style attribute). */
function Histogram({ h }: { h: LatencyHistogram }) {
  const box = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const bars = box.current?.children;
    if (!bars) return;
    const most = Math.max(0, ...h.buckets);
    for (let i = 0; i < bars.length; i++) (bars[i] as HTMLElement).style.height = `${barHeight(h.buckets[i] ?? 0, most)}%`;
  }, [h]);
  return (
    <div class="hist" ref={box} role="img" aria-label="Latency histogram, p95 bucket highlighted" data-testid="load-hist">
      {h.buckets.map((_, i) => (
        <i key={i} class={i === h.p95_bucket ? "p95" : undefined} />
      ))}
    </div>
  );
}

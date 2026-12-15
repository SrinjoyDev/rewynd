// perf-table prints the release notes' performance record (RELEASING.md, "Performance") from a
// folder of the browser performance specs' JSON (perfRecord.ts): every NFR-010 row at 1,000 and
// 50,000 requests against its budget, the NFR-011 run, the database size at 50,000, and the machine
// and browser each figure was measured on. It exits 1 when a row is missing or over its budget.
//
//   node packages/dashboard/test/e2e/perf-table.mjs <PERF_OUT folder>

import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";

const dir = process.argv[2];
if (!dir) {
  console.error("usage: node perf-table.mjs <folder of the perf specs' JSON>");
  process.exit(2);
}
const files = Object.fromEntries(
  readdirSync(dir)
    .filter((f) => f.endsWith(".json"))
    .map((f) => [f.slice(0, -5), JSON.parse(readFileSync(join(dir, f), "utf8"))]),
);

// NFR-010's rows: the file each is in, the figure, and its budget at 1,000 and at 50,000.
const rows = [
  ["Open the dashboard: LCP, list rendered, p95 of 20 cold loads", "lcp", (r) => r.p95_ms, "ms", 1500, 2500],
  ["A new request appears: commit to visible, p95 at 50 req/s", "live", (r) => r.commit_to_visible_ms.p95, "ms", 1000, 1000],
  ["Change a filter or search: input to updated list, p95", "filters", (r) => r.p95_ms, "ms", 300, 1000],
  ["Open a detail of 500 spans: click to rendered, p95", "detail", (r) => r.open_500_spans_ms.p95, "ms", 300, 300],
  ["Open a detail of 5,000 spans: click to rendered, p95", "detail", (r) => r.open_5000_spans_ms.p95, "ms", 1500, 1500],
  ["Any interaction during live ingest: INP, p75", "live", (r) => r.inp_ms.p75, "ms", 200, 200],
  ["Load view: open or rescope to figures shown, p95", "load", (r) => r.all.p95_ms, "ms", 500, 3000],
  ["Tab JS heap after 10 minutes live at 50 req/s", "live", (r) => (r.minutes >= 10 ? r.heap_mb.end_used : NaN), "MB", 150, 400],
];

let bad = 0;
const seen = new Set();
const cell = (name, size, figure, unit, budget) => {
  const r = files[`${name}-${size}`];
  if (!r) {
    bad++;
    return "missing";
  }
  seen.add(`${r.machine.label} · ${r.machine.cpu}, ${r.machine.threads} threads, ${r.machine.memory_gb} GB, ${r.machine.os} · ${r.browser}`);
  const v = figure(r);
  if (!Number.isFinite(v)) {
    bad++;
    return name === "live" && r.minutes < 10 ? `run for ${r.minutes} min, not 10` : "missing";
  }
  if (v > budget) bad++;
  return `${Math.round(v * 10) / 10} ${unit}${v > budget ? " **over**" : ""}`;
};

console.log("| NFR-010 row | Budget at 1,000 | 1,000 requests | Budget at 50,000 | 50,000 requests |");
console.log("|---|---|---|---|---|");
for (const [label, name, figure, unit, b1, b50] of rows) {
  console.log(`| ${label} | ≤ ${b1} ${unit} | ${cell(name, 1000, figure, unit, b1)} | ≤ ${b50} ${unit} | ${cell(name, 50000, figure, unit, b50)} |`);
}

const cost = files["ingest-cost"];
console.log("\n| NFR-011 | Budget | Without a tab | With a tab | Change |");
console.log("|---|---|---|---|---|");
if (cost) {
  seen.add(`${cost.machine.label} · ${cost.machine.cpu}, ${cost.machine.threads} threads, ${cost.machine.memory_gb} GB, ${cost.machine.os} · ${cost.browser}`);
  const t = cost.throughput_rps, p = cost.export_p95_ms, d = cost.idle_core_cpu_pct.default_buffer, r = cost.idle_core_cpu_pct.raised_buffer;
  const over = (bad_) => (bad_ ? (bad++, " **over**") : "");
  console.log(`| OTLP ingest throughput | drop ≤ 10 % | ${t.no_tab} req/s | ${t.tab} req/s | ${t.drop_pct} %${over(t.drop_pct > 10)} |`);
  console.log(`| OTLP/HTTP export p95 at 50 req/s | rise ≤ 20 ms | ${p.no_tab} ms | ${p.tab} ms | ${p.rise_ms} ms${over(p.rise_ms > 20)} |`);
  console.log(`| Core CPU idle 60 s, ${d.requests} requests | ≤ 1 % of one CPU with a tab; the tab ≤ 1 % | ${d.no_tab} % | ${d.tab} %${over(d.tab > 1)} | ${d.tab_cost} %${over(d.tab_cost > 1)} |`);
  console.log(`| Core CPU idle 60 s, ${r.requests} requests | the tab ≤ 1 % (absolute not asserted) | ${r.no_tab} % | ${r.tab} % | ${r.tab_cost} %${over(r.tab_cost > 1)} |`);
} else {
  bad++;
  console.log("| ingest-cost.json | missing | | | |");
}

const size = /database .*?: .*?\((\d+(?:\.\d+)?) MiB\) in all/.exec(files["lcp-50000"]?.eval_seed ?? "");
console.log(`\nDatabase at 50,000 requests of D-14's shape: ${size ? `${size[1]} MiB` : "missing (lcp-50000.json)"}`);
console.log("\nMeasured on:");
for (const m of seen) console.log(`- ${m}`);
if (seen.size > 1) console.log("\nThe figures come from more than one machine or browser: record each row with its own.");
process.exit(bad > 0 ? 1 : 0);

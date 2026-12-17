// perf-table prints the release notes' performance record (RELEASING.md, "Performance") from a
// folder of the browser performance specs' JSON (perfRecord.ts): one row per NFR figure (NFR-201 to
// NFR-208, and NFR-010's rows kept under NFR-209) with its budget at 1,000 and at 50,000 requests,
// the measured figure at each and the machine it was measured on; then the NFR-011 run, the
// database size at 50,000, and each machine and browser in full. A figure whose JSON is absent
// reads "missing". It exits 1 when a row is missing or over its budget.
//
// The NFR-208 rows read compare-<buffer>.json, which the comparison's speed spec writes through
// recordPerf (so with name, measured_at, machine, browser and commit) in this shape:
//
//   { "buffer": 50000,
//     "gestures": {
//       "<gesture>": {
//         "20": { "p95_ms": 41.2, "n": 20, "budget_ms": 100 },
//         "500": { ... },
//         "5000": { ... } },
//       ... } }
//
// with one entry per gesture, each from its input to the comparison painted, and per side size in
// spans: x (compare with the previous of its endpoint), d_list (d from the list), d_detail (d from
// a detail), control (Enter or a click on a comparison control), address (its address opened in a
// new tab), swap (swap the sides) and unchanged (show or hide the unchanged rows). A figure with
// fewer than 20 samples does not count.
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

const SIDES = [20, 500, 5000];
const opens = { 20: 100, 500: 200, 5000: 1000 };
const compare = (gesture, side, budget) => (r) => {
  const f = r.gestures?.[gesture]?.[side];
  if (!f) return NaN;
  return f.n >= 20 ? f.p95_ms : `${f.n} samples, not 20`;
};
const gestures = [
  ["x", "x: compare with the previous of its endpoint", (s) => opens[s]],
  ["d_list", "d from the list", (s) => opens[s]],
  ["d_detail", "d from a detail", (s) => opens[s]],
  ["control", "Enter or click on a comparison control", (s) => opens[s]],
  ["address", "Its address opened in a new tab", () => 1000],
  ["swap", "Swap the sides", () => 100],
  ["unchanged", "Show or hide the unchanged rows", () => 100],
];

// Each row: its requirement, the figure, the file it is in, how it is read, its unit, and its budget
// at 1,000 and at 50,000.
const rows = [
  ["NFR-201", "Open the dashboard: LCP, list rendered, p95 of 20 cold loads", "lcp", (r) => r.p95_ms, "ms", 1000, 1000],
  ["NFR-202", "Keyboard move (j, k, ↓, ↑, g, G) with the rows held: keydown to row painted, p95", "keyboard", (r) => r.moves.p95, "ms", 100, 100],
  ["NFR-202", "j held for 3 s (every 33 ms): selected rows not painted", "keyboard", (r) => r.repeat.rows_not_painted, "rows", 0, 0],
  ["NFR-202", "j held for 3 s (every 33 ms): longest task", "keyboard", (r) => r.repeat.longest_task_ms, "ms", 50, 50],
  ["NFR-203", "Scroll step of one viewport through the held rows: every slot painted, p95", "scroll", (r) => r.steps.p95, "ms", 100, 100],
  ["NFR-203", "Scrolling through the held rows: longest task", "scroll", (r) => r.longest_task_ms, "ms", 50, 50],
  ["NFR-203", "Load older: list foot to the next 200 rows painted, p95", "scroll", (r) => r.load_older.p95, "ms", 300, 300],
  ["NFR-204", "Filter click: control state painted, p95", "filters", (r) => r.control_ms.p95, "ms", 100, 100],
  ["NFR-204", "Filter click: rows painted, an empty result included, p95", "filters", (r) => r.filter_rows_ms.p95, "ms", 200, 200],
  ["NFR-205", "Search: input to rows painted, 150 ms debounce included, p95", "filters", (r) => r.search_ms.p95, "ms", 350, 350],
  ["NFR-010", "Change a filter or search: input to updated list, p95", "filters", (r) => r.p95_ms, "ms", 300, 1000],
  ...SIDES.flatMap((n) => [
    ["NFR-206", `Open a detail of ${n.toLocaleString("en")} spans: click to rendered, p95`, "detail", (r) => r[`open_${n}_spans_ms`]?.p95, "ms", opens[n], opens[n]],
    ["NFR-206", `Open a detail of ${n.toLocaleString("en")} spans: Enter to rendered, p95`, "detail", (r) => r[`enter_${n}_spans_ms`]?.p95, "ms", opens[n], opens[n]],
    ["NFR-206", `j or k in a detail to one of ${n.toLocaleString("en")} spans: key to rendered, p95`, "detail", (r) => r[`step_${n}_spans_ms`]?.p95, "ms", opens[n], opens[n]],
  ]),
  ["NFR-206", "Find in a 5,000-span trace: keystroke to rows painted, p95", "detail", (r) => r.find_5000_spans_ms.p95, "ms", 300, 300],
  ["NFR-207", "A new request appears: commit to visible, p95 at 50 req/s", "live", (r) => r.commit_to_visible_ms.p95, "ms", 1000, 1000],
  ["NFR-207", "Committed requests never shown at 50 req/s", "live", (r) => r.requests_missing, "requests", 0, 0],
  ["NFR-207", "Any interaction during live ingest: INP, p75", "live", (r) => r.inp_ms.p75, "ms", 200, 200],
  ["NFR-207", "Keyboard move during live ingest at 50 req/s: keydown to row painted, p95", "live", (r) => r.keyboard_ms?.p95, "ms", 100, 100],
  ["NFR-207", "Rows the page holds after 10 minutes live", "live", (r) => r.rows_held, "rows", 5000, 5000],
  ["NFR-207", "Tab JS heap after 10 minutes live at 50 req/s", "live", (r) => (r.minutes >= 10 ? r.heap_mb.end_used : NaN), "MB", 150, 400],
  ["NFR-010", "Load view: open or rescope to figures shown, p95", "load", (r) => r.all.p95_ms, "ms", 500, 3000],
  ...gestures.flatMap(([key, label, budget]) =>
    SIDES.map((n) => ["NFR-208", `${label}, each side ${n.toLocaleString("en")} spans: to painted, p95`, "compare", compare(key, n), "ms", budget(n), budget(n)]),
  ),
];

let bad = 0;
const seen = new Set();
const machine = (r) => `${r.machine.label} · ${r.machine.cpu}, ${r.machine.threads} threads, ${r.machine.memory_gb} GB, ${r.machine.os} · ${r.browser}`;
const cell = (name, size, figure, unit, budget) => {
  const r = files[`${name}-${size}`];
  if (!r) {
    bad++;
    return "missing";
  }
  seen.add(machine(r));
  const v = figure(r);
  if (typeof v === "string") {
    bad++;
    return v;
  }
  if (!Number.isFinite(v)) {
    bad++;
    return name === "live" && r.minutes < 10 ? `run for ${r.minutes} min, not 10` : "missing";
  }
  if (v > budget) bad++;
  return `${Math.round(v * 10) / 10} ${unit}${v > budget ? " **over**" : ""}`;
};
const labels = (name) => [...new Set([1000, 50000].map((size) => files[`${name}-${size}`]?.machine.label).filter(Boolean))].join(" / ") || "—";

console.log("| NFR | Figure | Budget at 1,000 | 1,000 requests | Budget at 50,000 | 50,000 requests | Measured on |");
console.log("|---|---|---|---|---|---|---|");
for (const [nfr, label, name, figure, unit, b1, b50] of rows) {
  console.log(`| ${nfr} | ${label} | ≤ ${b1} ${unit} | ${cell(name, 1000, figure, unit, b1)} | ≤ ${b50} ${unit} | ${cell(name, 50000, figure, unit, b50)} | ${labels(name)} |`);
}

const cost = files["ingest-cost"];
console.log("\n| NFR-011 | Budget | Without a tab | With a tab | Change |");
console.log("|---|---|---|---|---|");
if (cost) {
  seen.add(machine(cost));
  const t = cost.throughput_rps, p = cost.export_p95_ms, d = cost.idle_core_cpu_pct.default_buffer, r = cost.idle_core_cpu_pct.raised_buffer;
  const over = (bad_) => (bad_ ? (bad++, " **over**") : "");
  console.log(`| OTLP ingest throughput | drop ≤ 10 % | ${t.no_tab} req/s | ${t.tab} req/s | ${t.drop_pct} %${over(t.drop_pct > 10)} |`);
  console.log(`| OTLP/HTTP export p95 at 50 req/s | rise ≤ 20 ms | ${p.no_tab} ms | ${p.tab} ms | ${p.rise_ms} ms${over(p.rise_ms > 20)} |`);
  console.log(`| Core CPU idle 60 s, ${d.requests} requests | ≤ 1 % of one CPU with a tab; the tab ≤ 1 % | ${d.no_tab} % | ${d.tab} %${over(d.tab > 1)} | ${d.tab_cost} %${over(d.tab_cost > 1)} |`);
  console.log(`| Core CPU idle 60 s, ${r.requests} requests | the tab ≤ 1 % (absolute not asserted) | ${r.no_tab} % | ${r.tab} % | ${r.tab_cost} %${over(r.tab_cost > 1)} |`);
  console.log(`\nNFR-011 measured on: ${cost.machine.label}`);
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

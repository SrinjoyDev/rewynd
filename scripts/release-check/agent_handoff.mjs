#!/usr/bin/env node
// Hand the seeded 500 to an agent from the dashboard on a live core, as a person does, and check
// what the agent gets back (release check, REWYND-059 AC-2), then see how the list looks once the
// core stops.
//
//   node scripts/release-check/agent_handoff.mjs --out <dir>
//
// It follows RELEASING.md's manual dashboard checks, under a REWYND_HOME of its own:
// `rewynd ui --no-open` starts the core, `go -C core run ./cmd/eval-seed -fixtures dashboard`
// records the nine fixtures over OTLP, and Chromium opens http://127.0.0.1:4319/. On the row of
// POST /api/orders → 500 it opens the agent menu and presses Copy for agent, then reads the
// clipboard once the page says it copied. The id in that text goes to `diagnose` in a live
// `rewynd mcp` session (mcp_call.py), whose answer must name the exception, and its dashboard_url
// must open the same request. Last, the core is stopped and the list's offline state is recorded:
// the banner, and the computed styles of the rows and the tape.
//
// The browser talks to 127.0.0.1 itself: the dashboard refuses any other Host, so a proxied
// browser cannot reach it. Needs `rewynd` on PATH built from this checkout, Go, `pnpm install`
// (Playwright and its Chromium come from packages/dashboard), and nothing answering on
// 127.0.0.1:4317, 4318 or 4319. Prints the transcript and TAP; writes the copied text, the MCP
// answer, the offline styles and screenshots to <dir>. Exit code 0 when every check passes.

import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "../..");
const { chromium } = createRequire(join(root, "packages/dashboard/package.json"))("@playwright/test");
const DASHBOARD = "http://127.0.0.1:4319/";
const ORDERS = "6928a80f"; // eval-seed's POST /api/orders → 500 (packages/dashboard/test/e2e/fixtures.ts)

const at = process.argv.indexOf("--out");
if (at < 0 || !process.argv[at + 1]) {
  console.error("usage: node scripts/release-check/agent_handoff.mjs --out <dir>");
  process.exit(2);
}
const out = resolve(process.argv[at + 1]);
mkdirSync(out, { recursive: true });

const results = [];
const say = (text) => console.log(`# ${text}`);
const check = (name, ok, details) => results.push([name, Boolean(ok), details]);

const home = mkdtempSync(join(tmpdir(), "rewynd-home-handoff-"));
const env = Object.fromEntries(Object.entries(process.env).filter(([k]) => !/^(REWYND_|OTEL_)/.test(k)));
env.REWYND_HOME = home;

function run(cmd, args, opts = {}) {
  const r = spawnSync(cmd, args, { encoding: "utf8", env, cwd: root, timeout: 300_000, ...opts });
  say(`$ ${[cmd, ...args].join(" ")}   (exit ${r.status})`);
  for (const line of `${r.stdout}${r.stderr}`.trimEnd().split("\n")) if (line) say(`  ${line}`);
  return r;
}

/** The pids of every `rewynd serve`, read from /proc. */
function cores() {
  return readdirSync("/proc").filter((p) => /^\d+$/.test(p)).filter((p) => {
    try {
      const argv = readFileSync(`/proc/${p}/cmdline`, "utf8").split("\0");
      return argv[1] === "serve" && argv[0].endsWith("rewynd");
    } catch {
      return false;
    }
  }).map(Number);
}

say(`REWYND_HOME ${home}`);
const busy = spawnSync("bash", ["-c", "exec 3<>/dev/tcp/127.0.0.1/4318"], { stdio: "ignore" }).status === 0;
if (busy || cores().length) {
  console.log("Bail out! a core already runs or 127.0.0.1:4318 answers");
  process.exit(1);
}
const browser = await chromium.launch();
try {
  const ui = run("rewynd", ["ui", "--no-open"]);
  check("`rewynd ui --no-open` starts the core and prints http://127.0.0.1:4319/", ui.status === 0 && ui.stdout === `rewynd dashboard: ${DASHBOARD}\n`, ui.stdout);
  const seed = run("go", ["-C", "core", "run", "./cmd/eval-seed", "-fixtures", "dashboard"]);
  check("eval-seed records the nine dashboard fixtures over OTLP", seed.status === 0 && /seeded 9 dashboard fixtures/.test(seed.stderr + seed.stdout), (seed.stderr + seed.stdout).trim());

  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
  await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin: DASHBOARD });
  const page = await context.newPage();
  say(`Chromium ${browser.version()} opens ${DASHBOARD}`);
  await page.goto(DASHBOARD);
  await page.getByTestId("list-count").filter({ hasText: "9 recorded" }).waitFor();
  await page.screenshot({ path: join(out, "01-list.png") });

  const row = page.getByRole("row").filter({ hasText: "/api/orders" });
  await row.hover();
  await row.getByRole("button", { name: `Hand ${ORDERS} to your agent` }).click();
  const menu = page.getByRole("dialog", { name: `Hand ${ORDERS} to your agent` });
  await menu.waitFor();
  const menuText = (await menu.innerText()).trim();
  say(`the agent menu of POST /api/orders reads:\n${menuText.replace(/^/gm, "#   ")}`);
  await page.screenshot({ path: join(out, "02-agent-menu.png") });

  await menu.getByRole("button", { name: "Copy for agent" }).click();
  await page.getByTestId("toast").filter({ hasText: "For your agent:" }).waitFor();
  const toast = (await page.getByTestId("toast").innerText()).trim();
  const copied = await page.evaluate(() => navigator.clipboard.readText());
  await page.screenshot({ path: join(out, "03-copied-toast.png") });
  writeFileSync(join(out, "copied-for-agent.txt"), `${copied}\n`);
  say(`the toast says: ${toast}`);
  say(`the clipboard holds: ${copied}`);
  const id = /^Use rewynd to debug request ([0-9a-f]{8,32}) \(POST \/api\/orders → 500\)\. Call the rewynd MCP tool diagnose with id "\1"/.exec(copied)?.[1];
  check(`Copy for agent on POST /api/orders → 500 copies its prompt with the id ${ORDERS}`, id === ORDERS, copied);

  const mcp = run("python3", ["scripts/release-check/mcp_call.py", "diagnose", JSON.stringify({ id }), "--out", join(out, "diagnose.json")]);
  const answer = mcp.status === 0 ? JSON.parse(readFileSync(join(out, "diagnose.json"), "utf8")).structuredContent : {};
  const exception = (answer.problems ?? []).find((p) => p.type === "exception");
  check("`diagnose` with that id in a live `rewynd mcp` session answers for the 500 and names its exception",
    answer.status_code === 500 && answer.request_id?.startsWith(ORDERS) && /^QueryFailedError: null value in column "total"/.test(exception?.summary ?? ""),
    { status_code: answer.status_code, request_id: answer.request_id, exception: exception?.summary });
  check("its dashboard_url is the request's page on this dashboard", answer.dashboard_url === `${DASHBOARD}requests/${ORDERS}`, answer.dashboard_url);
  await page.goto(answer.dashboard_url);
  await page.getByTestId("det-header").filter({ hasText: "/api/orders" }).waitFor();
  const header = (await page.getByTestId("det-header").innerText()).replace(/\s+/g, " ").trim();
  await page.screenshot({ path: join(out, "04-dashboard-url-detail.png") });
  check("the dashboard_url opens the same POST /api/orders → 500", /POST/.test(header) && /500/.test(header), header);

  // Offline: back on the list, stop the core and record what the page shows.
  await page.goto(DASHBOARD);
  await page.getByTestId("list-count").filter({ hasText: "9 recorded" }).waitFor();
  const style = () => page.evaluate(() => {
    const tape = document.querySelector('[data-testid="tape"]');
    const bar = document.querySelector('[data-testid="listbar"]');
    const row = document.querySelector('[role="grid"] [role="row"]');
    return {
      listbar_class: bar?.className, tape_opacity: tape && getComputedStyle(tape).opacity,
      tape_filter: tape && getComputedStyle(tape).filter, row_filter: row && getComputedStyle(row).filter,
      banner: document.querySelector('[data-testid="banner-offline"]')?.textContent?.replace(/\s+/g, " ").trim() ?? null,
    };
  });
  const live = await style();
  say(`while the core runs: ${JSON.stringify(live)}`);
  for (const pid of cores()) process.kill(pid, "SIGTERM");
  say("the core is stopped (SIGTERM to every rewynd serve)");
  await page.getByTestId("banner-offline").waitFor({ timeout: 15_000 });
  const offline = await style();
  say(`once the core stopped: ${JSON.stringify(offline)}`);
  await page.screenshot({ path: join(out, "05-offline-list.png") });
  writeFileSync(join(out, "offline-styles.json"), `${JSON.stringify({ live, offline }, null, 2)}\n`);
  check("with the core stopped the list says so, and keeps its rows in greyscale and its tape dimmed",
    offline.banner?.startsWith("rewynd core is not running") && offline.row_filter === "grayscale(1)" && Number(offline.tape_opacity) < 1 && Number(live.tape_opacity) === 1,
    { live, offline });
  await context.close();
} finally {
  await browser.close();
  for (const pid of cores()) process.kill(pid, "SIGTERM");
}

console.log("TAP version 13");
console.log(`1..${results.length}`);
let failed = 0;
results.forEach(([name, ok, details], i) => {
  console.log(`${ok ? "ok" : "not ok"} ${i + 1} - ${name}`);
  console.log(`  # ${JSON.stringify(details).slice(0, 1500)}`);
  failed += ok ? 0 : 1;
});
process.exit(failed ? 1 : 0);

// REQ-044 criterion 3 in the browser (REWYND-030 AC-5): examples/java-spring recorded under the
// OpenTelemetry Java agent 2.33.1, the exact OTLP/HTTP protobuf bytes it posted
// (core/internal/ingest/testdata/java-agent, never re-recorded here), posted unchanged to a real
// core's /v1/traces and /v1/logs. Its four requests are listed, and a request's detail shows its
// JDBC spans as queries with their bound parameters and its JDK HttpClient span as the outbound
// call, for both of the agent's database conventions.

import { expect, test, type Page } from "@playwright/test";
import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { startCore, type Core } from "./core.ts";
import { post } from "./otlp.ts";

const recordings = resolve(fileURLToPath(import.meta.url), "../../../../../core/internal/ingest/testdata/java-agent");

let core: Core | undefined;
test.afterEach(async () => {
  await core?.stop();
  core = undefined;
});

/** postRecording posts one run's recorded exports, every trace export then every log export, as the agent sent them. */
async function postRecording(run: string): Promise<void> {
  const dir = join(recordings, run);
  for (const signal of ["traces", "logs"] as const) {
    const files = readdirSync(dir).filter((f) => f.startsWith(`${signal}-`) && f.endsWith(".binpb"));
    expect(files.length, `${signal} in ${dir}`).toBeGreaterThan(0);
    for (const f of files.sort()) await post(core!.otlp, `/v1/${signal}`, readFileSync(join(dir, f)));
  }
}

/** open opens the request whose row reads method and path, from the list. */
async function open(page: Page, method: string, path: string): Promise<void> {
  await page.getByRole("button", { name: new RegExp(`^${method} ${path.replace(/\//g, "\\/")}(?![\\w/])`) }).click();
  await expect(page.getByTestId("det-header")).toContainText(path);
}

for (const [run, dbSystem] of [
  ["default", "h2"], // db.system and db.statement, the agent's default
  ["stable-database", "h2database"], // db.system.name and db.query.text (-Dotel.semconv-stability.opt-in=database)
] as const) {
  test(`AC-5: the Java agent's recorded exports (${run}) render as spring-shop's four requests; GET /api/pay shows its JDBC query with its parameter and its HTTP client call, POST /api/orders its INSERT with both parameters`, async ({ page }) => {
    core = await startCore();
    await postRecording(run);
    await page.goto(core.url);
    await expect(page.getByTestId("list-count")).toHaveText("4 recorded");
    const rows = page.locator('[role="grid"] [role="row"]');
    await expect(rows.locator(".c-svc")).toHaveText(["spring-shop", "spring-shop", "spring-shop", "spring-shop"]);
    expect((await rows.locator(".req").allTextContents()).map((t) => t.trim().replace(/\s+/g, " ")).sort()).toEqual(
      ["GET /api/pay", "GET /api/users", "GET /api/users/1", "POST /api/orders"].sort(),
    );

    await open(page, "GET", "/api/pay");
    const query = page.getByTestId("q");
    await expect(query).toHaveCount(1);
    await expect(query).toContainText("SELECT total FROM orders WHERE id = ?");
    await expect(query).toContainText(dbSystem);
    await expect(query.getByTestId("q-params")).toHaveText(/^\$1\s*1$/);
    const call = page.getByTestId("out-row");
    await expect(call).toHaveCount(1);
    await expect(call).toContainText("POST");
    await expect(call).toContainText(/http:\/\/127\.0\.0\.1:\d+\/stub\/charge/);
    await expect(call).toContainText("502");
    const tree = page.getByTestId("wf").locator('[role="treeitem"]');
    await expect(tree.locator(".ty")).toContainText(["http_server", "db_query", "http_client"]);

    await page.goto(core.url);
    await open(page, "POST", "/api/orders");
    await expect(page.getByTestId("q")).toContainText("INSERT INTO orders (user_id, item) VALUES (?, ?)");
    await expect(page.getByTestId("q").getByTestId("q-params")).toHaveText(/^\$1\s*1\s*\$2\s*notebook$/);
    await expect(page.getByTestId("exc").first()).toContainText("JdbcSQLIntegrityConstraintViolationException");
  });
}

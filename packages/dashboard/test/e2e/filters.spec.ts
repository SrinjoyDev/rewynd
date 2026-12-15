// REWYND-019 in the browser: the list's filters, search and address, against a real core seeded
// through OTLP with the parity buffer (otlp.ts parity: every status class, errors, the slow
// thresholds, jobs, examples/distributed's gateway → billing checkouts, one endpoint served by two
// services) and core/cmd/eval-seed's five scenarios. Every filter is driven through its control and
// its rows are compared with `rewynd ls --json` and the same flags over the same database (AC-1,
// AC-2, AC-3). Axe runs on every state captured.

import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { evalSeed, startCore, type Core } from "./core.ts";
import { EXPRESS, http, parity, send } from "./otlp.ts";

type Row = { id: string; method: string; path: string; route?: string; service?: string; kind?: string; status_code: number; error: boolean; duration_ms: number; started_at: number };

let core: Core;
let all: Row[];

// The list's order: started_at desc, then id desc (eval-seed's scenarios share one start time).
const order = (rows: Row[]) => [...rows].sort((a, b) => b.started_at - a.started_at || (a.id < b.id ? 1 : a.id > b.id ? -1 : 0));
const ids = (rows: Row[]) => order(rows).map((r) => r.id);

/** ls is `rewynd ls --json` with flags over the test core's database; every row unless --last is given. */
function ls(...flags: string[]): Row[] {
  const run = core.cli(["ls", "--json", ...(flags.includes("--last") ? [] : ["--last", "1000"]), ...flags]);
  expect(run.code, run.out).toBe(0);
  return (JSON.parse(run.out) as Row[] | null) ?? [];
}

test.beforeAll(async () => {
  core = await startCore();
  const n = new Set(parity(0n).map((s) => s.traceId)).size; // a distributed checkout is two stories, one request
  await send(core.otlp, parity((BigInt(Date.now()) - BigInt((n + 5) * 1000)) * 1_000_000n));
  evalSeed(core);
  all = ls();
  expect(all.length).toBe(n + 5);
});

test.afterAll(async () => {
  await core?.stop();
});

async function open(page: Page, path = "/", theme: "dark" | "light" = "dark"): Promise<void> {
  // Tall enough that every row of the parity buffer is rendered, so the grid can be read whole.
  await page.setViewportSize({ width: 1280, height: 3200 });
  await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
  page.on("dialog", (d) => {
    throw new Error(`a dialog opened: ${d.message()}`);
  });
  await page.goto(new URL(path, core.url).href);
  await expect(page.getByTestId("listbar")).toBeVisible();
}

/** rowIds are the grid's rows in list order. */
function rowIds(page: Page): Promise<string[]> {
  return page.locator('[role="grid"] [role="row"]').evaluateAll((rows) =>
    rows
      .map((r) => [Number(r.getAttribute("aria-rowindex")), (r as HTMLElement).dataset.id ?? ""] as const)
      .sort((a, b) => a[0] - b[0])
      .map(([, id]) => id),
  );
}

/** expectRows waits until the grid holds exactly rows, in the list's order. */
async function expectRows(page: Page, rows: Row[], what: string): Promise<void> {
  await expect.poll(() => rowIds(page), { message: what, timeout: 5000 }).toEqual(ids(rows));
  if (rows.length > 0) await expect(page.getByRole("grid"), what).toHaveAttribute("aria-rowcount", String(rows.length));
  else await expect(page.getByTestId("filtered-empty"), what).toBeVisible();
}

async function expectAxeClean(page: Page, what: string): Promise<void> {
  const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
  const bad = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
  expect(bad.map((v) => `${v.id}: ${v.help} (${v.nodes.map((n) => n.target.join(" ")).join(", ")})`), what).toEqual([]);
}

const clear = (page: Page) => page.getByTestId("req-clear-filters").click();
const radio = (page: Page, name: string) => page.getByRole("radio", { name, exact: true });
const search = (page: Page) => page.getByRole("searchbox", { name: "Search path or request id" });

test.describe("AC-1: each filter returns exactly what rewynd ls returns", () => {
  test("AC-1: status class 2xx, 3xx, 4xx and 5xx equal rewynd ls --status, every class excludes jobs, and All is the whole list", async ({ page }) => {
    await open(page);
    await expectRows(page, ls(), "all");
    for (const cls of ["2xx", "3xx", "4xx", "5xx"]) {
      await radio(page, cls).check();
      const want = ls("--status", cls);
      expect(want.length, cls).toBeGreaterThan(0);
      expect(want.filter((r) => r.kind === "job"), `${cls} excludes jobs`).toEqual([]);
      const [lo, hi] = [Number(cls[0]) * 100, Number(cls[0]) * 100 + 99];
      expect(want.every((r) => r.status_code >= lo && (cls === "5xx" || r.status_code <= hi)), cls).toBe(true);
      await expectRows(page, want, `status ${cls}`);
      await expect(page).toHaveURL(new RegExp(`/\\?status=${cls}$`));
    }
    await radio(page, "All").check();
    await expectRows(page, ls(), "All");
    await expect(page).toHaveURL(core.url);
  });

  test("AC-1: Errors equals rewynd ls --has-error, failed jobs and 5xx included", async ({ page }) => {
    await open(page);
    await page.getByRole("checkbox", { name: "Errors" }).check();
    const want = ls("--has-error");
    expect(want.some((r) => r.kind === "job")).toBe(true);
    expect(want.some((r) => r.status_code >= 500)).toBe(true);
    await expectRows(page, want, "errors");
  });

  test("AC-1: Slow at or above an editable threshold, default 500 ms and labelled with it, equals rewynd ls --slow --slow-ms <n>", async ({ page }) => {
    await open(page);
    const slow = page.getByRole("checkbox", { name: "Slow ≥ 500 ms" });
    await expect(page.getByRole("textbox", { name: "Slow threshold in milliseconds" })).toHaveValue("500");
    await slow.check();
    await expectRows(page, ls("--slow", "--slow-ms", "500"), "slow ≥ 500");
    await expect(page).toHaveURL(/\?slow=500$/);
    for (const n of ["1000", "450", "1"]) {
      await page.getByRole("textbox", { name: "Slow threshold in milliseconds" }).fill(n);
      await expectRows(page, ls("--slow", "--slow-ms", n), `slow ≥ ${n}`);
      await expect(page.getByRole("checkbox", { name: `Slow ≥ ${n} ms` })).toBeChecked();
    }
    await page.getByRole("checkbox", { name: "Slow ≥ 1 ms" }).uncheck();
    await expectRows(page, ls(), "slow off");
    // Off, the field keeps its threshold; editing a valid one turns Slow on again.
    await expect(page.getByRole("textbox", { name: "Slow threshold in milliseconds" })).toHaveValue("1");
    await page.getByRole("textbox", { name: "Slow threshold in milliseconds" }).fill("750");
    await expect(page.getByRole("checkbox", { name: "Slow ≥ 750 ms" })).toBeChecked();
    await expectRows(page, ls("--slow", "--slow-ms", "750"), "slow ≥ 750");
  });

  test("AC-1: Kind narrows to HTTP or jobs", async ({ page }) => {
    await open(page);
    await radio(page, "Jobs").check();
    const jobs = all.filter((r) => r.kind === "job");
    expect(jobs.length).toBe(4);
    await expectRows(page, jobs, "jobs");
    await radio(page, "HTTP").check();
    await expectRows(page, all.filter((r) => r.kind !== "job"), "http");
    await radio(page, "All kinds").check();
    await expectRows(page, all, "all kinds");
  });

  test("AC-1: Last N from 1 to the capacity equals rewynd ls --last, alone and with a filter", async ({ page }) => {
    await open(page);
    const last = page.getByRole("textbox", { name: "Last" });
    for (const n of ["1", "5", "20", "1000"]) {
      await last.fill(n);
      await expectRows(page, ls("--last", n), `last ${n}`);
    }
    await last.fill("2");
    await radio(page, "5xx").check();
    await expectRows(page, ls("--status", "5xx", "--last", "2"), "5xx, last 2");
    await last.fill("");
    await expectRows(page, ls("--status", "5xx"), "last cleared");
  });
});

test.describe("AC-2: services, OR within them, AND across filters, and Clear filters", () => {
  test("AC-2: the services control lists the services present in the buffer, notes the any-span rule, and billing shows gateway's checkouts that reached it", async ({ page }) => {
    await open(page);
    await page.getByTestId("req-filter-service").click();
    const recorded = (await (await fetch(new URL("api/v1/services", core.url))).json()) as { services: { name: string }[] };
    const names = recorded.services.map((s) => s.name);
    expect(names).toEqual(expect.arrayContaining(["api", "billing", "gateway", "worker", EXPRESS]));
    const group = page.getByRole("group", { name: "Services present in the buffer" });
    await expect(group).toContainText("A request matches when any span of its trace ran in a chosen service.");
    await expect.poll(() => group.getByRole("checkbox").evaluateAll((els) => els.map((e) => (e as HTMLInputElement).value))).toEqual(names);
    await expectAxeClean(page, "services popover");

    await group.getByRole("checkbox", { name: "billing" }).check();
    const billing = ls("--service", "billing");
    expect(billing.filter((r) => r.service === "gateway").length, "gateway checkouts that reached billing").toBe(4);
    expect(billing.some((r) => r.service === "billing")).toBe(true);
    await expectRows(page, billing, "billing");
    await expect(page.getByTestId("req-filter-service")).toHaveText("Services: billing");
    await expect(page).toHaveURL(/\?service=billing$/);

    // Chosen services combine with OR.
    await group.getByRole("checkbox", { name: "worker" }).check();
    await expectRows(page, ls("--service", "billing,worker"), "billing or worker");
    await expect(page.getByTestId("req-filter-service")).toHaveText("Services: billing, worker");

    // Esc closes the popover and returns focus to its summary.
    await page.keyboard.press("Escape");
    await expect(page.locator("#f-svc")).not.toHaveAttribute("open");
    await expect(page.getByTestId("req-filter-service")).toBeFocused();
  });

  test("AC-2: filters combine with AND, and Clear filters returns the unfiltered list in one action", async ({ page }) => {
    await open(page);
    await page.getByTestId("req-filter-service").click();
    await page.getByRole("checkbox", { name: "billing" }).check();
    await page.locator("main").click({ position: { x: 5, y: 5 } }); // a click outside closes the popover
    await expect(page.locator("#f-svc")).not.toHaveAttribute("open");
    await radio(page, "5xx").check();
    const want = ls("--service", "billing", "--status", "5xx");
    expect(want.length).toBe(1);
    await expectRows(page, want, "billing and 5xx");
    await page.getByRole("checkbox", { name: "Errors" }).check();
    await page.getByRole("checkbox", { name: "Slow ≥ 500 ms" }).check();
    await expectRows(page, ls("--service", "billing", "--status", "5xx", "--has-error", "--slow", "--slow-ms", "500"), "billing, 5xx, errors, slow");
    await page.getByRole("checkbox", { name: "Errors" }).uncheck();
    await page.getByRole("checkbox", { name: /^Slow ≥/ }).uncheck();
    await radio(page, "All").check();
    await search(page).fill("checkout");
    await expectRows(page, ls("--service", "billing", "--path", "checkout"), "billing and path");

    await expect(page.getByTestId("list-count")).toHaveText(`Showing 4 of ${all.length} recorded`);
    await clear(page);
    await expectRows(page, all, "cleared");
    await expect(page).toHaveURL(core.url);
    await expect(page.getByTestId("list-count")).toHaveText(`${all.length} recorded`);
    await expect(page.getByTestId("req-clear-filters")).toBeDisabled();
    await expect(search(page)).toBeFocused();
    await expect(search(page)).toHaveValue("");
  });

  test("AC-2: the services control refreshes as a new service records its first request", async ({ page }) => {
    const own = await startCore();
    try {
      await send(own.otlp, [http({ path: "/a" })]);
      await page.setViewportSize({ width: 1280, height: 800 });
      await page.goto(own.url);
      await page.getByTestId("req-filter-service").click();
      const group = page.getByRole("group", { name: "Services present in the buffer" });
      await expect(group.getByRole("checkbox")).toHaveCount(1);
      await send(own.otlp, [http({ service: "inventory", path: "/stock" })]);
      await expect(group.getByRole("checkbox", { name: "inventory" })).toBeVisible({ timeout: 3000 });
    } finally {
      await own.stop();
    }
  });
});

test.describe("AC-3: search by path or id, debounced, with / and Esc", () => {
  test("AC-3: the search box matches a case-insensitive path substring as rewynd ls --path does, with one query per 150 ms of typing", async ({ page }) => {
    await open(page);
    const queries: string[] = [];
    page.on("request", (r) => {
      const u = new URL(r.url());
      if (u.pathname === "/api/v1/requests" && u.searchParams.has("q")) queries.push(u.searchParams.get("q")!);
    });
    await search(page).pressSequentially("users", { delay: 30 });
    await expectRows(page, ls("--path", "users"), "users");
    expect(queries, "one query for the whole word").toEqual(["users"]);
    await search(page).fill("USERS");
    await expectRows(page, ls("--path", "users"), "USERS (case-insensitive)");
    await expect(page).toHaveURL(/\?q=USERS$/);
  });

  test("AC-3: an 8-character and a full 32-character id find their request although its path does not contain them", async ({ page }) => {
    const target = all.find((r) => r.path === "/api/pay")!;
    for (const q of [target.id.slice(0, 8), target.id]) expect(target.path.includes(q)).toBe(false);
    await open(page);
    for (const q of [target.id.slice(0, 8), target.id]) {
      await search(page).fill(q);
      await expectRows(page, all.filter((r) => r.id.startsWith(q) || r.path.toLowerCase().includes(q)), `id ${q.length}`);
      expect(await rowIds(page)).toContain(target.id);
    }
  });

  test("AC-3: / focuses the search box, and Esc clears it, runs the list and leaves the box", async ({ page }) => {
    await open(page);
    await page.locator("body").click({ position: { x: 600, y: 2000 } });
    await page.keyboard.press("/");
    await expect(search(page)).toBeFocused();
    await expect(search(page)).toHaveValue("");
    await page.keyboard.type("feed");
    await expectRows(page, ls("--path", "feed"), "feed");
    await page.keyboard.press("Escape");
    await expect(search(page)).toHaveValue("");
    await expect(search(page)).not.toBeFocused();
    await expectRows(page, all, "search cleared");
    await expect(page).toHaveURL(core.url);
  });
});

test.describe("AC-4: an invalid threshold or N is refused at the control", () => {
  for (const [field, values, message] of [
    ["Slow threshold in milliseconds", ["-5", "abc", "0", "600001", "1.5"], "Slow threshold must be a whole number of ms from 1 to 600000."],
    ["Last", ["-3", "x", "0", "1001", "2.5"], "Last N must be a whole number from 1 to 1000 (the buffer capacity)."],
  ] as const) {
    test(`AC-4: ${field}: ${values.join(", ")} each show the inline message, mark the field invalid, keep the previous results and query nothing`, async ({ page }) => {
      await open(page);
      await radio(page, "4xx").check();
      const before = ls("--status", "4xx");
      await expectRows(page, before, "4xx");
      const sent: string[] = [];
      page.on("request", (r) => {
        if (new URL(r.url()).pathname === "/api/v1/requests") sent.push(r.url());
      });
      const input = page.getByRole("textbox", { name: field });
      for (const v of values) {
        await input.fill(v);
        await expect(input, v).toHaveAttribute("aria-invalid", "true");
        await expect(page.getByRole("alert").filter({ hasText: message }), v).toHaveText(message);
        // The field names its message.
        const described = await input.getAttribute("aria-describedby");
        await expect(page.locator(`#${described}`)).toHaveText(message);
        await page.waitForTimeout(400); // past the debounce
        expect(sent, `${v} sent nothing`).toEqual([]);
        expect(await rowIds(page), `${v} kept the previous results`).toEqual(ids(before));
      }
      await expectAxeClean(page, `${field} invalid`);
      await expect(page).toHaveURL(/\?status=4xx$/);
    });
  }
});

test.describe("AC-5: the address holds the filters", () => {
  test("AC-5: billing and 5xx appear in the address, and that address opened in a new tab shows the same list; filters replace the history entry, opening a request pushes one", async ({ page, context }) => {
    await open(page);
    const length = await page.evaluate(() => history.length);
    await page.getByTestId("req-filter-service").click();
    await page.getByRole("checkbox", { name: "billing" }).check();
    await page.keyboard.press("Escape");
    await radio(page, "5xx").check();
    await expect(page).toHaveURL(/\/\?status=5xx&service=billing$/);
    const want = ls("--status", "5xx", "--service", "billing");
    await expectRows(page, want, "first tab");
    expect(await page.evaluate(() => history.length), "filters replace the history entry").toBe(length);

    const tab = await context.newPage();
    await tab.setViewportSize({ width: 1280, height: 3200 });
    await tab.goto(page.url());
    await expectRows(tab, want, "new tab");
    await expect(tab.getByRole("radio", { name: "5xx", exact: true })).toBeChecked();
    await expect(tab.getByTestId("req-filter-service")).toHaveText("Services: billing");
    await tab.close();

    // Opening a request pushes an entry; back returns to the same filtered list.
    await page.getByRole("grid").getByRole("button").first().click();
    await expect(page).toHaveURL(/\/requests\/[0-9a-f]{8,32}$/);
    expect(await page.evaluate(() => history.length)).toBe(length + 1);
    await page.goBack();
    await expect(page).toHaveURL(/\/\?status=5xx&service=billing$/);
    await expectRows(page, want, "back");
  });

  test("AC-5: unknown or malformed parameters are ignored with a dismissible notice naming them, the address is cleaned, and no error page shows", async ({ page }) => {
    await open(page, "/?status=6xx&slow=-5");
    const notice = page.getByTestId("url-notice");
    await expect(notice).toHaveText("Ignored 2 filter parameters in the address: status=6xx, slow=-5. Showing the list without them.");
    await expect(notice.locator("code")).toHaveText(["status=6xx", "slow=-5"]);
    await expect(page).toHaveURL(core.url);
    await expectRows(page, all, "unfiltered");
    await expectAxeClean(page, "notice");
    await page.getByRole("button", { name: "Dismiss notice" }).click();
    await expect(notice).toHaveCount(0);
    await expect(search(page)).toBeFocused();

    await page.goto(new URL("/?service=nosuch&status=5xx&limit=5&q=%zz", core.url).href);
    await expect(page.getByTestId("url-notice")).toHaveText(
      "Ignored 3 filter parameters in the address: service=nosuch, limit=5, q=%zz. Showing the list without them.",
    );
    await expect(page).toHaveURL(/\/\?status=5xx$/);
    await expectRows(page, ls("--status", "5xx"), "status kept");

    await page.goto(new URL("/?last=1001", core.url).href);
    await expect(page.getByTestId("url-notice")).toHaveText("Ignored 1 filter parameter in the address: last=1001. Showing the list without it.");
  });

  test("AC-5: every value the notice drops is one the API refuses, and every value it keeps the API takes", async () => {
    for (const q of ["status=6xx", "slow=-5", "slow=600001", "last=1001", "service=nosuch", "entry_service=nosuch", "kind=jobs", "error=0", "limit=5x"]) {
      const res = await fetch(new URL(`api/v1/requests?${q}`, core.url));
      expect(res.status, q).toBe(400);
    }
    for (const q of ["status=3xx", "slow=600000", "last=1000", "service=billing", `entry_service=${encodeURIComponent(EXPRESS)}`, "q=%2F%2F"]) {
      const res = await fetch(new URL(`api/v1/requests?${q}`, core.url));
      expect(res.status, q).toBe(200);
    }
  });

  test("AC-5: the last service selection is restored from browser storage when the page opens without filter parameters, less services no longer recorded", async ({ page, context }) => {
    await open(page);
    await page.getByTestId("req-filter-service").click();
    await page.getByRole("checkbox", { name: "worker" }).check();
    await expect(page).toHaveURL(/\?service=worker$/);
    expect(await page.evaluate(() => localStorage.getItem("rewynd.services"))).toBe('["worker"]');

    const tab = await context.newPage();
    await tab.setViewportSize({ width: 1280, height: 3200 });
    await tab.goto(core.url);
    await expect(tab).toHaveURL(/\?service=worker$/);
    await expectRows(tab, ls("--service", "worker"), "restored");
    await expect(tab.getByTestId("url-notice")).toHaveCount(0);

    // An address with filter parameters is shown as it is: storage does not add to it.
    await tab.goto(new URL("/?status=2xx", core.url).href);
    await expect(tab).toHaveURL(/\/\?status=2xx$/);
    await expectRows(tab, ls("--status", "2xx"), "address wins");

    // A remembered service the buffer no longer holds is dropped silently.
    await tab.evaluate(() => localStorage.setItem("rewynd.services", '["gone","worker"]'));
    await tab.goto(core.url);
    await expect(tab).toHaveURL(/\?service=worker$/);
    await expect(tab.getByTestId("url-notice")).toHaveCount(0);
    await tab.close();
  });
});

test.describe("AC-6: filters that match nothing are not an empty buffer", () => {
  test("AC-6: searching graphql reads 'No requests match these filters — N recorded', offers Clear filters, and never shows onboarding", async ({ page }) => {
    await open(page);
    await search(page).fill("graphql");
    await expect(page.getByTestId("filtered-empty")).toBeVisible();
    await expect(page.getByRole("heading", { level: 2 })).toHaveText(`No requests match these filters — ${all.length} recorded`);
    await expect(page.getByTestId("filtered-empty")).toContainText("The buffer is not empty: everything recorded is hidden by the filters above.");
    await expect(page.getByTestId("onboarding")).toHaveCount(0);
    await expect(page.getByTestId("onb-cleared")).toHaveCount(0);
    await expect(page.getByTestId("list-count")).toHaveText(`Showing 0 of ${all.length} recorded`);
    // The tape still draws every recorded flow, all of them faded.
    await expect(page.locator(".tape .tk")).toHaveCount(all.length);
    await expect(page.locator(".tape .tk:not(.is-out)")).toHaveCount(0);
    await expectAxeClean(page, "filtered empty");
    await page.getByTestId("empty-clear-filters").click();
    await expectRows(page, all, "cleared");
    await expect(page.locator(".tape .tk.is-out")).toHaveCount(0);
  });

  test("AC-6: a chosen service that leaves the buffer keeps its filter and matches nothing until it records again", async ({ page }) => {
    const own = await startCore();
    try {
      await send(own.otlp, [http({ service: "billing", path: "/charge" }), http({ path: "/a" })]);
      await page.setViewportSize({ width: 1280, height: 800 });
      await page.goto(new URL("/?service=billing", own.url).href);
      await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "1");
      expect(own.cli(["clear"]).code).toBe(0);
      await send(own.otlp, [http({ path: "/b" })]);
      await expect(page.getByTestId("filtered-empty")).toBeVisible();
      await expect(page.getByRole("heading", { level: 2 })).toHaveText("No requests match these filters — 1 recorded");
      await expect(page).toHaveURL(/\?service=billing$/);
      await send(own.otlp, [http({ service: "billing", path: "/charge-again" })]);
      await expect(page.getByRole("grid")).toHaveAttribute("aria-rowcount", "1", { timeout: 5000 });
      await expect(page.getByRole("grid")).toContainText("/charge-again");
    } finally {
      await own.stop();
    }
  });
});

test.describe("AC-8: the load view's endpoint", () => {
  const endpoint = (method: string, route: string, service?: string) =>
    all.filter((r) => r.method === method && (r.route || r.path) === route && (service === undefined || r.service === service));

  test("AC-8: an endpoint opened from the load view shows a removable chip and exactly its method, route and entry service's requests", async ({ page }) => {
    await open(page, `/?method=GET&route=/api/users&entry_service=${EXPRESS}`);
    const chip = page.getByTestId("endpoint-chip");
    await expect(chip).toHaveText("EndpointGET /api/users · @rewynd/example-express-postgres");
    const want = endpoint("GET", "/api/users", EXPRESS);
    expect(want.length).toBe(3);
    expect(endpoint("GET", "/api/users").length, "the same endpoint in api is not shown").toBe(8);
    await expectRows(page, want, "endpoint in express");
    await expect(page.getByTestId("list-count")).toHaveText(`Showing 3 of ${all.length} recorded`);
    await expectAxeClean(page, "endpoint chip");

    await page.getByRole("button", { name: "Remove endpoint filter" }).click();
    await expect(chip).toHaveCount(0);
    await expect(page).toHaveURL(core.url);
    await expectRows(page, all, "widened");
    await expect(search(page)).toBeFocused();
  });

  test("AC-8: an endpoint with no service is method and route, or path when there is no route, across services", async ({ page }) => {
    await open(page, "/?method=GET&route=/api/users");
    await expect(page.getByTestId("endpoint-chip")).toHaveText("EndpointGET /api/users");
    await expectRows(page, endpoint("GET", "/api/users"), "unsplit endpoint");
    await page.goto(new URL("/?method=GET&route=/old-home", core.url).href);
    await expectRows(page, endpoint("GET", "/old-home"), "path when there is no route");
    expect(endpoint("GET", "/old-home").length).toBe(1);
  });
});

// Baselines in the load view (REWYND-025): the save dialog's name rule, which mirrors the server's
// baseline.ValidName (AC-1, threat T9), every refusal with its message in the prototype's order and
// the valid edge cases; how a comparison reads (AC-3): the CLI's durations, whole-percent changes,
// percentage points, better and worse as words, throughput never judged; the scopes a mismatch
// names (AC-4); and the baseline list's lines (AC-5).

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, test } from "node:test";
import { fileURLToPath } from "node:url";
import { decodeCompareResponse, type BaselineInfo, type EndpointDelta, type StatsDiff } from "../../src/api/types.ts";
import {
  baseMeta,
  compareCells,
  compareRow,
  errorRateDelta,
  latencyDelta,
  mismatchText,
  NAME_MAX,
  nameRefusal,
  NOTHING_WRITTEN,
  savedAt,
  scopeWords,
  since,
  snapshotFile,
  throughputDelta,
  validName,
} from "../../src/logic/baselines.ts";
import { plural } from "../../src/logic/format.ts";

const testdata = resolve(fileURLToPath(import.meta.url), "../../../../../core/internal/ui/testdata");
const golden = (name: string): unknown => JSON.parse(readFileSync(resolve(testdata, name), "utf8"));

// The server's rule, written out again here: ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$ and no "..".
const serverRule = (n: string) => /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(n) && !n.includes("..");

describe("the name rule (AC-1, T9)", () => {
  const SLASH = "Slashes and “..” are not allowed — the name becomes one file inside snapshots/.";
  const SPACE = "Spaces are not allowed — use - or _ instead.";
  const START = "Start with a letter or a digit.";
  const OTHER = "Use only letters, digits, “.”, “_” and “-”.";

  test("each refusal says why, in the prototype's order", () => {
    const cases: [string, string][] = [
      ["", "Enter a name."],
      ["../x", SLASH],
      ["..", SLASH],
      ["a/b", SLASH],
      ["a\\b", SLASH],
      ["a..b", SLASH],
      ["before v2", SPACE],
      [" before", SPACE],
      ["tab\there", SPACE],
      ["nbsp x", SPACE],
      [".hidden", START],
      ["-x", START],
      ["_x", START],
      ["a".repeat(65), "Use at most 64 characters (65 now)."],
      ["a".repeat(80), "Use at most 64 characters (80 now)."],
      ["before!", OTHER],
      ["naïve", OTHER],
      ["a:b", OTHER],
      ["50%", OTHER],
    ];
    for (const [name, why] of cases) assert.equal(nameRefusal(name), why, JSON.stringify(name));
  });

  test("a slash wins over a space, a space over the first character, and the first character over the length", () => {
    assert.equal(nameRefusal("a b/c"), SLASH);
    assert.equal(nameRefusal(" .x"), SPACE);
    assert.equal(nameRefusal(`-${"a".repeat(70)}`), START);
    assert.equal(nameRefusal(`${"a".repeat(70)}!`), "Use at most 64 characters (71 now).");
  });

  test("valid names, edge cases included, are saved as they are", () => {
    for (const name of ["before", "B", "9", "a".repeat(NAME_MAX), "before-fix_2.v1", "v1.2.3", "A-", "x_", "1.", "release.2026-10-29"]) {
      assert.equal(nameRefusal(name), null, name);
      assert.equal(validName(name), true, name);
    }
  });

  test("the dashboard accepts exactly the names the server accepts", () => {
    const probes = ["", "a", "a".repeat(64), "a".repeat(65), "a.b", "a..b", ".a", "a.", "-a", "a-", "_a", "a_", "a b", "a/b", "a\\b", "ä", "a~", "A9", "9A", "x.y.z"];
    for (const name of probes) {
      assert.equal(validName(name), serverRule(name), name);
      assert.equal(nameRefusal(name) === null, serverRule(name), name);
    }
  });

  test("every refusal ends with “Nothing was written.” in the dialog", () => {
    assert.equal(NOTHING_WRITTEN, " Nothing was written.");
  });

  test("the hint names the file while the name is valid, else snapshots/<name>.json", () => {
    assert.equal(snapshotFile("before"), "snapshots/before.json");
    assert.equal(snapshotFile(""), "snapshots/<name>.json");
    assert.equal(snapshotFile("../etc/passwd"), "snapshots/<name>.json");
  });
});

describe("how a comparison reads (AC-3)", () => {
  test("a latency change: sign, the CLI's duration, whole percent, and a word", () => {
    assert.deepEqual(latencyDelta(800, 897), { text: "+97ms (+12%) · worse", judgement: "worse" });
    assert.deepEqual(latencyDelta(125, 85), { text: "−40ms (−32%) · better", judgement: "better" });
    assert.deepEqual(latencyDelta(340, 120), { text: "−220ms (−65%) · better", judgement: "better" });
    assert.deepEqual(latencyDelta(900, 1240), { text: "+340ms (+38%) · worse", judgement: "worse" });
    assert.deepEqual(latencyDelta(1000, 2500), { text: "+1.50s (+150%) · worse", judgement: "worse" });
  });

  test("under 1 % is neither better nor worse, and says no word", () => {
    assert.deepEqual(latencyDelta(1000, 1009), { text: "+9ms (+1%)", judgement: "neutral" });
    assert.deepEqual(latencyDelta(1000, 1010), { text: "+10ms (+1%) · worse", judgement: "worse" });
    assert.deepEqual(latencyDelta(100, 100), { text: "+0ms (+0%)", judgement: "neutral" });
  });

  test("with no base there is no percent; any change is judged by its sign", () => {
    assert.deepEqual(latencyDelta(0, 0), { text: "+0ms", judgement: "neutral" });
    assert.deepEqual(latencyDelta(0, 12), { text: "+12ms · worse", judgement: "worse" });
  });

  test("the percent is rounded as Go's %.0f rounds it, half to even", () => {
    assert.equal(latencyDelta(200, 201).text, "+1ms (+0%)"); // 0.5 % rounds to even 0
    assert.equal(latencyDelta(200, 203).text, "+3ms (+2%) · worse"); // 1.5 % rounds to even 2
  });

  test("the error rate changes in percentage points; under 0.05 pp is neither", () => {
    assert.deepEqual(errorRateDelta(0.02, 0.032), { text: "+1.2 pp · worse", judgement: "worse" });
    assert.deepEqual(errorRateDelta(0.03, 0.022), { text: "−0.8 pp · better", judgement: "better" });
    assert.deepEqual(errorRateDelta(0.1, 0.1004), { text: "+0.0 pp", judgement: "neutral" });
    assert.deepEqual(errorRateDelta(0, 0), { text: "+0.0 pp", judgement: "neutral" });
  });

  test("throughput carries no judgement, up or down", () => {
    assert.deepEqual(throughputDelta(0.07, 0.12), { text: "+0.05 req/s", judgement: "neutral" });
    assert.deepEqual(throughputDelta(2, 1), { text: "−1.00 req/s", judgement: "neutral" });
  });

  test("the five figures of the API's diff, in order, as base → current and change", () => {
    const d = decodeCompareResponse(golden("baseline-compare.json")).diff;
    const cells = compareCells(d);
    assert.deepEqual(
      cells.map((c) => [c.id, c.label, c.base, c.cur, c.delta.text, c.delta.judgement]),
      [
        ["p50", "p50", "10ms", "371ms", "+361ms (+3612%) · worse", "worse"],
        ["p95", "p95", "20ms", "583ms", "+563ms (+2816%) · worse", "worse"],
        ["p99", "p99", "30ms", "583ms", "+553ms (+1844%) · worse", "worse"],
        ["error-rate", "Error rate", "0.0%", "16.7%", "+16.7 pp · worse", "worse"],
        ["throughput", "Throughput", "0.00/s", "0.57/s", "+0.57 req/s", "neutral"],
      ],
    );
  });

  test("an endpoint reads as changed, new or gone, with “—” for a figure that does not exist", () => {
    const e = (o: Partial<EndpointDelta>): EndpointDelta => ({ method: "GET", route: "/api/users", base_p95_ms: 0, cur_p95_ms: 0, base_error_rate: 0, cur_error_rate: 0, ...o });
    const changed = compareRow(e({ base_p95_ms: 340, cur_p95_ms: 120, base_error_rate: 0.1, cur_error_rate: 0.025 }));
    assert.deepEqual(changed, {
      key: "\u0000GET /api/users",
      service: null,
      endpoint: "GET /api/users",
      change: "changed",
      baseP95: "340ms",
      curP95: "120ms",
      delta: { text: "−220ms (−65%) · better", judgement: "better" },
      errors: "10% → 2%",
    });
    const fresh = compareRow(e({ route: "/api/new", cur_p95_ms: 12, cur_error_rate: 0.5, new: true }));
    assert.deepEqual([fresh.change, fresh.baseP95, fresh.curP95, fresh.delta, fresh.errors], ["new", "—", "12ms", null, "— → 50%"]);
    const gone = compareRow(e({ route: "/api/old", base_p95_ms: 30, base_error_rate: 0, gone: true, service: "billing" }));
    assert.deepEqual([gone.change, gone.baseP95, gone.curP95, gone.delta, gone.errors, gone.service], ["gone", "30ms", "—", null, "0% → —", "billing"]);
  });

  test("every endpoint of the golden diff has a row, keyed apart", () => {
    const d: StatsDiff = decodeCompareResponse(golden("baseline-compare.json")).diff;
    const rows = d.endpoints.map(compareRow);
    assert.equal(rows.length, d.endpoints.length);
    assert.equal(new Set(rows.map((r) => r.key)).size, rows.length);
    for (const [i, r] of rows.entries()) assert.equal(r.change, d.endpoints[i]!.new ? "new" : d.endpoints[i]!.gone ? "gone" : "changed");
  });
});

describe("the scopes a mismatch names (AC-4)", () => {
  test("both scopes, the baseline's as “the last N flows” or “the whole buffer”", () => {
    assert.equal(
      mismatchText("before", { last: 100 }, {}),
      "Scopes differ: baseline “before” covers the last 100 flows, all services; now: whole buffer, all services. Deltas compare different windows.",
    );
    assert.equal(
      mismatchText("b", { services: ["billing", "gateway"] }, { services: ["billing"], last: 1 }),
      "Scopes differ: baseline “b” covers the whole buffer, billing, gateway; now: last 1 flow, billing. Deltas compare different windows.",
    );
  });

  test("a baseline the CLI saved without a scope counts as the whole buffer and all services", () => {
    assert.equal(
      mismatchText("Nightly run", null, { last: 100 }),
      "Scopes differ: baseline “Nightly run” covers the whole buffer, all services; now: last 100 flows, all services. Deltas compare different windows.",
    );
  });
});

describe("the baseline list (AC-5)", () => {
  const MIN = 60_000;
  const H = 60 * MIN;

  test("saved times: minutes under an hour, hours under 36 hours, then days", () => {
    assert.equal(since(-5 * MIN), "just now");
    assert.equal(since(59_999), "just now");
    assert.equal(since(16 * MIN), "16 min ago");
    assert.equal(since(59 * MIN + 59_999), "59 min ago");
    assert.equal(since(H), "1 h ago");
    assert.equal(since(36 * H - 1), "35 h ago");
    assert.equal(since(36 * H), "1 day ago");
    assert.equal(since(48 * H), "2 days ago");
    assert.equal(since(9 * MIN, true), "9 minutes ago");
    assert.equal(since(MIN, true), "1 minute ago");
    assert.equal(since(2 * H, true), "2 hours ago");
    assert.equal(since(H, true), "1 hour ago");
  });

  const info = (o: Partial<BaselineInfo>): BaselineInfo => ({ name: "before", saved_at: "2026-10-29T10:00:00Z", scope: null, readable: true, writable: true, ...o });
  const at = Date.parse("2026-10-29T10:16:30Z");

  test("each line: when, then what it covers", () => {
    assert.equal(baseMeta(info({ scope: { last: 100 } }), at), "saved 16 min ago · last 100 flows · all services");
    assert.equal(baseMeta(info({ scope: { services: ["billing"], last: 1 } }), at), "saved 16 min ago · last 1 flow · billing");
    assert.equal(baseMeta(info({ scope: { services: ["a", "b"] } }), at), "saved 16 min ago · whole buffer · a, b");
  });

  test("a baseline without a scope reads whole buffer, all services, and says none was recorded", () => {
    assert.equal(baseMeta(info({}), at), "saved 16 min ago · whole buffer · all services (no scope recorded)");
  });

  test("an unreadable file says so, and a time the core could not tell is left out", () => {
    assert.equal(baseMeta(info({ readable: false }), at), "unreadable — not a snapshot file; comparison disabled");
    assert.equal(baseMeta(info({ saved_at: "" }), at), "whole buffer · all services (no scope recorded)");
    assert.equal(savedAt(info({ saved_at: "" })), null);
    assert.equal(savedAt(info({})), Date.parse("2026-10-29T10:00:00Z"));
  });

  test("the scope as the save dialog says it", () => {
    assert.equal(scopeWords({ services: [], last: null }), "whole buffer · all services");
    assert.equal(scopeWords({ services: ["billing"], last: 100 }), "last 100 flows · billing");
  });
});

describe("counts are singular for one (the plural fix carried from REWYND-024's review)", () => {
  test("1 error, 2 errors, 0 errors; 1 flow, 2 flows", () => {
    assert.equal(plural(1, "error"), "1 error");
    assert.equal(plural(2, "error"), "2 errors");
    assert.equal(plural(0, "error"), "0 errors");
    assert.equal(plural(1, "flow"), "1 flow");
    assert.equal(plural(312, "flow"), "312 flows");
    assert.equal(plural(3, "day"), "3 days");
  });
});

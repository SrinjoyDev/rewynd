// Show evidence (REWYND-021 AC-2, AC-3): every problem type of diag.Diagnose resolves to its target
// in the page, by the rules diag and the detectors wrote its summary with: on every seed fixture
// (the CLI's goldens show.<scenario>.json with diagnose.<scenario>.json's problems) and on the API's
// request golden. A problem whose target is not in the trace resolves to nothing. And a detection
// of any type, known or not, lists every field it carries.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { describe, test } from "node:test";
import { fileURLToPath } from "node:url";
import { decodeModelRequest, decodeRequestDetail, type DiagProblem, type ModelRequest } from "../../src/api/types.ts";
import { detectionFields, evidenceTarget, exceptionSummary, oneLine, outboundSummary, rootIndex } from "../../src/logic/evidence.ts";
import { build } from "../../src/logic/spanTree.ts";

const core = resolve(fileURLToPath(import.meta.url), "../../../../../core");
const golden = (dir: string, name: string) => JSON.parse(readFileSync(join(core, dir, name), "utf8")) as Record<string, unknown>;
function seed(scenario: string): { r: ModelRequest; problems: DiagProblem[] } {
  const r = decodeModelRequest(golden("internal/cli/testdata/golden", `show.${scenario}.json`));
  const problems = (golden("internal/cli/testdata/golden", `diagnose.${scenario}.json`).problems ?? []) as DiagProblem[];
  return { r, problems };
}
const targets = (r: ModelRequest, problems: DiagProblem[]) => {
  const t = build(r);
  return problems.map((p, i) => evidenceTarget(p, i, r, t));
};

describe("AC-2: every problem type resolves to its target", () => {
  test("exception: the first exception whose '<type>: <message>' is the summary, then its span (seed checkout-500 and email-job)", () => {
    for (const scenario of ["checkout-500", "email-job"]) {
      const { r, problems } = seed(scenario);
      const e = r.exceptions![0]!;
      assert.deepEqual(targets(r, problems), [{ kind: "exception", exceptionId: e.id, spanId: e.span_id }], scenario);
    }
  });

  test("outbound_error: the failed call whose '<METHOD> <url> -> <status>' is the summary (seed pay-502)", () => {
    const { r, problems } = seed("pay-502");
    assert.deepEqual(targets(r, problems), [{ kind: "span", spanId: r.outbound![0]!.span_id }]);
  });

  test("slow_query, slow_request and query_error: the slow query's span, the root span, the failed query's span (seed orders-update)", () => {
    const { r, problems } = seed("orders-update");
    assert.deepEqual(problems.map((p) => p.type), ["slow_query", "slow_request", "query_error"]);
    const slow = r.queries!.find((q) => q.duration_ms === 120)!;
    const failed = r.queries!.find((q) => q.error)!;
    const root = r.spans!.find((s) => !s.parent_span_id)!;
    assert.deepEqual(targets(r, problems), [
      { kind: "span", spanId: slow.span_id },
      { kind: "span", spanId: root.span_id },
      { kind: "span", spanId: failed.span_id },
    ]);
  });

  test("n_plus_one: the group whose normalized statement is the detection's evidence.statement_normalized (seed users-nplus1)", () => {
    const { r, problems } = seed("users-nplus1");
    const t = build(r);
    const g = [...t.groups.values()][0]!.group;
    assert.deepEqual(targets(r, problems), [{ kind: "group", groupKey: g.key, spanId: g.spans[0]!.span_id }]);
  });

  test("the API's request golden: exception, failed call and failed query each find theirs", () => {
    const d = decodeRequestDetail(golden("internal/ui/testdata", "request.json"));
    assert.deepEqual(targets(d.request, d.problems), [
      { kind: "exception", exceptionId: d.request.exceptions![0]!.id, spanId: "b000000000000003" },
      { kind: "span", spanId: "b000000000000002" },
      { kind: "span", spanId: "b000000000000003" },
    ]);
  });

  test("any other type of detection points at its detection's row: duplicate_outbound, and a type the dashboard does not know", () => {
    const { r } = seed("pay-502");
    const dup = { type: "duplicate_outbound", severity: "high", title: "Duplicate outbound call — POST x ×2", summary: "2 identical calls.", evidence: { count: 2 } };
    const later = { type: "retry_storm", severity: "warn", title: "A later detector", summary: "Something new.", evidence: { attempts: [1, 2, 3], nested: { a: true } } };
    const withDets = { ...r, detections: [dup, later] };
    const problems = [
      { type: "duplicate_outbound", summary: dup.summary },
      { type: "retry_storm", summary: later.summary },
    ];
    assert.deepEqual(targets(withDets, problems), [
      { kind: "detection", index: 0 },
      { kind: "detection", index: 1 },
    ]);
  });

  test("a problem whose target is not in the trace resolves to nothing, and the control is disabled", () => {
    const { r, problems } = seed("pay-502");
    const noSpans = { ...r, spans: [] };
    assert.deepEqual(targets(noSpans, problems), [null]);
    assert.deepEqual(targets(r, [{ type: "exception", summary: "Nope: never thrown" }, { type: "something_new", summary: "x" }]), [null, null]);
    const noCall = { ...r, outbound: [] };
    assert.deepEqual(targets(noCall, problems), [null]);
  });

  test("an exception with no span in the trace still points at itself, for the Exceptions section to show (REWYND-022)", () => {
    const { r, problems } = seed("checkout-500");
    const e = r.exceptions![0]!;
    const lost = { ...r, exceptions: [{ ...e, span_id: "f".repeat(16) }] };
    assert.deepEqual(targets(lost, problems), [{ kind: "exception", exceptionId: e.id, spanId: null }]);
  });

  test("slow_request with no root span falls back to the first span; an empty trace has no root", () => {
    const { r } = seed("orders-update");
    assert.equal(rootIndex(build(r)), 0);
    assert.equal(rootIndex(build({ spans: [] })), -1);
  });
});

describe("the summaries are diag.go's, byte for byte", () => {
  test("oneLine joins Go's whitespace runs and cuts at 120 bytes, a cut character becoming one U+FFFD per byte left", () => {
    assert.equal(oneLine("  a\n\tb \u0085 c\u00a0d  "), "a b c d");
    assert.equal(oneLine("x\ufeffy"), "x\ufeffy", "U+FEFF is not Go whitespace");
    const ascii = "a".repeat(130);
    assert.equal(oneLine(ascii), `${"a".repeat(120)}...`);
    const cut = `${"a".repeat(119)}é and more`; // é is 2 bytes: byte 120 is its first
    assert.equal(oneLine(cut), `${"a".repeat(119)}\ufffd...`);
    const three = `${"a".repeat(118)}€ tail`; // € is 3 bytes: bytes 119 and 120 are its first two
    assert.equal(oneLine(three), `${"a".repeat(118)}\ufffd\ufffd...`);
    assert.equal(oneLine(`${"a".repeat(117)}€`), `${"a".repeat(117)}€`, "exactly 120 bytes is not cut");
  });

  test("exception and outbound summaries", () => {
    assert.equal(exceptionSummary({ type: "TypeError", message: "x\n  y" }), "TypeError: x y");
    assert.equal(exceptionSummary({ message: "bare" }), "bare");
    assert.equal(outboundSummary({ url: "http://a/b", status_code: 503 }), "GET http://a/b -> 503");
    assert.equal(outboundSummary({ method: "POST", url: "http://a/b" }), "POST http://a/b");
  });
});

describe("AC-3: a detection lists every field it carries", () => {
  test("summary, suggestion, then every evidence key sorted, each as text; any type the same way", () => {
    const { r } = seed("users-nplus1");
    const d = r.detections![0]!;
    assert.deepEqual(detectionFields(d), [
      ["summary", d.summary],
      ["suggestion", d.suggestion!],
      ["count", "50"],
      ["statement_normalized", "SELECT id, title FROM posts WHERE user_id = ?"],
      ["total_ms", "800"],
    ]);
    assert.deepEqual(detectionFields({ type: "future", severity: "info", title: "t", summary: "s", evidence: { z: [1, "2"], a: { b: null } } }), [
      ["summary", "s"],
      ["a", '{"b":null}'],
      ["z", '[1,"2"]'],
    ]);
  });
});

// REWYND-023 AC-4 (REQ-053): what the agent menu copies for one request. Every command, the prompt
// and the link, for an HTTP request and for a job; and a short id that two recorded ids share,
// lengthened two hex characters at a time against the ids the page holds, in every text at once.

import assert from "node:assert/strict";
import { describe, test } from "node:test";
import type { ModelRequest } from "../../src/api/types.ts";
import { dashboardBase, promptPreview, summary, texts, uniqueShort } from "../../src/logic/agentText.ts";

const ORDERS = "6928a80f1c2b4e0d9a7f3b5c8e1d2a4f";
const JOB = "c41e09aa7b3d4f2e8a1c5d6e7f809a1b";
const ADDRESS = "http://127.0.0.1:4319/";

function req(over: Partial<ModelRequest> = {}): ModelRequest {
  return {
    id: ORDERS,
    schema_version: 1,
    trace_id: ORDERS,
    service: "api",
    kind: "http",
    method: "POST",
    path: "/api/orders",
    status_code: 500,
    started_at: 1_761_600_000_123 * 1e6,
    ended_at: 1_761_600_000_218 * 1e6,
    duration_ms: 95,
    error: true,
    counts: { queries: 2, outbound: 0, logs: 3, exceptions: 1 },
    ...over,
  };
}

describe("an HTTP request", () => {
  const r = req();
  const t = texts({ short_id: "6928a80f", request: r }, summary(r), ADDRESS, [ORDERS, JOB]);

  test("the summary is METHOD path → status", () => {
    assert.equal(summary(r), "POST /api/orders → 500");
  });

  test("the ids: the server's short id when no held id shares it, and the full trace id", () => {
    assert.equal(t.short, "6928a80f");
    assert.equal(t.full, ORDERS);
  });

  test("the three commands, runnable as copied", () => {
    assert.equal(t.show, "rewynd show 6928a80f --json");
    assert.equal(t.diagnose, "rewynd diagnose 6928a80f --json");
    assert.equal(t.export, "rewynd export 6928a80f -o rewynd-6928a80f.html");
  });

  test("the link is the core's reported address + requests/<short id>, as MCP's dashboard_url", () => {
    assert.equal(t.link, "http://127.0.0.1:4319/requests/6928a80f");
    const other = texts({ short_id: "6928a80f", request: r }, summary(r), "http://127.0.0.1:5999/", []);
    assert.equal(other.link, "http://127.0.0.1:5999/requests/6928a80f");
    assert.equal(dashboardBase("http://[::1]:4319"), "http://[::1]:4319/");
  });

  test("the prompt, exactly as REQ-053 criterion 3 words it", () => {
    assert.equal(
      t.prompt,
      'Use rewynd to debug request 6928a80f (POST /api/orders → 500). Call the rewynd MCP tool diagnose with id "6928a80f", then get_request for the full trace.',
    );
  });

  test("the toast previews the prompt's first 64 characters", () => {
    assert.equal(promptPreview(t.prompt), "For your agent: Use rewynd to debug request 6928a80f (POST /api/orders → 500). C…");
    assert.equal(Array.from(promptPreview(t.prompt).slice("For your agent: ".length, -1)).length, 64);
    assert.equal(promptPreview("short"), "For your agent: short");
  });

  test("a request with no status code says —", () => {
    assert.equal(summary(req({ status_code: 0, error: false })), "POST /api/orders → —");
  });
});

describe("a job", () => {
  test("names JOB, its operation and label, and ok or fail", () => {
    const failed = req({ id: JOB, trace_id: JOB, kind: "job", method: "process", path: "email.send", status_code: 0, error: true });
    assert.equal(summary(failed), "JOB process email.send → fail");
    assert.equal(summary({ ...failed, error: false }), "JOB process email.send → ok");
    const t = texts({ short_id: "c41e09aa", request: failed }, summary(failed), ADDRESS, [JOB]);
    assert.equal(
      t.prompt,
      'Use rewynd to debug request c41e09aa (JOB process email.send → fail). Call the rewynd MCP tool diagnose with id "c41e09aa", then get_request for the full trace.',
    );
    assert.equal(t.show, "rewynd show c41e09aa --json");
    assert.equal(t.link, "http://127.0.0.1:4319/requests/c41e09aa");
  });
});

describe("an ambiguous short id (REQ-053 criterion 4)", () => {
  // Recorded after the server answered: two more ids that start with the same 8 and 10 characters.
  const sibling10 = "6928a80f1cffffffffffffffffffffff";
  const sibling8 = "6928a80f00000000000000000000000a";

  test("is lengthened two hex characters at a time until no held id shares it", () => {
    assert.equal(uniqueShort("6928a80f", ORDERS, [ORDERS, sibling8]), "6928a80f1c");
    assert.equal(uniqueShort("6928a80f", ORDERS, [ORDERS, sibling8, sibling10]), "6928a80f1c2b");
    // Its own id never counts against it.
    assert.equal(uniqueShort("6928a80f", ORDERS, [ORDERS]), "6928a80f");
  });

  test("in every text at once", () => {
    const r = req();
    const t = texts({ short_id: "6928a80f", request: r }, summary(r), ADDRESS, [sibling10, ORDERS, sibling8, JOB]);
    const s = "6928a80f1c2b";
    assert.deepEqual(t, {
      short: s,
      full: ORDERS,
      show: `rewynd show ${s} --json`,
      diagnose: `rewynd diagnose ${s} --json`,
      export: `rewynd export ${s} -o rewynd-${s}.html`,
      link: `http://127.0.0.1:4319/requests/${s}`,
      prompt: `Use rewynd to debug request ${s} (POST /api/orders → 500). Call the rewynd MCP tool diagnose with id "${s}", then get_request for the full trace.`,
    });
  });

  test("is never shortened, and stops at the whole id", () => {
    assert.equal(uniqueShort("6928a80f1c", ORDERS, [ORDERS]), "6928a80f1c");
    assert.equal(uniqueShort("6928a80f", ORDERS, [ORDERS.slice(0, 31) + "0"]), ORDERS);
    // An odd length (the server's shortest unique prefix can be 9) grows by two as well.
    assert.equal(uniqueShort("6928a80f1", ORDERS, [ORDERS, "6928a80f1c0000000000000000000000"]), "6928a80f1c2");
  });

  test("a short id that is not a prefix of its id is replaced by the id's own prefix", () => {
    assert.equal(uniqueShort("deadbeef", ORDERS, []), "6928a80f");
  });
});

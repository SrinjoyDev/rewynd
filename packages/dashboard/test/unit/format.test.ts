// What a row says (AC-5, REQ-011) against the CLI's own rules: durations as cli.go dur() prints them
// (the expected strings were printed by Go 1.26's fmt, exact halves included), flags as flags(),
// status colours as export.go statusClass, the relative start time, and the row's accessible name.

import assert from "node:assert/strict";
import { describe, test } from "node:test";
import type { ModelRequest } from "../../src/api/types.ts";
import {
  ago,
  arrivalSummary,
  dur,
  fixed,
  flags,
  localTime,
  miniWidth,
  routeNote,
  rowEdge,
  rowLabel,
  statusText,
  statusTone,
  tickHeight,
} from "../../src/logic/format.ts";

function req(over: Partial<ModelRequest> = {}): ModelRequest {
  return {
    id: "6928a80f1c2b4e0d9a7f3b5c8e1d2a4f",
    schema_version: 1,
    trace_id: "6928a80f1c2b4e0d9a7f3b5c8e1d2a4f",
    service: "api",
    kind: "http",
    method: "GET",
    path: "/api/users/42",
    route: "/api/users/:id",
    status_code: 200,
    started_at: 1_761_600_000_123 * 1e6,
    ended_at: 1_761_600_000_220 * 1e6,
    duration_ms: 97,
    error: false,
    counts: { queries: 0, outbound: 0, logs: 0, exceptions: 0 },
    ...over,
  };
}

const nPlusOne = [{ type: "n_plus_one", severity: "high", title: "N+1 query", summary: "" }];

describe("durations, as rewynd ls prints them", () => {
  // fmt.Sprintf("%.0fms") below 1000 ms, "%.2fs" from 1000 ms; printed by Go for each input.
  const golden: [number, string][] = [
    [0, "0ms"],
    [0.4, "0ms"],
    [0.5, "0ms"],
    [1.5, "2ms"],
    [2.5, "2ms"],
    [3.5, "4ms"],
    [14.5, "14ms"],
    [15, "15ms"],
    [96.5, "96ms"],
    [97.49, "97ms"],
    [999.4, "999ms"],
    [999.5, "1000ms"],
    [999.6, "1000ms"],
    [1000, "1.00s"],
    [1005, "1.00s"],
    [1015, "1.01s"],
    [1125, "1.12s"],
    [1135, "1.14s"],
    [1240, "1.24s"],
    [1245, "1.25s"],
    [1999.99, "2.00s"],
    [12345.678, "12.35s"],
    [0.000001, "0ms"],
    [59999.5, "60.00s"],
  ];
  for (const [ms, want] of golden) {
    test(`AC-5: ${ms} ms reads ${want}`, () => assert.equal(dur(ms), want));
  }

  test("an exact half rounds to even, as Go's fmt does; everything else is correctly rounded", () => {
    assert.equal(fixed(0.125, 2), "0.12");
    assert.equal(fixed(0.375, 2), "0.38");
    assert.equal(fixed(2.5, 0), "2");
    assert.equal(fixed(3.5, 0), "4");
    assert.equal(fixed(1.005, 2), "1.00", "1.005 is a little under 1.005 as a double");
  });
});

describe("flags, as the CLI's flags() names them", () => {
  test("AC-5: error when error is set or the status is 500 or above", () => {
    assert.deepEqual(flags(req({ status_code: 500 })), ["error"]);
    assert.deepEqual(flags(req({ status_code: 200, error: true })), ["error"]);
    assert.deepEqual(flags(req({ kind: "job", status_code: 0, error: true })), ["error"]);
    assert.deepEqual(flags(req({ status_code: 499 })), []);
  });

  test("AC-5: N+1 when the row carries an n_plus_one detection, once", () => {
    assert.deepEqual(flags(req({ detections: nPlusOne })), ["N+1"]);
    assert.deepEqual(flags(req({ detections: [...nPlusOne, ...nPlusOne] })), ["N+1"]);
    assert.deepEqual(flags(req({ detections: [{ type: "slow_query", severity: "warn", title: "", summary: "" }] })), []);
  });

  test("AC-5: slow from 1,000 ms (slow_request), not the 500 ms filter", () => {
    assert.deepEqual(flags(req({ duration_ms: 999.9 })), []);
    assert.deepEqual(flags(req({ duration_ms: 1000 })), ["slow"]);
  });

  test("AC-5: in the CLI's order, error, N+1, slow; a job's JOB badge replaces the CLI's job word", () => {
    assert.deepEqual(flags(req({ kind: "job", error: true, detections: nPlusOne, duration_ms: 2400 })), ["error", "N+1", "slow"]);
  });
});

describe("status, in the export's colours and always as text", () => {
  test("AC-5: a status code, or ok/fail for a job", () => {
    assert.equal(statusText(req({ status_code: 201 })), "201");
    assert.equal(statusText(req({ kind: "job", status_code: 0 })), "ok");
    assert.equal(statusText(req({ kind: "job", status_code: 0, error: true })), "fail");
    assert.equal(statusText(req({ status_code: 0 })), "—", "an HTTP request with no status yet");
  });

  test("AC-5: green for 2xx and job ok, yellow for 4xx, red for 5xx and job fail, neutral otherwise (export.go)", () => {
    assert.equal(statusTone(req({ status_code: 204 })), "s-ok");
    assert.equal(statusTone(req({ status_code: 302 })), "s-ok", "the export colours 3xx as it does 2xx");
    assert.equal(statusTone(req({ status_code: 404 })), "s-warn");
    assert.equal(statusTone(req({ status_code: 502 })), "s-err");
    assert.equal(statusTone(req({ status_code: 101 })), "s-na");
    assert.equal(statusTone(req({ kind: "job", status_code: 0 })), "s-ok");
    assert.equal(statusTone(req({ kind: "job", status_code: 0, error: true })), "s-err");
  });

  test("the row's edge follows the export, except that an ok job is mauve", () => {
    assert.equal(rowEdge(req({ kind: "job", status_code: 0 })), "s-job");
    assert.equal(rowEdge(req({ kind: "job", status_code: 0, error: true })), "s-err");
    assert.equal(rowEdge(req({ status_code: 404 })), "s-warn");
  });
});

describe("start times", () => {
  test("AC-5: the relative start reads 14s ago, 3m ago, 1h 2m ago, and never goes negative", () => {
    const now = 1_000_000_000;
    assert.equal(ago(now, now), "0s ago");
    assert.equal(ago(now, now + 1500), "0s ago", "a start a little in the future (clock skew)");
    assert.equal(ago(now, now - 14_999), "14s ago");
    assert.equal(ago(now, now - 59_999), "59s ago");
    assert.equal(ago(now, now - 60_000), "1m ago");
    assert.equal(ago(now, now - 3 * 60_000 - 5000), "3m ago");
    assert.equal(ago(now, now - 62 * 60_000), "1h 2m ago");
    assert.equal(ago(now, now - 26 * 3_600_000), "1d 2h ago");
  });

  test("AC-5: the absolute local time has milliseconds", () => {
    const at = new Date(2026, 9, 29, 9, 4, 5, 7).getTime();
    assert.equal(localTime(at), "2026-10-29 09:04:05.007");
  });

  test("AC-5: the route is offered when it differs from the path", () => {
    assert.equal(routeNote(req()), "route /api/users/:id");
    assert.equal(routeNote(req({ path: "/api/users", route: "/api/users" })), "");
    assert.equal(routeNote(req({ route: undefined })), "");
  });
});

describe("the duration scale", () => {
  test("the row's bar is log10(dur+1)/log10(1241) wide, at least 4%, at most 100%", () => {
    assert.equal(miniWidth(0), 4);
    assert.ok(Math.abs(miniWidth(1240) - 100) < 1e-9);
    assert.equal(miniWidth(60_000), 100);
    assert.ok(Math.abs(miniWidth(97) - (100 * Math.log10(98)) / Math.log10(1241)) < 1e-9);
  });

  test("a tape tick is 4 + 22 on the same scale: 4 px to 26 px", () => {
    assert.equal(tickHeight(0), 4);
    assert.ok(Math.abs(tickHeight(1240) - 26) < 1e-9);
    assert.equal(tickHeight(1e7), 26);
  });
});

describe("what a screen reader hears", () => {
  test("AC-5: a row's name: method, path, status, duration, service, flags, start", () => {
    assert.equal(rowLabel(req(), "14s ago"), "GET /api/users/42, 200, 97ms, api, 14s ago");
    const job = req({ kind: "job", method: "process", path: "email.send", status_code: 0, error: true, duration_ms: 1240, service: "worker" });
    assert.equal(rowLabel(job, "3m ago"), "Job process email.send, fail, 1.24s, worker, flagged error slow, 3m ago");
  });

  test("new arrivals are summarised: 4 new requests, 1 error", () => {
    assert.equal(arrivalSummary(4, 1), "4 new requests, 1 error");
    assert.equal(arrivalSummary(1, 0), "1 new request");
    assert.equal(arrivalSummary(12, 3), "12 new requests, 3 errors");
  });
});

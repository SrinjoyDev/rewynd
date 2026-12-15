// The offline retry schedule (REWYND-020 AC-5): 1, 2, 4, 8, then 10 s forever, and the banner's
// countdown that reads it.

import assert from "node:assert/strict";
import { test } from "node:test";
import { BACKOFF_FIRST_MS, BACKOFF_MAX_MS, backoffDelay, retryLabel } from "../../src/logic/backoff.ts";

test("AC-5: the retries wait 1, 2, 4 and 8 s, then 10 s forever", () => {
  assert.deepEqual(
    Array.from({ length: 8 }, (_, i) => backoffDelay(i)),
    [1000, 2000, 4000, 8000, 10_000, 10_000, 10_000, 10_000],
  );
  assert.equal(backoffDelay(1_000_000), BACKOFF_MAX_MS, "a tab left open for days still waits 10 s, never longer");
  assert.equal(backoffDelay(Number.MAX_SAFE_INTEGER), BACKOFF_MAX_MS);
});

test("AC-5: a retry number that is not a positive count is the first step", () => {
  for (const n of [0, -1, Number.NaN]) assert.equal(backoffDelay(n), BACKOFF_FIRST_MS, String(n));
});

test("AC-5: the banner counts down the whole seconds left and names the step's wait", () => {
  const retry = { at: 10_000, delay: 8000 };
  assert.equal(retryLabel(retry, 6000), "Retrying in 4s · backoff 8s");
  assert.equal(retryLabel(retry, 6001), "Retrying in 4s · backoff 8s", "a part second counts as a whole one");
  assert.equal(retryLabel(retry, 9999), "Retrying in 1s · backoff 8s");
  assert.equal(retryLabel({ at: 1000, delay: 1000 }, 0), "Retrying in 1s · backoff 1s");
  assert.equal(retryLabel({ at: 20_000, delay: 10_000 }, 10_000), "Retrying in 10s · backoff 10s");
});

test("AC-5: a retry in flight, or one that is due, reads Retrying now…", () => {
  assert.equal(retryLabel(null, 0), "Retrying now…");
  assert.equal(retryLabel({ at: 5000, delay: 4000 }, 5000), "Retrying now…");
  assert.equal(retryLabel({ at: 5000, delay: 4000 }, 7000), "Retrying now…");
});

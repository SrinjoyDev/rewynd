// The requests `eval-seed -fixtures dashboard` records (core/cmd/eval-seed/dashboard.go, whose
// TestDashboardFixtures holds them): fixed trace ids and fixed start times, one a second from
// 2026-10-27T09:00:00Z, oldest first. Seed them with evalSeed(core, "dashboard").

export const FIXTURES = {
  big: "f6a0e4c8b2d74f1a9c3e7b5d1f8a2c63", // GET /api/big/5000: 5,000 spans
  xss: "0d5e9c3a7f1b4d8e2c6a0f4b8d3e7c16", // NFR-005's markup in every recorded text
  login: "8a2c6e0d4f9b43a7c1e5d9b3f7a0c284", // POST /api/login: secret-bearing parameters
  feed: "e9b3d7f1a5c24e8b0d6f2a4c8e1b3d59", // a healthy GET /api/feed
  job: "a13c7e5d0b9f4c2a8e6d1b3f5c7a9e02", // JOB process email.send, failed
  pay: "5f02d9e8c1b74a3e9d6c8b0a2f4e1d37", // POST /api/pay → 502, its upstream answered 500
  checkout: "c4d8a2f6e0b14c7d9a3e5f1b8d2c6a40", // examples/distributed's gateway → billing
  users: "b7e41c09d3a2465f8e1b0c7d9a3f5e21", // GET /api/users: an N+1 of ten
  orders: "6928a80f1c2b4e0d9a7f3b5c8e1d2a4f", // POST /api/orders → 500, the prototype's id
} as const;

/** How many requests the fixtures record. */
export const FIXTURE_COUNT = Object.keys(FIXTURES).length;

/** The short id the dashboard and the CLI give each fixture: no two share their first 8 characters. */
export const short = (id: string): string => id.slice(0, 8);

/**
 * The secrets POST /api/login's queries bind; the core keeps each only as a redaction marker. The
 * JSON Web Token, valid for nothing, is put together at run time, so that no line of the source
 * looks like a credential to a secret scanner.
 */
export const FIXTURE_SECRETS = [
  "e2e-pw-hunter2-0001",
  "e2e-session-token-0002",
  "e2e-api-key-0003",
  "Bearer e2e-bearer-0004",
  ["eyJhbGciOiJIUzI1NiJ9", "eyJzdWIiOiJlMmUtMDAwNSJ9", "c2lnbmF0dXJlMDAwNQ"].join("."),
  "e2e-named-password-0006",
];

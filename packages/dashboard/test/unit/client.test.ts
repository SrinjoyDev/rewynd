// The API client sends the mutation token only as a header on POST and DELETE: never in a URL,
// never into localStorage or sessionStorage, never on a GET, never off the dashboard's origin
// (AC-7, threat T14). Errors arrive typed: Problem Details decode into an ApiError.

import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, test } from "node:test";
import { ApiError, del, get, getIfChanged, getRaw, loadMeta, post, reasonOf, setToken, TOKEN_HEADER } from "../../src/api/client.ts";
import { decodeHead, problemSlug, type Head } from "../../src/api/types.ts";

const TOKEN = "c0ffee42".repeat(8); // 64 hex characters, as the core issues

const META = {
  api_version: 1,
  product: "rewynd",
  version: "0.3.0-test",
  build_id: "0.3.0-test+0123456789ab",
  schema_version: 2,
  db_path: "/home/dev/.config/rewynd/rewynd.sqlite",
  capacity: 1000,
  ui_url: "http://127.0.0.1:4319/",
  otlp: { http: "127.0.0.1:4318", grpc: "127.0.0.1:4317" },
  token: TOKEN,
};

const HEAD: Head = {
  api_version: 1,
  build_id: META.build_id,
  db_id: "a1b2c3d4e5f60718",
  ingest_seq: 7,
  clear_epoch: 0,
  count: 3,
  capacity: 1000,
  oldest_started_at: 1761600000000000000,
  newest_started_at: 1761600001000000000,
  cursor: "rc1.a1b2c3d4e5f60718.7",
};

type Call = { url: string; init: RequestInit };
type Answer = Response | Error;

let calls: Call[];
let answers: Answer[];
let storageWrites: string[];
const realFetch = globalThis.fetch;

// A Web Storage that records every write, installed as both localStorage and sessionStorage.
function recordingStorage(name: string): Storage {
  const items = new Map<string, string>();
  return {
    get length() {
      return items.size;
    },
    key: (i: number) => [...items.keys()][i] ?? null,
    getItem: (k: string) => items.get(k) ?? null,
    setItem: (k: string, v: string) => {
      storageWrites.push(`${name}.setItem(${k}, ${v})`);
      items.set(k, String(v));
    },
    removeItem: (k: string) => {
      storageWrites.push(`${name}.removeItem(${k})`);
      items.delete(k);
    },
    clear: () => {
      storageWrites.push(`${name}.clear()`);
      items.clear();
    },
  };
}

const json = (status: number, body: unknown, type = "application/json") =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": type } });

beforeEach(() => {
  calls = [];
  answers = [];
  storageWrites = [];
  setToken(null);
  globalThis.fetch = (async (input: RequestInfo | URL, init: RequestInit = {}) => {
    calls.push({ url: String(input), init });
    const next = answers.shift();
    if (next === undefined) throw new Error("the test gave no answer for this call");
    if (next instanceof Error) throw next;
    return next;
  }) as typeof fetch;
  for (const name of ["localStorage", "sessionStorage"] as const) {
    Object.defineProperty(globalThis, name, { value: recordingStorage(name), configurable: true, writable: true });
  }
});

afterEach(() => {
  globalThis.fetch = realFetch;
  for (const name of ["localStorage", "sessionStorage"] as const) delete (globalThis as Record<string, unknown>)[name];
  setToken(null);
});

const header = (c: Call, name: string) => new Headers(c.init.headers).get(name);

describe("the mutation token", () => {
  test("loadMeta keeps the token in memory and writes nothing to Web Storage", async () => {
    answers.push(json(200, META));
    const meta = await loadMeta();
    assert.equal(meta.token, TOKEN);
    assert.deepEqual(storageWrites, []);
    assert.equal(globalThis.localStorage.length, 0);
    assert.equal(globalThis.sessionStorage.length, 0);
  });

  test("GET never carries the token; POST and DELETE carry it only as X-Rewynd-Token", async () => {
    answers.push(json(200, META), json(200, HEAD), json(200, HEAD), new Response(null, { status: 204 }));
    await loadMeta();
    await get("/api/v1/head", decodeHead);
    await post("/api/v1/clear", {}, decodeHead);
    await del("/api/v1/baselines/before");

    const [metaCall, headCall, postCall, delCall] = calls as [Call, Call, Call, Call];
    for (const c of [metaCall, headCall]) {
      assert.equal(c.init.method, "GET");
      assert.equal(header(c, TOKEN_HEADER), null, `${c.url} must not carry the token`);
      assert.equal(c.init.body, undefined);
    }
    assert.equal(postCall.init.method, "POST");
    assert.equal(header(postCall, TOKEN_HEADER), TOKEN);
    assert.equal(header(postCall, "Content-Type"), "application/json");
    assert.equal(postCall.init.body, "{}");
    assert.equal(delCall.init.method, "DELETE");
    assert.equal(header(delCall, TOKEN_HEADER), TOKEN);
  });

  test("the token is never in a URL, a body or Web Storage, whatever the call", async () => {
    answers.push(json(200, META), json(200, HEAD), json(200, HEAD), json(200, HEAD), new Response(null, { status: 204 }));
    await loadMeta();
    await get("/api/v1/head?changed_since=3&q=token", decodeHead);
    await post("/api/v1/baselines", { name: "before", services: ["billing"] }, decodeHead);
    await post("/api/v1/clear", undefined, decodeHead);
    await del("/api/v1/baselines/before");

    assert.equal(calls.length, 5);
    for (const c of calls) {
      assert.ok(!c.url.includes(TOKEN), `token in URL ${c.url}`);
      assert.ok(c.url.startsWith("/api/v1/"), `${c.url} is not a same-origin API path`);
      assert.ok(!String(c.init.body ?? "").includes(TOKEN), `token in the body of ${c.url}`);
      assert.equal(c.init.credentials, "same-origin");
      assert.equal(c.init.redirect, "error", "a redirect must not carry the token elsewhere");
      assert.equal(c.init.cache, "no-store");
    }
    assert.deepEqual(storageWrites, []);
  });

  test("a mutation before meta has loaded is refused without a request", async () => {
    await assert.rejects(post("/api/v1/clear", {}, decodeHead), (err: unknown) => err instanceof ApiError && err.kind === "network");
    await assert.rejects(del("/api/v1/baselines/x"), ApiError);
    assert.equal(calls.length, 0);
  });

  test("a path off the dashboard API is refused before any request, so the token cannot leave the origin", async () => {
    setToken(TOKEN);
    for (const path of [
      "https://attacker.example/api/v1/clear",
      "//attacker.example/api/v1/clear",
      "/api/v1//attacker.example/clear",
      "/api/v1/\\attacker.example",
      "api/v1/clear",
      "/assets/app.js",
      "/api/v2/clear",
      "",
    ]) {
      await assert.rejects(post(path, {}, decodeHead), ApiError, `post ${JSON.stringify(path)}`);
      await assert.rejects(get(path, decodeHead), ApiError, `get ${JSON.stringify(path)}`);
    }
    assert.equal(calls.length, 0);
  });
});

describe("errors", () => {
  test("Problem Details decode into a typed ApiError", async () => {
    answers.push(
      json(
        503,
        {
          api_version: 1,
          type: "urn:rewynd:problem:store-unavailable",
          title: "Store unavailable",
          status: 503,
          detail: "sql: database is closed",
          db_path: "/home/dev/.config/rewynd/rewynd.sqlite",
        },
        "application/problem+json",
      ),
    );
    const err = await get("/api/v1/head", decodeHead).then(
      () => assert.fail("expected an error"),
      (e: unknown) => e,
    );
    assert.ok(err instanceof ApiError);
    assert.equal(err.kind, "http");
    assert.equal(err.status, 503);
    assert.equal(err.message, "sql: database is closed");
    assert.ok(err.problem);
    assert.equal(problemSlug(err.problem), "store-unavailable");
    assert.equal(err.problem.db_path, "/home/dev/.config/rewynd/rewynd.sqlite");
  });

  test("an ambiguous id carries its candidates", async () => {
    const candidates = [
      { short_id: "6928a80f", method: "POST", path: "/api/orders", status_code: 500, started_at: 1761600000123456789 },
      { short_id: "6928a80e", method: "GET", path: "/api/feed", status_code: 200, started_at: 1761600000223456789 },
    ];
    answers.push(
      json(409, { api_version: 1, type: "urn:rewynd:problem:ambiguous-id", title: "Ambiguous id", status: 409, detail: "2 requests share 6928a8", candidates }, "application/problem+json; charset=utf-8"),
    );
    await assert.rejects(get("/api/v1/requests/6928a8", decodeHead), (err: unknown) => {
      assert.ok(err instanceof ApiError && err.problem);
      assert.equal(problemSlug(err.problem), "ambiguous-id");
      assert.equal(err.problem.candidates?.length, 2);
      assert.equal(err.problem.candidates?.[0]?.short_id, "6928a80f");
      return true;
    });
  });

  test("an error answer that is not a Problem keeps its status", async () => {
    answers.push(new Response("boom", { status: 500, headers: { "Content-Type": "text/plain" } }));
    answers.push(json(403, { not: "a problem" }, "application/problem+json"));
    for (const status of [500, 403]) {
      await assert.rejects(get("/api/v1/head", decodeHead), (err: unknown) => err instanceof ApiError && err.kind === "http" && err.status === status && err.problem === null);
    }
  });

  test("an answer that does not fit the contract is a decode error, not a raw TypeError", async () => {
    answers.push(json(200, { api_version: 1, build_id: "x" }));
    answers.push(new Response("<html>", { status: 200, headers: { "Content-Type": "text/html" } }));
    answers.push(json(200, { ...HEAD, api_version: 2 }));
    for (let i = 0; i < 3; i++) {
      await assert.rejects(get("/api/v1/head", decodeHead), (err: unknown) => err instanceof ApiError && err.kind === "decode");
    }
  });

  test("a failed connection is a network error", async () => {
    answers.push(new TypeError("fetch failed"));
    await assert.rejects(get("/api/v1/head", decodeHead), (err: unknown) => err instanceof ApiError && err.kind === "network" && err.status === null);
  });

  test("DELETE answered 204 resolves with nothing", async () => {
    setToken(TOKEN);
    answers.push(new Response(null, { status: 204 }));
    assert.equal(await del("/api/v1/baselines/before"), undefined);
  });
});

describe("REWYND-021: the detail's conditional GET", () => {
  test("getIfChanged sends If-None-Match only when the page holds a version, reports a 304 as not modified, and a 200 with its ETag", async () => {
    const withTag = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json", ETag: '"u8"' } });
    answers.push(withTag(HEAD), new Response(null, { status: 304, headers: { ETag: '"u8"' } }), withTag(HEAD));
    assert.deepEqual(await getIfChanged("/api/v1/requests/abcd1234", decodeHead, null), { notModified: false, value: HEAD, etag: '"u8"' });
    assert.deepEqual(await getIfChanged("/api/v1/requests/abcd1234", decodeHead, '"u8"'), { notModified: true });
    assert.deepEqual(await getIfChanged("/api/v1/requests/abcd1234", decodeHead, '"u7"'), { notModified: false, value: HEAD, etag: '"u8"' });
    assert.deepEqual(
      calls.map((c) => header(c, "If-None-Match")),
      [null, '"u8"', '"u7"'],
    );
    for (const c of calls) assert.equal(c.init.cache, "no-store");
  });

  test("a 304 to a plain GET, which asked for no version, is still an error; a 404 is a typed ApiError", async () => {
    answers.push(new Response(null, { status: 304 }));
    await assert.rejects(get("/api/v1/head", decodeHead), (err: unknown) => err instanceof ApiError && err.status === 304);
    answers.push(json(404, { type: "urn:rewynd:problem:not-found", title: "Not found", status: 404, detail: "No request has that id." }, "application/problem+json"));
    await assert.rejects(getIfChanged("/api/v1/requests/abcd1234", decodeHead, '"u1"'), (err: unknown) => err instanceof ApiError && err.status === 404);
  });
});

describe("REWYND-023: getRaw, the bytes the core sent", () => {
  test("answers the body exactly as sent, never decoded, and carries no token", async () => {
    setToken(TOKEN);
    // Two-space indent, a number past 2^53 and an escaped "<": JSON.parse and JSON.stringify would change all three.
    const cli = '{\n  "schema_version": 1,\n  "started_at": 1761600000123456789,\n  "path": "\\u003cx\\u003e"\n}\n';
    answers.push(new Response(cli, { status: 200, headers: { "Content-Type": "application/json" } }));
    const res = await getRaw("/api/v1/requests/6928a80f?format=cli");
    assert.equal(await res.text(), cli);
    assert.equal(calls[0]!.init.method, "GET");
    assert.equal(header(calls[0]!, TOKEN_HEADER), null);
    assert.equal(calls[0]!.init.cache, "no-store");
    assert.equal(calls[0]!.init.credentials, "same-origin");
  });

  test("a refusal is a typed ApiError with its Problem; a failed connection is a network error", async () => {
    answers.push(json(404, { type: "urn:rewynd:problem:not-found", title: "Not found", status: 404, detail: "no request matches id 6928a80f" }, "application/problem+json"));
    await assert.rejects(getRaw("/api/v1/requests/6928a80f/export"), (err: unknown) => {
      assert.ok(err instanceof ApiError && err.problem);
      assert.equal(err.status, 404);
      assert.equal(err.message, "no request matches id 6928a80f");
      return true;
    });
    answers.push(new TypeError("fetch failed"));
    await assert.rejects(getRaw("/api/v1/requests/6928a80f/export"), (err: unknown) => err instanceof ApiError && err.kind === "network");
  });

  test("a path off the dashboard API is refused before any request", async () => {
    for (const path of ["https://attacker.example/api/v1/x", "//attacker.example/api/v1/x", "/api/v1//x", "/assets/app.js"]) {
      await assert.rejects(getRaw(path), (err: unknown) => err instanceof ApiError && err.kind === "network");
    }
    assert.equal(calls.length, 0);
  });
});

test("REWYND-023: reasonOf words a failed call: the core's one-line reason without a full stop, else that the core did not answer", () => {
  assert.equal(reasonOf(new ApiError("http", "a state-changing request needs the dashboard's origin and token", 403)), "a state-changing request needs the dashboard's origin and token");
  assert.equal(reasonOf(new ApiError("http", "no request 0000dead in the buffer. ", 404)), "no request 0000dead in the buffer");
  assert.equal(reasonOf(new ApiError("network", "POST /api/v1/clear: Failed to fetch")), "the core did not answer");
  assert.equal(reasonOf(new ApiError("decode", "the answer is not JSON", 200)), "the core did not answer");
  assert.equal(reasonOf(new Error("boom")), "the core did not answer");
});

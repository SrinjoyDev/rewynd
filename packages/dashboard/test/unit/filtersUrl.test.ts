// The list's filters in the address (REWYND-019 AC-4, AC-5; REQ-013, REQ-016, NFR-009): the
// address and the API query round-trip every filter; what the address holds that the server would
// refuse is dropped and named in the address's own words; the threshold and N fields refuse what
// the server refuses, with the exact inline messages; the last service selection is remembered and
// restored less the services the buffer no longer holds.

import assert from "node:assert/strict";
import { describe, test } from "node:test";
import {
  addressSearch,
  apiQuery,
  checkLast,
  checkSlow,
  decodeAddress,
  endpointText,
  isFiltered,
  isText,
  lastMessage,
  listPath,
  namesFilters,
  namesServices,
  nextStatus,
  NO_FILTERS,
  noticeText,
  restoredServices,
  SLOW_MESSAGE,
  servicesLabel,
  type Filters,
} from "../../src/logic/filtersUrl.ts";
import { readServices, saveServices, SERVICES_KEY, type PrefStorage } from "../../src/state/prefs.ts";

const recorded = new Set(["api", "billing", "gateway", "worker", "@rewynd/example-express-postgres", "svc with space&=+#"]);
const ctx = { capacity: 1000, services: recorded };
const decode = (search: string) => decodeAddress(search, ctx);
const filters = (f: Partial<Filters>): Filters => ({ ...NO_FILTERS, ...f });

describe("the address and the API query round-trip the filters", () => {
  const cases: [string, Filters][] = [
    ["nothing", NO_FILTERS],
    [
      "every filter",
      filters({
        status: "5xx",
        error: true,
        slow: 500,
        q: "users",
        services: ["billing", "gateway"],
        kind: "job",
        last: 100,
        method: "GET",
        route: "/api/users/:id",
        entryService: "gateway",
      }),
    ],
    ["3xx and HTTP", filters({ status: "3xx", kind: "http" })],
    ["an 8-character id prefix", filters({ q: "6928a80f" })],
    ["a full 32-character id", filters({ q: "6928a80f1c2b4e0d9a7f3b5c8e1d2a4f" })],
    ["text the query syntax uses", filters({ q: "a b&c=d+e#f%g;h?i/j:k@l'm(n)*o,p é 中", route: "/x?y=1&z" })],
    ["a scoped package as entry service", filters({ method: "GET", route: "/api/users", entryService: "@rewynd/example-express-postgres" })],
    ["a service name that needs escaping", filters({ services: ["svc with space&=+#"] })],
    ["the limits", filters({ slow: 600000, last: 1000, q: "x".repeat(200), route: "/".repeat(512), method: "M".repeat(64) })],
    ["the smallest values", filters({ slow: 1, last: 1, method: "X" })],
  ];
  for (const [name, f] of cases) {
    test(`${name}: decoding the address gives the filters back, with nothing dropped`, () => {
      const search = addressSearch(f);
      assert.deepEqual(decode(search), { filters: f, dropped: [] });
      assert.equal(listPath(f), `/${search}`);
    });
    test(`${name}: the API query carries the same parameters and values`, () => {
      const { query, nothing } = apiQuery(f);
      assert.equal(nothing, false);
      assert.ok(query === "" || query.endsWith("&"), "each parameter is followed by &");
      assert.ok(!/[+;#?/ ]/.test(query.replace(/&$/, "")), "the API query escapes everything but the separators");
      const api = [...new URLSearchParams(query)];
      const address = [...new URLSearchParams(addressSearch(f))];
      assert.deepEqual(api, address);
    });
  }

  test("the address uses the API's own names and values, readably, in the documented order", () => {
    const f = filters({
      status: "5xx",
      error: true,
      slow: 500,
      q: "users",
      services: ["billing", "gateway"],
      kind: "job",
      last: 100,
      method: "GET",
      route: "/api/users/:id",
      entryService: "gateway",
    });
    assert.equal(
      listPath(f),
      "/?status=5xx&error=1&slow=500&q=users&service=billing&service=gateway&kind=job&last=100&method=GET&route=/api/users/:id&entry_service=gateway",
    );
    assert.equal(
      listPath(filters({ method: "GET", route: "/api/users", entryService: "@rewynd/example-express-postgres" })),
      "/?method=GET&route=/api/users&entry_service=@rewynd/example-express-postgres",
    );
    assert.equal(addressSearch(filters({ q: "a b+c" })), "?q=a%20b%2Bc");
    assert.equal(listPath(NO_FILTERS), "/");
  });

  test("services are chosen as a set: sorted by name, each once", () => {
    assert.deepEqual(decode("?service=gateway&service=billing&service=gateway").filters.services, ["billing", "gateway"]);
  });

  test("the address's own spellings the server accepts are read: leading zeros, + for a space, an empty q or route", () => {
    assert.deepEqual(decode("?slow=0500&last=007&q=a+b&route=").filters, filters({ slow: 500, last: 7, q: "a b" }));
    assert.deepEqual(decode("?q=").dropped, []);
  });
});

describe("what the address holds that the server would refuse is dropped and named (AC-5)", () => {
  const dropped: [string, string[], Partial<Filters>?][] = [
    ["?status=6xx&slow=-5", ["status=6xx", "slow=-5"]],
    ["?path=/api&limit=5&changed_since=3&before=1.aa", ["path=/api", "limit=5", "changed_since=3", "before=1.aa"]],
    ["?status=2XX&status=500&kind=HTTP&kind=jobs&error=0&error=true", ["status=2XX", "status=500", "kind=HTTP", "kind=jobs", "error=0", "error=true"]],
    ["?slow=0&slow=600001&slow=1.5&slow=1e3&slow=+5&slow=", ["slow=0", "slow=600001", "slow=1.5", "slow=1e3", "slow= 5", "slow="]],
    ["?last=0&last=1001&last=x&last=-3", ["last=0", "last=1001", "last=x", "last=-3"]],
    ["?method=&method=" + "M".repeat(65), ["method=", `method=${"M".repeat(52)}…`]],
    ["?q=" + "x".repeat(201), [`q=${"x".repeat(57)}…`]],
    ["?q=a%0Ab&route=%01", ["q=a\nb", "route=\u0001"]],
    ["?q=%zz&%E0%A4%A=1&q=%ff", ["q=%zz", "%E0%A4%A=1", "q=%ff"]],
    ["?service=nosuch&service=billing", ["service=nosuch"], { services: ["billing"] }],
    ["?service=Billing&service=", ["service=Billing", "service="]],
    ["?entry_service=nosuch&entry_service=", ["entry_service=nosuch", "entry_service="]],
    ["?status=6xx&status=5xx&status=4xx", ["status=6xx", "status=4xx"], { status: "5xx" }],
    ["?error=1&error=1", ["error=1"], { error: true }],
  ];
  for (const [search, names, kept] of dropped) {
    test(`${search.length > 70 ? `${search.slice(0, 70)}…` : search}`, () => {
      const d = decode(search);
      assert.deepEqual(d.dropped, names);
      assert.deepEqual(d.filters, filters(kept ?? {}));
    });
  }

  test("at most 50 services, as the server takes", () => {
    const many = Array.from({ length: 51 }, (_, i) => `s${String(i).padStart(2, "0")}`);
    const d = decodeAddress(many.map((s) => `service=${s}`).join("&"), { capacity: 1000, services: new Set(many) });
    assert.equal(d.filters.services.length, 50);
    assert.deepEqual(d.dropped, ["service=s50"]);
  });

  test("Last N goes up to this buffer's capacity", () => {
    assert.equal(decodeAddress("?last=50000", { capacity: 50000, services: recorded }).filters.last, 50000);
    assert.deepEqual(decodeAddress("?last=50001", { capacity: 50000, services: recorded }).dropped, ["last=50001"]);
  });

  test("the notice reads one parameter in the singular, more in the plural", () => {
    assert.deepEqual(noticeText(1), { lead: "Ignored 1 filter parameter in the address: ", tail: ". Showing the list without it." });
    assert.deepEqual(noticeText(2), { lead: "Ignored 2 filter parameters in the address: ", tail: ". Showing the list without them." });
  });

  test("an address names filters, and services, only by their parameters", () => {
    assert.equal(namesFilters(""), false);
    assert.equal(namesFilters("?utm_source=x"), false);
    assert.equal(namesFilters("?status=6xx"), true);
    assert.equal(namesServices("?status=5xx"), false);
    assert.equal(namesServices("?entry_service=api"), true);
    assert.equal(namesServices("?service=api"), true);
  });
});

describe("the threshold and N fields refuse what the server refuses (AC-4)", () => {
  test("Slow takes a whole number of ms from 1 to 600000, with the exact inline message otherwise", () => {
    assert.equal(SLOW_MESSAGE, "Slow threshold must be a whole number of ms from 1 to 600000.");
    for (const [text, value] of [["500", 500], ["1", 1], ["600000", 600000], [" 750 ", 750], ["0500", 500]] as const) {
      assert.deepEqual(checkSlow(text), { ok: true, value }, text);
    }
    for (const text of ["", "0", "-5", "600001", "abc", "1.5", "1e3", "+5", "5 0", "５００"]) {
      assert.deepEqual(checkSlow(text), { ok: false, message: SLOW_MESSAGE }, text);
    }
  });

  test("Last N is empty for every match, or a whole number from 1 to the capacity, with the exact inline message otherwise", () => {
    assert.equal(lastMessage(1000), "Last N must be a whole number from 1 to 1000 (the buffer capacity).");
    assert.deepEqual(checkLast("", 1000), { ok: true, value: null });
    assert.deepEqual(checkLast("  ", 1000), { ok: true, value: null });
    assert.deepEqual(checkLast("100", 1000), { ok: true, value: 100 });
    assert.deepEqual(checkLast("1000", 1000), { ok: true, value: 1000 });
    for (const text of ["0", "1001", "-3", "x", "10.5", "1e2"]) {
      assert.deepEqual(checkLast(text, 1000), { ok: false, message: lastMessage(1000) }, text);
    }
    assert.deepEqual(checkLast("1001", 50000), { ok: true, value: 1001 });
  });

  test("text limits count characters and refuse control characters and lone surrogates, as the server's checkText", () => {
    assert.equal(isText("é".repeat(200), 0, 200), true);
    assert.equal(isText("é".repeat(201), 0, 200), false);
    assert.equal(isText("😀".repeat(200), 0, 200), true);
    assert.equal(isText("a\tb", 0, 200), false);
    assert.equal(isText("a\u0085b", 0, 200), false);
    assert.equal(isText("a\ud800b", 0, 200), false);
    assert.equal(isText("", 1, 256), false);
  });
});

describe("a chosen service the buffer no longer holds", () => {
  test("is left out of the query; with none of them left, or the endpoint's service gone, the filters match nothing", () => {
    const present = new Set(["gateway"]);
    assert.deepEqual(apiQuery(filters({ services: ["billing", "gateway"] }), present), { query: "service=gateway&", nothing: false });
    assert.equal(apiQuery(filters({ services: ["billing"] }), present).nothing, true);
    assert.equal(apiQuery(filters({ entryService: "billing" }), present).nothing, true);
    assert.deepEqual(apiQuery(filters({ status: "5xx" }), new Set()), { query: "status=5xx&", nothing: false });
  });
});

describe("the last service selection in this browser (AC-5)", () => {
  function memoryStorage(initial: Record<string, string> = {}) {
    const items = new Map(Object.entries(initial));
    const storage: PrefStorage = {
      getItem: (k) => items.get(k) ?? null,
      setItem: (k, v) => void items.set(k, v),
      removeItem: (k) => void items.delete(k),
    };
    return { storage, items };
  }

  test("is kept under rewynd.services as a JSON array and read back", () => {
    const { storage, items } = memoryStorage();
    assert.deepEqual(readServices(storage), []);
    saveServices(["billing", "gateway"], storage);
    assert.equal(items.get(SERVICES_KEY), '["billing","gateway"]');
    assert.deepEqual(readServices(storage), ["billing", "gateway"]);
    saveServices([], storage);
    assert.deepEqual(readServices(storage), []);
  });

  test("a value that is not a JSON array of names reads as none, and storage that fails is ignored", () => {
    for (const v of ["not json", "{}", '"billing"', "null", "[1,true]"]) {
      assert.deepEqual(readServices(memoryStorage({ [SERVICES_KEY]: v }).storage), [], v);
    }
    assert.deepEqual(readServices(memoryStorage({ [SERVICES_KEY]: '["billing",7]' }).storage), ["billing"]);
    const throwing: PrefStorage = {
      getItem: () => {
        throw new Error("SecurityError");
      },
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
      removeItem: () => undefined,
    };
    assert.deepEqual(readServices(throwing), []);
    assert.doesNotThrow(() => saveServices(["billing"], throwing));
    assert.deepEqual(readServices(null), []);
  });

  test("comes back less the services the buffer no longer holds, silently, and less names the server would refuse", () => {
    assert.deepEqual(restoredServices(["gateway", "gone", "billing", "", "a\nb", "x".repeat(257)], recorded), ["billing", "gateway"]);
    assert.deepEqual(restoredServices(["gone"], recorded), []);
  });
});

describe("what the controls show", () => {
  test("f cycles the status class all → 5xx → 4xx → 2xx → all, and 3xx goes back to all (the TUI's f)", () => {
    assert.equal(nextStatus(null), "5xx");
    assert.equal(nextStatus("5xx"), "4xx");
    assert.equal(nextStatus("4xx"), "2xx");
    assert.equal(nextStatus("2xx"), null);
    assert.equal(nextStatus("3xx"), null);
  });

  test("the endpoint chip names method, route and service, the service only when it has one", () => {
    assert.equal(endpointText(filters({ method: "GET", route: "/api/users", entryService: "@rewynd/example-express-postgres" })), "GET /api/users · @rewynd/example-express-postgres");
    assert.equal(endpointText(filters({ method: "GET", route: "/api/users" })), "GET /api/users");
    assert.equal(endpointText(filters({ entryService: "gateway" })), "gateway");
  });

  test("the services control reads all, or the chosen names", () => {
    assert.equal(servicesLabel([]), "Services: all");
    assert.equal(servicesLabel(["billing", "gateway"]), "Services: billing, gateway");
  });

  test("any filter, the search or an endpoint counts as filtering; nothing does not", () => {
    assert.equal(isFiltered(NO_FILTERS), false);
    for (const f of [{ status: "2xx" }, { error: true }, { slow: 500 }, { q: "x" }, { services: ["api"] }, { kind: "job" }, { last: 5 }, { method: "GET" }, { route: "/x" }, { entryService: "api" }] as Partial<Filters>[]) {
      assert.equal(isFiltered(filters(f)), true, JSON.stringify(f));
    }
  });
});

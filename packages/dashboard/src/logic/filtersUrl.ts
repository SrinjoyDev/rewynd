// The list's filters and the address that holds them (REQ-013, REQ-014, REQ-016, NFR-009;
// Technical Design §5.9 "Filters in the URL" and §6.1). The address uses the list API's own
// parameter names and values, so a dashboard URL is also a valid GET /api/v1/requests query:
//
//   /?status=5xx&error=1&slow=500&q=…&service=billing&service=gateway&kind=job&last=100
//     &method=GET&route=/api/users/:id&entry_service=gateway
//
// Every value is checked with the server's own limits (core/internal/ui/params.go) before it is
// used, so the page never sends one the server would refuse: the server answers 400 for the whole
// list when any parameter is invalid or unknown. Decoding drops every unknown parameter, every
// invalid value and every service the buffer does not hold, and names each in the address's own
// words for the notice. Pure functions, unit-tested in filtersUrl.test.ts.
//
// The load view's scope lives in its address the same way, with the stats API's own names and the
// same checks (REQ-034, REQ-054 criterion 4), followed by the baseline it is compared with:
// /load?service=billing&service=gateway&last=100&baseline=before. Its codec is at the end of this
// file and is unit-tested in load.test.ts.

export type StatusClass = "2xx" | "3xx" | "4xx" | "5xx";
export type Kind = "http" | "job";

export type Filters = {
  /** A status class; every class excludes jobs, which have no status code. */
  status: StatusClass | null;
  /** Only requests with error set (failed jobs and 5xx): rewynd ls --has-error. */
  error: boolean;
  /** Slow at or above this many milliseconds; null while the Slow control is off. */
  slow: number | null;
  /** A path substring or an id prefix; "" for none. */
  q: string;
  /** Requests any span of which ran in one of these services, sorted by name; [] for all. */
  services: readonly string[];
  kind: Kind | null;
  /** The N most recent matches only. */
  last: number | null;
  /** The load view's endpoint (REQ-035): its method, route (or path) and entry service. */
  method: string | null;
  route: string | null;
  entryService: string | null;
};

export const NO_FILTERS: Filters = {
  status: null,
  error: false,
  slow: null,
  q: "",
  services: [],
  kind: null,
  last: null,
  method: null,
  route: null,
  entryService: null,
};

/** The server's limits (Technical Design §6.1, params.go). Text limits count characters. */
export const LIMITS = { slowMs: 600_000, search: 200, services: 50, service: 256, method: 64, route: 512 } as const;

/** The Slow control's threshold until the developer edits it: rewynd ls --slow-ms's default and the TUI's s. */
export const DEFAULT_SLOW_MS = 500;

const STATUSES: readonly StatusClass[] = ["2xx", "3xx", "4xx", "5xx"];
const KINDS: readonly Kind[] = ["http", "job"];

/** The parameters a dashboard address may hold, in the order the address writes them. */
export const FILTER_PARAMS = ["status", "error", "slow", "q", "service", "kind", "last", "method", "route", "entry_service"] as const;

// ---- checks, as the server makes them --------------------------------------------------------

// A control character (Go's unicode.IsControl: C0 and C1) or a lone surrogate, which is not text.
const notText = /[\u0000-\u001f\u007f-\u009f]|[\ud800-\udbff](?![\udc00-\udfff])|(?<![\ud800-\udbff])[\udc00-\udfff]/;

/** isText is params.go's checkText: min to max characters of text, with no control character. */
export function isText(v: string, min: number, max: number): boolean {
  if (notText.test(v)) return false;
  const n = [...v].length;
  return n >= min && n <= max;
}

/** wholeNumber is params.go's intParam: decimal digits only (no sign, no space), from lo to hi; else null. */
export function wholeNumber(v: string, lo: number, hi: number): number | null {
  if (!/^[0-9]{1,19}$/.test(v)) return null;
  const n = Number(v);
  return n >= lo && n <= hi ? n : null;
}

export const SLOW_MESSAGE = "Slow threshold must be a whole number of ms from 1 to 600000.";

export function lastMessage(capacity: number): string {
  return `Last N must be a whole number from 1 to ${capacity} (the buffer capacity).`;
}

export type Checked<T> = { ok: true; value: T } | { ok: false; message: string };

/** checkSlow reads the threshold field: a whole number of ms from 1 to 600000, spaces around it ignored. */
export function checkSlow(text: string): Checked<number> {
  const n = wholeNumber(text.trim(), 1, LIMITS.slowMs);
  return n === null ? { ok: false, message: SLOW_MESSAGE } : { ok: true, value: n };
}

/** checkLast reads the Last N field: empty is every match, else a whole number from 1 to the buffer capacity. */
export function checkLast(text: string, capacity: number): Checked<number | null> {
  const t = text.trim();
  if (t === "") return { ok: true, value: null };
  const n = wholeNumber(t, 1, capacity);
  return n === null ? { ok: false, message: lastMessage(capacity) } : { ok: true, value: n };
}

// ---- what the filters say --------------------------------------------------------------------

/** isFiltered reports whether any filter, the search or an endpoint narrows the list. */
export function isFiltered(f: Filters): boolean {
  return (
    f.status !== null ||
    f.error ||
    f.slow !== null ||
    f.q !== "" ||
    f.services.length > 0 ||
    f.kind !== null ||
    f.last !== null ||
    hasEndpoint(f)
  );
}

export function hasEndpoint(f: Filters): boolean {
  return f.method !== null || f.route !== null || f.entryService !== null;
}

/** endpointText is the endpoint chip's text: "GET /api/users · billing", the service only when the chip has one. */
export function endpointText(f: Filters): string {
  const key = [f.method, f.route].filter((x) => x !== null).join(" ");
  return f.entryService === null ? key : key === "" ? f.entryService : `${key} · ${f.entryService}`;
}

/** servicesLabel is the services control's summary: "Services: all", or the chosen names. */
export function servicesLabel(services: readonly string[]): string {
  return `Services: ${services.length === 0 ? "all" : services.join(", ")}`;
}

/** nextStatus is the f key's cycle, the TUI's: all → 5xx → 4xx → 2xx → all (3xx goes back to all). */
export function nextStatus(s: StatusClass | null): StatusClass | null {
  return s === null ? "5xx" : s === "5xx" ? "4xx" : s === "4xx" ? "2xx" : null;
}

export function sameFilters(a: Filters, b: Filters): boolean {
  return (
    a.status === b.status &&
    a.error === b.error &&
    a.slow === b.slow &&
    a.q === b.q &&
    a.kind === b.kind &&
    a.last === b.last &&
    a.method === b.method &&
    a.route === b.route &&
    a.entryService === b.entryService &&
    a.services.length === b.services.length &&
    a.services.every((s, i) => s === b.services[i])
  );
}

/** sortedServices is a service selection as the filters hold it: distinct names, sorted. */
export function sortedServices(names: Iterable<string>): string[] {
  return [...new Set(names)].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
}

// ---- encoding ----------------------------------------------------------------------------------

/** pairs are the filters as [parameter, value] in the address's order; off filters are absent. */
function pairs(f: Filters): [string, string][] {
  const out: [string, string][] = [];
  if (f.status !== null) out.push(["status", f.status]);
  if (f.error) out.push(["error", "1"]);
  if (f.slow !== null) out.push(["slow", String(f.slow)]);
  if (f.q !== "") out.push(["q", f.q]);
  for (const s of f.services) out.push(["service", s]);
  if (f.kind !== null) out.push(["kind", f.kind]);
  if (f.last !== null) out.push(["last", String(f.last)]);
  if (f.method !== null) out.push(["method", f.method]);
  if (f.route !== null) out.push(["route", f.route]);
  if (f.entryService !== null) out.push(["entry_service", f.entryService]);
  return out;
}

// The characters an address writes as themselves: unreserved, and the sub-delimiters and ":", "@"
// and "/" that a query may hold. "&", "=", "+", ";", "#", "%", "?" and spaces are escaped, because
// Go's url.ParseQuery reads "+" as a space and refuses ";".
const plain = /^[A-Za-z0-9\-._~!$'()*,/:@]$/;

function addressValue(v: string): string {
  let out = "";
  for (const c of v) out += plain.test(c) ? c : encodeURIComponent(c);
  return out;
}

/**
 * addressSearch is the address's query for the filters: "?status=5xx&route=/api/users/:id", or ""
 * without filters. It is readable ("/" and ":" stay as they are) and means the same to the API.
 */
export function addressSearch(f: Filters): string {
  const p = pairs(f);
  return p.length === 0 ? "" : `?${p.map(([k, v]) => `${k}=${addressValue(v)}`).join("&")}`;
}

/** listPath is the list's address for the filters: "/" and its query. */
export function listPath(f: Filters): string {
  return `/${addressSearch(f)}`;
}

/**
 * apiQuery is the filters as GET /api/v1/requests parameters, each followed by "&" (ListState's
 * filters), fully percent-encoded. present is the services the buffer holds, when known: a chosen
 * service it no longer holds is left out, because the API refuses such a name. nothing is true when
 * the filters can match nothing for that reason: every chosen service, or the endpoint's service,
 * is gone; the query is then never sent.
 */
export function apiQuery(f: Filters, present: ReadonlySet<string> | null = null): { query: string; nothing: boolean } {
  let nothing = false;
  let q = f;
  if (present !== null) {
    const services = f.services.filter((s) => present.has(s));
    if (f.services.length > 0 && services.length === 0) nothing = true;
    if (f.entryService !== null && !present.has(f.entryService)) nothing = true;
    q = { ...f, services };
  }
  return { query: pairs(q).map(([k, v]) => `${k}=${encodeURIComponent(v)}&`).join(""), nothing };
}

// ---- decoding ----------------------------------------------------------------------------------

export type DecodeContext = {
  /** The buffer capacity: the largest Last N. */
  capacity: number;
  /** The services the buffer holds (GET /api/v1/services). */
  services: ReadonlySet<string>;
};

export type Decoded = {
  filters: Filters;
  /** What was ignored, in the address's own words: "status=6xx", "slow=-5". */
  dropped: string[];
};

/** A dropped parameter is quoted at most this long in the notice. */
const QUOTE_MAX = 60;

/** quote is a parameter as the notice names it: "name=value", cut at 60 characters. */
export function quote(name: string, value: string | null): string {
  const text = value === null ? name : `${name}=${value}`;
  return [...text].length > QUOTE_MAX ? `${[...text].slice(0, QUOTE_MAX - 1).join("")}…` : text;
}

// decodePart reads one part of a query the way Go's url.ParseQuery does ("+" is a space), or null
// when its percent-encoding is malformed.
function decodePart(s: string): string | null {
  try {
    return decodeURIComponent(s.replace(/\+/g, " "));
  } catch {
    return null;
  }
}

/** parseSearch splits an address's query into its parameters, in order; a malformed one comes back with name null. */
export function parseSearch(search: string): { name: string | null; value: string; raw: string }[] {
  const s = search.startsWith("?") ? search.slice(1) : search;
  const out: { name: string | null; value: string; raw: string }[] = [];
  for (const raw of s.split("&")) {
    if (raw === "") continue;
    const eq = raw.indexOf("=");
    const name = decodePart(eq < 0 ? raw : raw.slice(0, eq));
    const value = eq < 0 ? "" : decodePart(raw.slice(eq + 1));
    out.push(name === null || value === null ? { name: null, value: "", raw } : { name, value, raw });
  }
  return out;
}

/** namesFilters reports whether an address names any filter parameter, valid or not. */
export function namesFilters(search: string): boolean {
  return parseSearch(search).some((p) => p.name !== null && (FILTER_PARAMS as readonly string[]).includes(p.name));
}

/** namesServices reports whether an address names a service filter, which needs the buffer's services to check. */
export function namesServices(search: string): boolean {
  return parseSearch(search).some((p) => p.name === "service" || p.name === "entry_service");
}

/**
 * decodeAddress reads the filters from an address's query. A parameter given more than once
 * (other than service) keeps its first valid value. Everything it cannot use is dropped and named:
 * unknown parameters, invalid or out-of-range values, repeats, and services the buffer does not
 * hold. An empty q or route is no filter, as an empty search box is none, and is not dropped.
 */
export function decodeAddress(search: string, ctx: DecodeContext): Decoded {
  const f: Filters = { ...NO_FILTERS };
  const services: string[] = [];
  const dropped: string[] = [];
  const seen = new Set<string>();

  for (const p of parseSearch(search)) {
    if (p.name === null) {
      dropped.push(quote(p.raw, null));
      continue;
    }
    const { name, value } = p;
    const known = (FILTER_PARAMS as readonly string[]).includes(name);
    const drop = () => dropped.push(quote(name, value));
    if (!known || (name !== "service" && seen.has(name))) {
      drop();
      continue;
    }
    let ok = true;
    switch (name) {
      case "status":
        ok = (STATUSES as readonly string[]).includes(value);
        if (ok) f.status = value as StatusClass;
        break;
      case "error":
        ok = value === "1";
        if (ok) f.error = true;
        break;
      case "slow": {
        const n = wholeNumber(value, 1, LIMITS.slowMs);
        ok = n !== null;
        if (ok) f.slow = n;
        break;
      }
      case "q":
        ok = isText(value, 0, LIMITS.search);
        if (ok) f.q = value;
        break;
      case "service":
        ok = isText(value, 1, LIMITS.service) && ctx.services.has(value) && (services.includes(value) || services.length < LIMITS.services);
        if (ok && !services.includes(value)) services.push(value);
        break;
      case "kind":
        ok = (KINDS as readonly string[]).includes(value);
        if (ok) f.kind = value as Kind;
        break;
      case "last": {
        const n = wholeNumber(value, 1, ctx.capacity);
        ok = n !== null;
        if (ok) f.last = n;
        break;
      }
      case "method":
        ok = isText(value, 1, LIMITS.method);
        if (ok) f.method = value;
        break;
      case "route":
        ok = isText(value, 0, LIMITS.route);
        if (ok) f.route = value === "" ? null : value;
        break;
      case "entry_service":
        ok = isText(value, 1, LIMITS.service) && ctx.services.has(value);
        if (ok) f.entryService = value;
        break;
    }
    if (ok) seen.add(name);
    else drop();
  }
  f.services = sortedServices(services);
  return { filters: f, dropped };
}

/**
 * restoredServices is the remembered service selection (localStorage rewynd.services) that still
 * applies: names that are text within the limits and that the buffer still holds, silently.
 */
export function restoredServices(remembered: readonly string[], present: ReadonlySet<string>): string[] {
  return sortedServices(remembered.filter((s) => isText(s, 1, LIMITS.service) && present.has(s))).slice(0, LIMITS.services);
}

/** noticeText is the notice's sentence around the dropped parameters it names; shown is what the page shows without them. */
export function noticeText(count: number, shown = "the list"): { lead: string; tail: string } {
  return count === 1
    ? { lead: "Ignored 1 filter parameter in the address: ", tail: `. Showing ${shown} without it.` }
    : { lead: `Ignored ${count} filter parameters in the address: `, tail: `. Showing ${shown} without them.` };
}

// ---- the load view's scope -----------------------------------------------------------------------

/** The load view's scope: the entry services (sorted, [] for all of them) and the last N flows (null for the whole buffer). */
export type LoadScope = { services: readonly string[]; last: number | null };

export const WHOLE_SCOPE: LoadScope = { services: [], last: null };

/** The scope's parameters, GET /api/v1/stats's own. */
const SCOPE_PARAMS = ["service", "last"] as const;
/** The baseline the figures are compared with: any name the core lists, so at most the API's 250 bytes. */
export const BASELINE_PARAM = "baseline";
const BASELINE_MAX = 250;

export function sameScope(a: LoadScope, b: LoadScope): boolean {
  return a.last === b.last && a.services.length === b.services.length && a.services.every((s, i) => s === b.services[i]);
}

function scopePairs(sc: LoadScope): [string, string][] {
  const out: [string, string][] = sc.services.map((s) => ["service", s]);
  if (sc.last !== null) out.push(["last", String(sc.last)]);
  return out;
}

/**
 * loadPath is the load view's address for a scope and the baseline it is compared with:
 * "/load?service=billing&last=100&baseline=before", or "/load" for the whole buffer and no baseline.
 */
export function loadPath(sc: LoadScope, baseline: string | null = null): string {
  const p = scopePairs(sc);
  if (baseline !== null) p.push([BASELINE_PARAM, baseline]);
  return p.length === 0 ? "/load" : `/load?${p.map(([k, v]) => `${k}=${addressValue(v)}`).join("&")}`;
}

/**
 * scopeQuery is a scope as GET /api/v1/stats parameters, fully percent-encoded, "" for the whole
 * buffer. present is the services the buffer holds, when known: a chosen service it no longer holds
 * is left out, because the API refuses such a name. nothing is true when every chosen service is
 * gone, so the scope holds no flow and is never sent.
 */
export function scopeQuery(sc: LoadScope, present: ReadonlySet<string> | null = null): { query: string; nothing: boolean } {
  const services = present === null ? sc.services : sc.services.filter((s) => present.has(s));
  const query = scopePairs({ services, last: sc.last })
    .map(([k, v]) => `${k}=${encodeURIComponent(v)}`)
    .join("&");
  return { query, nothing: sc.services.length > 0 && services.length === 0 };
}

/** baseline is the name the address asks to compare with, before the baselines are read to check it. */
export type DecodedScope = { scope: LoadScope; baseline: string | null; dropped: string[] };

/**
 * decodeLoadAddress reads the load scope from an address's query with the list's checks: a service
 * is 1 to 256 characters of text the buffer holds, at most 50 of them; last is a whole number from
 * 1 to the capacity, given once. Unknown parameters, invalid values, repeats and unrecorded services
 * are dropped and named. baseline is 1 to 250 characters of text, given once; whether the core
 * lists it as a readable baseline is checked when the baselines are read.
 */
export function decodeLoadAddress(search: string, ctx: DecodeContext): DecodedScope {
  const services: string[] = [];
  const dropped: string[] = [];
  let last: number | null = null;
  let baseline: string | null = null;
  for (const p of parseSearch(search)) {
    if (p.name === null) {
      dropped.push(quote(p.raw, null));
      continue;
    }
    const { name, value } = p;
    if (name === BASELINE_PARAM) {
      if (baseline === null && isText(value, 1, BASELINE_MAX)) baseline = value;
      else dropped.push(quote(name, value));
      continue;
    }
    let ok = (SCOPE_PARAMS as readonly string[]).includes(name);
    if (ok && name === "service") {
      ok = isText(value, 1, LIMITS.service) && ctx.services.has(value) && (services.includes(value) || services.length < LIMITS.services);
      if (ok && !services.includes(value)) services.push(value);
    } else if (ok) {
      const n: number | null = last === null ? wholeNumber(value, 1, ctx.capacity) : null;
      ok = n !== null;
      if (ok) last = n;
    }
    if (!ok) dropped.push(quote(name, value));
  }
  return { scope: { services: sortedServices(services), last }, baseline, dropped };
}

// OTLP/HTTP for the browser tests: a small protobuf encoder for the OpenTelemetry trace and log
// export messages (opentelemetry-proto v1, only the fields the core reads), the request stories the
// tests record, and a sender that posts them to a core's /v1/traces and /v1/logs exactly as a
// server-side exporter does: application/x-protobuf, no Origin header.

import { randomBytes } from "node:crypto";
import { request, Agent } from "node:http";

// ---- protobuf wire format ----------------------------------------------------------------------

class Writer {
  private chunks: number[] = [];

  private varint(v: bigint): void {
    let n = BigInt.asUintN(64, v);
    while (n >= 0x80n) {
      this.chunks.push(Number((n & 0x7fn) | 0x80n));
      n >>= 7n;
    }
    this.chunks.push(Number(n));
  }

  private tag(field: number, wire: number): void {
    this.varint(BigInt((field << 3) | wire));
  }

  uint(field: number, v: number | bigint): this {
    this.tag(field, 0);
    this.varint(BigInt(v));
    return this;
  }

  fixed64(field: number, v: bigint): this {
    this.tag(field, 1);
    let n = BigInt.asUintN(64, v);
    for (let i = 0; i < 8; i++) {
      this.chunks.push(Number(n & 0xffn));
      n >>= 8n;
    }
    return this;
  }

  bytes(field: number, b: Uint8Array): this {
    this.tag(field, 2);
    this.varint(BigInt(b.length));
    for (const x of b) this.chunks.push(x);
    return this;
  }

  string(field: number, s: string): this {
    return this.bytes(field, new TextEncoder().encode(s));
  }

  message(field: number, w: Writer): this {
    return this.bytes(field, w.finish());
  }

  finish(): Uint8Array {
    return Uint8Array.from(this.chunks);
  }
}

export type Attr = string | number | boolean;

function anyValue(v: Attr): Writer {
  const w = new Writer();
  if (typeof v === "string") w.string(1, v);
  else if (typeof v === "boolean") w.uint(2, v ? 1 : 0);
  else w.uint(3, BigInt(Math.trunc(v)));
  return w;
}

function keyValues(w: Writer, field: number, attrs: Record<string, Attr>): void {
  for (const [k, v] of Object.entries(attrs)) w.message(field, new Writer().string(1, k).message(2, anyValue(v)));
}

const hex = (s: string) => Uint8Array.from(s.match(/../g)!.map((b) => parseInt(b, 16)));

export const SpanKind = { internal: 1, server: 2, client: 3, producer: 4, consumer: 5 } as const;

export type SpanSpec = {
  traceId: string; // 32 hex
  spanId: string; // 16 hex
  parentSpanId?: string;
  name: string;
  kind: number;
  start: bigint; // unix ns
  end: bigint;
  attrs?: Record<string, Attr>;
  error?: boolean;
  exception?: { type: string; message: string; stack?: string; at: bigint };
};

function span(s: SpanSpec): Writer {
  const w = new Writer().bytes(1, hex(s.traceId)).bytes(2, hex(s.spanId));
  if (s.parentSpanId) w.bytes(4, hex(s.parentSpanId));
  w.string(5, s.name).uint(6, s.kind).fixed64(7, s.start).fixed64(8, s.end);
  keyValues(w, 9, s.attrs ?? {});
  if (s.exception) {
    const ev = new Writer().fixed64(1, s.exception.at).string(2, "exception");
    keyValues(ev, 3, {
      "exception.type": s.exception.type,
      "exception.message": s.exception.message,
      ...(s.exception.stack ? { "exception.stacktrace": s.exception.stack } : {}),
    });
    w.message(11, ev);
  }
  if (s.error) w.message(15, new Writer().uint(3, 2));
  return w;
}

/** traces encodes an ExportTraceServiceRequest: one resource (service) per group of spans. */
export function traces(groups: { service: string; spans: SpanSpec[] }[]): Uint8Array {
  const req = new Writer();
  for (const g of groups) {
    const rs = new Writer();
    const resource = new Writer();
    keyValues(resource, 1, { "service.name": g.service });
    rs.message(1, resource);
    const ss = new Writer().message(1, new Writer().string(1, "rewynd-e2e"));
    for (const s of g.spans) ss.message(2, span(s));
    rs.message(2, ss);
    req.message(1, rs);
  }
  return req.finish();
}

/** A log record: its level is the severity text as a logger writes it ("INFO", "warning", "" for none). */
export type LogSpec = { traceId: string; spanId?: string; at: bigint; level: string; message: string; attrs?: Record<string, Attr> };

// The severity number OpenTelemetry gives each level a logger names; an unknown word has none.
const SEVERITY: Record<string, number> = { TRACE: 1, DEBUG: 5, INFO: 9, NOTICE: 10, WARN: 13, WARNING: 13, ERROR: 17, FATAL: 21, CRITICAL: 21 };

/** logs encodes an ExportLogsServiceRequest for one service, its records under one instrumentation scope (the core's log source). */
export function logs(service: string, records: LogSpec[], scope = "console"): Uint8Array {
  const rl = new Writer();
  const resource = new Writer();
  keyValues(resource, 1, { "service.name": service });
  rl.message(1, resource);
  const sl = new Writer().message(1, new Writer().string(1, scope));
  for (const r of records) {
    const w = new Writer()
      .fixed64(1, r.at)
      .uint(2, SEVERITY[r.level.toUpperCase()] ?? 0)
      .string(3, r.level)
      .message(5, anyValue(r.message));
    keyValues(w, 6, r.attrs ?? {});
    w.bytes(9, hex(r.traceId));
    if (r.spanId) w.bytes(10, hex(r.spanId));
    sl.message(2, w);
  }
  rl.message(2, sl);
  return new Writer().message(1, rl).finish();
}

// ---- sending ------------------------------------------------------------------------------------

const agent = new Agent({ keepAlive: true, maxSockets: 8 });

/** post sends one OTLP export and resolves once the core has answered 200, that is, committed it. */
export function post(otlp: string, path: "/v1/traces" | "/v1/logs", body: Uint8Array): Promise<void> {
  const url = new URL(path, otlp);
  return new Promise((resolve, reject) => {
    const req = request(
      url,
      { method: "POST", agent, headers: { "Content-Type": "application/x-protobuf", "Content-Length": body.length } },
      (res) => {
        res.resume();
        res.on("end", () => (res.statusCode === 200 ? resolve() : reject(new Error(`${path} answered ${res.statusCode}`))));
      },
    );
    req.on("error", reject);
    req.end(body);
  });
}

// ---- stories --------------------------------------------------------------------------------------

export const newTraceId = () => randomBytes(16).toString("hex");
export const newSpanId = () => randomBytes(8).toString("hex");
export const ms = (n: number) => BigInt(Math.round(n * 1e6));

export type Story = { service: string; spans: SpanSpec[]; traceId: string };

type HTTPOpts = {
  service?: string;
  method?: string;
  path: string;
  route?: string;
  status?: number;
  durMs?: number;
  start?: bigint;
  queries?: number;
  sameQuery?: boolean;
  outbound?: { url: string; status: number }[];
  exception?: { type: string; message: string };
  traceId?: string;
};

/** http is an HTTP request: a SERVER root with its queries and outbound calls as CLIENT children. */
export function http(o: HTTPOpts): Story {
  const traceId = o.traceId ?? newTraceId();
  const root = newSpanId();
  const start = o.start ?? BigInt(Date.now()) * 1_000_000n;
  const dur = o.durMs ?? 20;
  const end = start + ms(dur);
  const status = o.status ?? 200;
  const spans: SpanSpec[] = [
    {
      traceId,
      spanId: root,
      name: `${o.method ?? "GET"} ${o.route ?? o.path}`,
      kind: SpanKind.server,
      start,
      end,
      error: status >= 500,
      attrs: {
        "http.request.method": o.method ?? "GET",
        "url.path": o.path,
        ...(o.route ? { "http.route": o.route } : {}),
        "http.response.status_code": status,
      },
      ...(o.exception ? { exception: { ...o.exception, stack: `${o.exception.type}: ${o.exception.message}\n    at handler (app.js:42:7)`, at: end - ms(1) } } : {}),
    },
  ];
  const q = o.queries ?? 0;
  for (let i = 0; i < q; i++) {
    const at = start + ms((dur * (i + 0.2)) / (q + 1));
    spans.push({
      traceId,
      spanId: newSpanId(),
      parentSpanId: root,
      name: "pg.query",
      kind: SpanKind.client,
      start: at,
      end: at + ms(Math.max(0.2, dur / (q + 2))),
      attrs: { "db.system": "postgresql", "db.statement": o.sameQuery ? "SELECT id, title FROM posts WHERE user_id = $1" : `SELECT * FROM t${i} WHERE id = $1` },
    });
  }
  for (const [i, call] of (o.outbound ?? []).entries()) {
    const at = start + ms((dur * (i + 1)) / ((o.outbound?.length ?? 0) + 2));
    spans.push({
      traceId,
      spanId: newSpanId(),
      parentSpanId: root,
      name: "POST",
      kind: SpanKind.client,
      start: at,
      end: at + ms(dur / 3),
      error: call.status >= 500,
      attrs: { "http.request.method": "POST", "url.full": call.url, "http.response.status_code": call.status },
    });
  }
  return { service: o.service ?? "api", spans, traceId };
}

/**
 * distributed is examples/distributed's checkout, one trace across two services: gateway's SERVER
 * span and its CLIENT call to billing, and billing's SERVER span (its parent is that call) with its
 * query. The request is gateway's; billing took part in it. Send both stories in one export.
 * rootAttrs adds to gateway's SERVER span (the shim's rewynd.request.* carriers, say).
 */
export function distributed(o: { start?: bigint; status?: number; durMs?: number; traceId?: string; rootAttrs?: Record<string, Attr> } = {}): [Story, Story] {
  const traceId = o.traceId ?? newTraceId();
  const start = o.start ?? BigInt(Date.now()) * 1_000_000n;
  const dur = o.durMs ?? 188;
  const status = o.status ?? 200;
  const root = newSpanId();
  const call = newSpanId();
  const served = newSpanId();
  const gateway: SpanSpec[] = [
    {
      traceId,
      spanId: root,
      name: "POST /api/checkout",
      kind: SpanKind.server,
      start,
      end: start + ms(dur),
      error: status >= 500,
      attrs: { "http.request.method": "POST", "url.path": "/api/checkout", "http.route": "/api/checkout", "http.response.status_code": status, ...o.rootAttrs },
    },
    {
      traceId,
      spanId: call,
      parentSpanId: root,
      name: "POST",
      kind: SpanKind.client,
      start: start + ms(10),
      end: start + ms(dur - 10),
      error: status >= 500,
      attrs: { "http.request.method": "POST", "url.full": "http://localhost:3001/charge", "http.response.status_code": status },
    },
  ];
  const billing: SpanSpec[] = [
    {
      traceId,
      spanId: served,
      parentSpanId: call,
      name: "POST /charge",
      kind: SpanKind.server,
      start: start + ms(15),
      end: start + ms(dur - 15),
      error: status >= 500,
      attrs: { "http.request.method": "POST", "url.path": "/charge", "http.route": "/charge", "http.response.status_code": status },
    },
    {
      traceId,
      spanId: newSpanId(),
      parentSpanId: served,
      name: "pg.query",
      kind: SpanKind.client,
      start: start + ms(20),
      end: start + ms(40),
      attrs: { "db.system": "postgresql", "db.statement": "INSERT INTO charges (order_id) VALUES ($1)" },
    },
  ];
  return [
    { service: "gateway", spans: gateway, traceId },
    { service: "billing", spans: billing, traceId },
  ];
}

/** job is a background job: a CONSUMER root with the messaging operation and destination. */
export function job(o: { service?: string; op?: string; queue: string; durMs?: number; failed?: boolean; start?: bigint }): Story {
  const traceId = newTraceId();
  const start = o.start ?? BigInt(Date.now()) * 1_000_000n;
  const end = start + ms(o.durMs ?? 40);
  return {
    service: o.service ?? "worker",
    traceId,
    spans: [
      {
        traceId,
        spanId: newSpanId(),
        name: `${o.queue} process`,
        kind: SpanKind.consumer,
        start,
        end,
        error: o.failed,
        attrs: { "messaging.operation.name": o.op ?? "process", "messaging.destination.name": o.queue },
        ...(o.failed ? { exception: { type: "SMTPConnectError", message: "connect ECONNREFUSED 127.0.0.1:2525", at: end - ms(1) } } : {}),
      },
    ],
  };
}

/** send posts stories as one export, grouped by service. */
export function send(otlp: string, stories: Story[]): Promise<void> {
  const by = new Map<string, SpanSpec[]>();
  for (const s of stories) by.set(s.service, [...(by.get(s.service) ?? []), ...s.spans]);
  return post(otlp, "/v1/traces", traces([...by].map(([service, spans]) => ({ service, spans }))));
}

/** The prototype's stories (screen requests): its endpoints, errors, N+1, slow requests, jobs and a distributed trace. */
export function mixed(i: number, start: bigint): Story {
  switch (i % 12) {
    case 0:
      return http({ method: "GET", path: "/api/users", route: "/api/users", queries: 10, sameQuery: true, durMs: 84, start });
    case 1:
      return http({ method: "POST", path: "/api/orders", route: "/api/orders", status: 500, durMs: 97, queries: 2, exception: { type: "TypeError", message: "Cannot read properties of undefined (reading 'id')" }, start });
    case 2:
      return http({ method: "GET", path: `/api/users/${40 + (i % 9)}`, route: "/api/users/:id", queries: 1, durMs: 15, start });
    case 3:
      return job({ op: "process", queue: "email.send", durMs: 210, failed: i % 24 === 3, start });
    case 4:
      return http({ method: "POST", path: "/api/pay", route: "/api/pay", status: 502, durMs: 312, outbound: [{ url: "http://127.0.0.1:9090/charge", status: 500 }], start });
    case 5:
      return http({ method: "GET", path: "/api/feed", route: "/api/feed", queries: 3, durMs: 42, start });
    case 6:
      return http({ method: "GET", path: "/api/reports/weekly", route: "/api/reports/:period", queries: 4, durMs: 1240, start });
    case 7:
      return http({ method: "GET", path: `/api/items/${900 + i}`, route: "/api/items/:id", status: 404, durMs: 6, start });
    case 8:
      return http({ service: "gateway", method: "POST", path: "/api/checkout", route: "/api/checkout", durMs: 188, outbound: [{ url: "http://billing:8081/charge", status: 200 }], start });
    case 9:
      return http({ method: "GET", path: "/health", durMs: 1, start });
    case 10:
      return job({ op: "publish", queue: "invoices.render", durMs: 1650, start });
    default:
      return http({ method: "PUT", path: `/api/users/${i % 50}/settings`, route: "/api/users/:id/settings", queries: 2, durMs: 27, start });
  }
}

/** seed records n mixed stories that started over the last spreadMs, oldest first, in exports of at most 500. */
export async function seed(otlp: string, n: number, spreadMs = 5 * 60_000): Promise<void> {
  const now = BigInt(Date.now()) * 1_000_000n;
  let batch: Story[] = [];
  for (let i = 0; i < n; i++) {
    const start = now - ms(spreadMs) + ms((spreadMs * i) / Math.max(1, n));
    batch.push(mixed(i, start));
    if (batch.length === 500) {
      await send(otlp, batch);
      batch = [];
    }
  }
  if (batch.length > 0) await send(otlp, batch);
}

/** The services the parity buffer records requests in, besides eval-seed's. */
export const EXPRESS = "@rewynd/example-express-postgres";

/**
 * parity is the buffer the filter parity tests compare with `rewynd ls --json`: every status class
 * (3xx included), errors, durations around the 500 ms and 1,000 ms thresholds, jobs that pass and
 * fail, examples/distributed's gateway → billing checkouts, a request billing serves itself, and one
 * endpoint (GET /api/users) served by two services. Each story starts 1 s after the previous one,
 * so no two tie, and none has "graphql" in its path.
 */
export function parity(start: bigint): Story[] {
  const at = (i: number) => start + ms(i * 1000);
  const out: Story[] = [];
  let i = 0;
  const add = (...s: Story[]) => {
    out.push(...s);
    i++;
  };
  for (const [status, path, route] of [
    [200, "/api/feed", "/api/feed"],
    [201, "/api/orders", "/api/orders"],
    [204, "/api/sessions/7", "/api/sessions/:id"],
    [301, "/old-home", undefined],
    [302, "/login", "/login"],
    [304, "/assets/app.css", undefined],
    [400, "/api/orders", "/api/orders"],
    [404, "/api/items/991", "/api/items/:id"],
    [409, "/api/users/3", "/api/users/:id"],
    [500, "/api/orders", "/api/orders"],
    [502, "/api/pay", "/api/pay"],
    [503, "/api/search", "/api/search"],
  ] as const) {
    add(http({ method: status === 201 || status === 400 || status === 500 ? "POST" : "GET", path, route, status, durMs: 20 + i, start: at(i) }));
  }
  for (const d of [450, 499, 500, 501, 750, 999, 1000, 1500]) add(http({ path: `/api/reports/${d}`, route: "/api/reports/:period", durMs: d, start: at(i) }));
  add(http({ method: "GET", path: "/api/slow-fail", status: 500, durMs: 900, start: at(i) }));
  for (let k = 0; k < 4; k++) add(http({ method: "GET", path: "/api/users", route: "/api/users", queries: 6, sameQuery: true, durMs: 40 + k, start: at(i) }));
  for (let k = 0; k < 3; k++) add(http({ service: EXPRESS, method: "GET", path: "/api/users", route: "/api/users", queries: 2, durMs: 30 + k, start: at(i) }));
  add(http({ service: EXPRESS, method: "POST", path: "/api/users", route: "/api/users", status: 201, durMs: 35, start: at(i) }));
  add(http({ service: EXPRESS, method: "GET", path: "/api/users/12", route: "/api/users/:id", durMs: 12, start: at(i) }));
  for (let k = 0; k < 4; k++) add(...distributed({ status: k === 3 ? 500 : 200, durMs: 180 + k * 200, start: at(i) }));
  add(http({ service: "billing", method: "GET", path: "/health", durMs: 2, start: at(i) }));
  add(job({ op: "process", queue: "email.send", durMs: 210, start: at(i) }));
  add(job({ op: "process", queue: "email.send", durMs: 640, failed: true, start: at(i) }));
  add(job({ op: "publish", queue: "invoices.render", durMs: 1650, start: at(i) }));
  return out;
}

/**
 * loadMix is the load view's buffer (REWYND-024): parity's stories (examples/distributed's gateway →
 * billing checkouts, billing's own GET /health, GET /api/users in two services, every status class,
 * jobs), then billing's own charges and health checks and gateway's own GET /health, so the two
 * services' /health are two rows, then mixedCount of the prototype's mixed stories, so the last 100
 * flows are not the whole buffer. One story a second from start.
 */
export function loadMix(start: bigint, mixedCount = 120): Story[] {
  const out = parity(start);
  let i = new Set(out.map((s) => s.traceId)).size;
  const at = () => start + ms(i++ * 1000);
  for (let k = 0; k < 5; k++) out.push(http({ service: "billing", method: "POST", path: "/charge", route: "/charge", status: k === 3 ? 500 : 200, queries: 1, durMs: 40 + 35 * k, start: at() }));
  for (let k = 0; k < 2; k++) out.push(http({ service: "billing", method: "GET", path: "/health", durMs: 3 + k, start: at() }));
  for (let k = 0; k < 3; k++) out.push(http({ service: "gateway", method: "GET", path: "/health", durMs: 1 + k, start: at() }));
  for (let k = 0; k < mixedCount; k++) out.push(mixed(k, at()));
  return out;
}

/** flowsIn is how many flows (traces) a set of stories records. */
export const flowsIn = (stories: Story[]): number => new Set(stories.map((s) => s.traceId)).size;

// ---- the request detail's stories (REWYND-021, prototype screen detail) ----------------------------

/** A span in a story built by hand: offsets and durations in ms from the story's start. */
type Step = { id?: string; parent?: string; name: string; kind?: number; at: number; dur: number; attrs?: Record<string, Attr>; error?: boolean; exception?: { type: string; message: string; stack?: string } };

/** story builds one service's trace from steps: the first step is the root. */
function story(service: string, start: bigint, steps: Step[], traceId = newTraceId()): Story {
  const ids = steps.map((s) => s.id ?? newSpanId());
  const spans: SpanSpec[] = steps.map((s, i) => ({
    traceId,
    spanId: ids[i]!,
    ...(s.parent ? { parentSpanId: s.parent } : i > 0 ? { parentSpanId: ids[0]! } : {}),
    name: s.name,
    kind: s.kind ?? (i === 0 ? SpanKind.server : SpanKind.client),
    start: start + ms(s.at),
    end: start + ms(s.at + s.dur),
    attrs: s.attrs ?? {},
    error: s.error,
    ...(s.exception ? { exception: { ...s.exception, at: start + ms(s.at + s.dur) } } : {}),
  }));
  return { service, spans, traceId };
}

const server = (method: string, path: string, route: string, status: number, extra: Record<string, Attr> = {}): Record<string, Attr> => ({
  "http.request.method": method,
  "url.path": path,
  "http.route": route,
  "http.response.status_code": status,
  ...extra,
});

const query = (statement: string, params: string[] = []): Record<string, Attr> => ({
  "db.system": "postgresql",
  "db.statement": statement,
  ...Object.fromEntries(params.map((v, i) => [`db.query.parameter.${i}`, v])),
});

const call = (method: string, url: string, status: number): Record<string, Attr> => ({ "http.request.method": method, "url.full": url, "http.response.status_code": status });

const now = () => BigInt(Date.now()) * 1_000_000n;

/**
 * payload is what the Node shim records on a request's SERVER span (REWYND-022): its request headers
 * and body (rewynd.request.headers, rewynd.request.body) and its response headers
 * (rewynd.response.headers). A response body is never recorded in this release.
 */
export const payload = (o: { request?: Record<string, string>; body?: string; response?: Record<string, string> }): Record<string, Attr> => ({
  ...(o.request ? { "rewynd.request.headers": JSON.stringify(o.request) } : {}),
  ...(o.body !== undefined ? { "rewynd.request.body": o.body } : {}),
  ...(o.response ? { "rewynd.response.headers": JSON.stringify(o.response) } : {}),
});

/** The JSON body ordersFailed sends: an integer beyond 2^53 and a card number the core redacts. */
export const ORDER_BODY = '{"user_id":7,"order_ref":12345678901234567890,"items":[{"sku":"A-1","qty":2,"price":19.99}],"card_number":"4111111111111111","total":null}';

/** truncatedBody is a JSON checkout body the Node shim cut at 16 KB: its first 16,384 characters and "...[truncated]". */
export function truncatedBody(): string {
  const items = Array.from({ length: 400 }, (_, i) => ({ sku: `SKU-${1000 + i}`, qty: 1 + (i % 3), price_cents: 1299 + i }));
  const full = JSON.stringify({ order_id: "ord_8812", currency: "EUR", items });
  return `${full.slice(0, 16 * 1024)}...[truncated]`;
}

/**
 * ordersFailed is the prototype's POST /api/orders → 500: the handler's service call, a lookup,
 * and an INSERT with its parameters that fails with an exception; the request carries a redacted
 * header and a token attribute, and the shim's carriers.
 */
export function ordersFailed(start = now()): Story {
  const root = newSpanId();
  const svc = newSpanId();
  return story("api", start, [
    {
      id: root,
      name: "POST /api/orders",
      at: 0,
      dur: 97,
      error: true,
      attrs: server("POST", "/api/orders", "/api/orders", 500, {
        "http.request.header.authorization": "Bearer e2e-not-a-real-token",
        "enduser.token": "e2e-session-token",
        "user_agent.original": "curl/8.5.0",
        ...payload({
          request: {
            "content-type": "application/json",
            accept: "application/json",
            authorization: "Bearer e2e-not-a-real-token",
            cookie: "sid=e2e-session",
            "user-agent": "curl/8.5.0",
            "x-request-id": "req-7f3a9c",
          },
          body: ORDER_BODY,
          response: { "content-type": "application/json; charset=utf-8", "x-request-id": "req-7f3a9c", "set-cookie": "sid=e2e-session; HttpOnly" },
        }),
      }),
    },
    { id: svc, name: "OrdersService.create", kind: SpanKind.internal, at: 4, dur: 86 },
    { parent: svc, name: "pg.query", at: 8, dur: 4.2, attrs: query("SELECT id, email FROM users WHERE id = $1", ["7"]) },
    {
      parent: svc,
      name: "pg.query",
      at: 18,
      dur: 11.6,
      error: true,
      attrs: query("INSERT INTO orders (user_id, total) VALUES ($1, $2)", ["7", "null"]),
      exception: {
        type: "QueryFailedError",
        message: 'null value in column "total" of relation "orders" violates not-null constraint',
        stack: 'QueryFailedError: null value in column "total" of relation "orders" violates not-null constraint\n    at OrdersService.create (src/orders/service.ts:41:13)\n    at async handler (src/orders/routes.ts:18:5)',
      },
    },
  ]);
}

/** usersN1 is the prototype's GET /api/users: a list query, then ten identical lookups (an N+1), each with its parameter; a GET with headers and no body. */
export function usersN1(start = now()): Story {
  return story("api", start, [
    {
      name: "GET /api/users",
      at: 0,
      dur: 84,
      attrs: server("GET", "/api/users", "/api/users", 200, payload({ request: { accept: "application/json", "user-agent": "Mozilla/5.0" }, response: { "content-type": "application/json", "cache-control": "no-store" } })),
    },
    { name: "pg.query", at: 2, dur: 3.1, attrs: query("SELECT id, name FROM users ORDER BY id LIMIT $1", ["10"]) },
    ...Array.from({ length: 10 }, (_, i): Step => ({ name: "pg.query", at: 7 + i * 7, dur: 6.2 + (i % 3) * 0.4, attrs: query("SELECT id, title FROM posts WHERE user_id = $1", [String(i + 1)]) })),
    { name: "render users", kind: SpanKind.internal, at: 78, dur: 4 },
  ]);
}

/**
 * repeats is GET /api/dashboard: the same query three times in a row (folded, no N+1 marker), a
 * different one, the first once more (not consecutive, so it stays in place), and three identical
 * outbound calls (folded, and a duplicate_outbound detection).
 */
export function repeats(start = now()): Story {
  const likes = "SELECT count(*) FROM likes WHERE post_id = $1";
  return story("api", start, [
    { name: "GET /api/dashboard", at: 0, dur: 64, attrs: server("GET", "/api/dashboard", "/api/dashboard", 200) },
    { name: "pg.query", at: 2, dur: 2.1, attrs: query(likes, ["1"]) },
    { name: "pg.query", at: 5, dur: 2.3, attrs: query(likes, ["2"]) },
    { name: "pg.query", at: 8, dur: 2.5, attrs: query(likes, ["3"]) },
    { name: "pg.query", at: 12, dur: 3.0, attrs: query("SELECT id FROM posts ORDER BY created_at DESC LIMIT $1", ["20"]) },
    { name: "pg.query", at: 16, dur: 2.2, attrs: query(likes, ["4"]) },
    ...Array.from({ length: 3 }, (_, i): Step => ({ name: "GET", at: 22 + i * 12, dur: 10, attrs: call("GET", "http://flags.internal/v1/flags", 200) })),
  ]);
}

/** pay502 is the prototype's POST /api/pay → 502: the charge call upstream answered 500. */
export function pay502(start = now()): Story {
  return story("api", start, [
    { name: "POST /api/pay", at: 0, dur: 312, error: true, attrs: server("POST", "/api/pay", "/api/pay", 502) },
    { name: "POST", at: 12, dur: 280, error: true, attrs: call("POST", "http://127.0.0.1:9090/charge", 500) },
  ]);
}

/** emailJob is the prototype's JOB process email.send that failed with SMTPConnectError. */
export const emailJob = (start = now()): Story => job({ op: "process", queue: "email.send", durMs: 210, failed: true, start });

/** feedOk is a healthy GET /api/feed: three distinct, quick queries, nothing to diagnose. */
export function feedOk(start = now()): Story {
  return story("api", start, [
    { name: "GET /api/feed", at: 0, dur: 42, attrs: server("GET", "/api/feed", "/api/feed", 200) },
    { name: "pg.query", at: 3, dur: 5.4, attrs: query("SELECT id, title FROM posts ORDER BY created_at DESC LIMIT $1", ["20"]) },
    { name: "pg.query", at: 12, dur: 7.9, attrs: query("SELECT post_id, count(*) FROM likes WHERE post_id = ANY($1) GROUP BY post_id", ["{1,2,3}"]) },
    { name: "pg.query", at: 24, dur: 4.6, attrs: query("SELECT id, name FROM users WHERE id = ANY($1)", ["{4,9}"]) },
  ]);
}

/**
 * checkoutOrphan is examples/distributed's checkout with gateway's call to billing not exported
 * yet: billing's server span names a parent that is not in the trace. Returns the stories to send
 * now, and the call span to send later.
 */
export function checkoutOrphan(start = now()): { now: Story[]; later: Story } {
  const [gw, billing] = distributed({ start });
  return { now: [{ ...gw, spans: [gw.spans[0]!] }, billing], later: { ...gw, spans: [gw.spans[1]!] } };
}

/** The markup NFR-005's fixture records everywhere a request can carry text. */
export const XSS = `<img src=x onerror=alert(1)>"><script>alert(1)</script>`;

/**
 * xss is a request whose recorded path, span name, statement, parameter, attribute, header (name
 * and value), request body, outbound URL and exception carry markup (NFR-005): it must render as
 * text. Its log is xssLogs.
 */
export function xss(start = now()): Story {
  const x = XSS;
  return story("api", start, [
    {
      name: `GET /api/x${x}`,
      at: 0,
      dur: 20,
      attrs: server("GET", `/api/x${x}`, `/api/x${x}`, 200, { "app.note": x, ...payload({ request: { "x-note": x, [x]: "header named with markup" }, body: `note=${x}`, response: { "x-echo": x } }) }),
    },
    { name: x, kind: SpanKind.internal, at: 2, dur: 5 },
    { name: "pg.query", at: 9, dur: 4, error: true, attrs: query(`SELECT '${x}'`, [x]), exception: { type: "XSSError", message: x, stack: `XSSError: ${x}\n    at render (src/${x}.ts:1:1)` } },
    { name: "GET", at: 14, dur: 3, attrs: call("GET", `http://x.test/${x}`, 200) },
  ]);
}

/** xssLogs is xss's log: markup in the message and in an attribute. */
export function xssLogs(s: Story): Uint8Array {
  return logs(s.service, [{ traceId: s.traceId, spanId: s.spans[0]!.spanId, at: s.spans[0]!.start + ms(3), level: "INFO", message: `rendering ${XSS}`, attrs: { "app.note": XSS } }]);
}

/**
 * ordersLogs are ordersFailed's logs, written by pino: an info on the service call, a warning on
 * the failing INSERT, and a three-line error with a password the core redacts.
 */
export function ordersLogs(s: Story): Uint8Array {
  const [root, svc, , insert] = s.spans;
  return logs(
    s.service,
    [
      { traceId: s.traceId, spanId: svc!.spanId, at: root!.start + ms(6.2), level: "info", message: "creating order for user 7", attrs: { "order.user_id": 7 } },
      { traceId: s.traceId, spanId: insert!.spanId, at: root!.start + ms(17.4), level: "warn", message: "total missing; inserting null", attrs: { "order.items": 1 } },
      {
        traceId: s.traceId,
        spanId: root!.spanId,
        at: root!.start + ms(31),
        level: "error",
        message: 'order rejected: null value in column "total"\n    retry: no\n    user: 7',
        attrs: { "order.id": "ord_8812", password: "hunter2" },
      },
    ],
    "pino",
  );
}

/** checkoutDist is examples/distributed's checkout whose gateway recorded a 16 KB request body the shim cut, and both services' logs. */
export function checkoutDist(start = now()): { stories: [Story, Story]; logs: Uint8Array[] } {
  const stories = distributed({
    start,
    rootAttrs: payload({
      request: { "content-type": "application/json", "content-length": "21544", authorization: "Bearer e2e-not-a-real-token" },
      body: truncatedBody(),
      response: { "content-type": "application/json" },
    }),
  });
  const [gw, billing] = stories;
  return {
    stories,
    logs: [
      logs(gw.service, [{ traceId: gw.traceId, spanId: gw.spans[1]!.spanId, at: start + ms(11), level: "info", message: "forwarding charge to billing" }]),
      logs(billing.service, [{ traceId: billing.traceId, spanId: billing.spans[1]!.spanId, at: start + ms(21), level: "info", message: "charge created for ord_8812" }], "winston"),
    ],
  };
}

/**
 * bigTrace is one request of n spans (NFR-010's 500 and 5,000): a root, a service call every 50
 * spans, and under each its queries, which repeat in runs (some folded, some N+1) and fail now and
 * then. The root's path is /api/big/<n>.
 */
export function bigTrace(n: number, start = now()): Story {
  const steps: Step[] = [{ name: `GET /api/big/${n}`, at: 0, dur: 2000, attrs: server("GET", `/api/big/${n}`, "/api/big/:n", 200) }];
  let parent = "";
  for (let i = 1; i < n; i++) {
    const at = (i / n) * 1990;
    if (i % 50 === 1) {
      parent = newSpanId();
      steps.push({ id: parent, name: `orders.step ${Math.ceil(i / 50)}`, kind: SpanKind.internal, at, dur: (49 / n) * 1990 });
      continue;
    }
    const k = Math.floor((i % 50) / 6);
    steps.push({ parent, name: "pg.query", at, dur: Math.max(0.05, 1500 / n), error: i % 97 === 0, attrs: query(`SELECT * FROM orders_${k} WHERE id = $1`, [String(i)]) });
  }
  return story("api", start, steps);
}

/** lateLog is one log record for a span of a story already sent: what a later batch adds to an open detail. */
export function lateLog(s: Story, message: string, level = "INFO"): Uint8Array {
  return logs(s.service, [{ traceId: s.traceId, spanId: s.spans[0]!.spanId, at: s.spans[0]!.end - ms(1), level, message }]);
}

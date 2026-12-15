// The read API's contract as TypeScript (Technical Design §6.3), with a decoder per type. The Go
// structs live in core/internal/ui, core/internal/model, core/internal/stats and core/internal/diag;
// test/unit/contract.test.ts decodes the Go handler goldens in core/internal/ui/testdata with these
// decoders, so a field renamed on either side fails one of the two suites.
//
// A decoder checks every field the page relies on and returns a new object holding exactly the
// fields this mirror knows: absent optional fields stay absent, unknown fields are dropped (fields
// are only ever added within v1). A response that does not fit throws DecodeError, which the client
// turns into an ApiError instead of letting a raw TypeError reach a view (REQ-072).

export const API_VERSION = 1;

export type Meta = {
  api_version: 1;
  product: "rewynd";
  version: string;
  build_id: string;
  schema_version: number;
  db_path: string;
  capacity: number;
  ui_url: string; // e.g. "http://127.0.0.1:4319/"
  otlp: { http: string; grpc: string | null }; // grpc is null when gRPC is disabled
  token: string; // 64 hex characters; sent only as the X-Rewynd-Token header
};

export type Head = {
  api_version: 1;
  build_id: string;
  db_id: string;
  ingest_seq: number;
  clear_epoch: number;
  count: number;
  capacity: number;
  oldest_started_at: number | null; // unix ns; approximate in JavaScript
  newest_started_at: number | null;
  cursor: string; // "rc1.<db_id>.<ingest_seq>"
};

export type Counts = { queries: number; outbound: number; logs: number; exceptions: number };

export type HTTPPayload = {
  headers?: Record<string, string>;
  query?: Record<string, string>;
  body?: string;
  content_type?: string;
  bytes?: number;
  truncated?: boolean;
};

export type Span = {
  span_id: string;
  parent_span_id?: string;
  trace_id: string;
  request_id: string;
  service?: string;
  name: string;
  type: string; // http_server | consumer | db_query | http_client | internal | other
  started_at: number;
  ended_at: number;
  duration_ms: number;
  status?: string; // ok | error | unset
  attributes?: Record<string, unknown>;
};

export type QueryParam = { key: string; value: string };

export type Query = {
  span_id: string;
  request_id: string;
  service?: string;
  db_system?: string;
  statement: string;
  statement_normalized: string;
  duration_ms: number;
  started_at: number;
  error?: boolean;
  params?: QueryParam[];
};

export type Outbound = {
  span_id: string;
  request_id: string;
  service?: string;
  method?: string;
  url: string;
  status_code?: number;
  duration_ms: number;
  started_at: number;
  error?: boolean;
};

export type Log = {
  id: string;
  request_id?: string;
  service?: string;
  trace_id?: string;
  span_id?: string;
  at: number;
  level?: string;
  message: string;
  source?: string;
  attributes?: Record<string, unknown>;
};

export type Exception = {
  id: string;
  request_id?: string;
  span_id?: string;
  type?: string;
  message: string;
  stack?: string;
  at: number;
};

export type Detection = {
  id?: string;
  request_id?: string;
  type: string; // n_plus_one | slow_query | slow_request | duplicate_outbound | a later type
  severity: string; // info | warn | high
  title: string;
  summary: string;
  evidence?: Record<string, unknown>;
  suggestion?: string;
};

/** model.Request: the list shape carries no detail fields; the detail shape carries them all. */
export type ModelRequest = {
  id: string;
  schema_version: number;
  trace_id: string;
  service?: string;
  kind?: string; // "http" (also when absent) or "job"
  method: string;
  path: string;
  route?: string;
  status_code: number;
  started_at: number;
  ended_at: number;
  duration_ms: number;
  error: boolean;
  counts: Counts;
  detections?: Detection[];
  request?: HTTPPayload;
  response?: HTTPPayload;
  spans?: Span[];
  queries?: Query[];
  outbound?: Outbound[];
  logs?: Log[];
  exceptions?: Exception[];
};

export type Item = { short_id: string; updated_seq: number; request: ModelRequest };

/** One service the buffer holds, with how many recorded requests it took part in (entry or any span). */
export type ServiceCount = { name: string; requests: number };

/** GET /api/v1/services: the service filter's options, sorted by name. */
export type Services = { api_version: 1; services: ServiceCount[] };

export type RequestPage = {
  api_version: 1;
  items: Item[];
  next_before: string | null;
  unmatched_ids?: string[]; // only with changed_since
  reset?: true; // only with changed_since, when more than 5,000 rows changed
};

/** diag.Problem: one diagnosed problem, as `rewynd diagnose --json` lists it. */
export type DiagProblem = { type: string; summary: string; suggestion?: string };

export type RequestDetail = {
  api_version: 1;
  short_id: string;
  updated_seq: number;
  request: ModelRequest;
  problems: DiagProblem[];
};

/** stats.Scope: also the snapshot's and the agent loop's scope shape. Empty means everything. */
export type Scope = { services?: string[]; last?: number };

export type Percentiles = { p50_ms: number; p95_ms: number; p99_ms: number; max_ms: number };

export type Endpoint = {
  service?: string; // present only when the figures are split by service
  method: string;
  route: string;
  count: number;
  errors: number;
  error_rate: number;
  p95_ms: number;
  max_ms: number;
  n_plus_one?: boolean;
};

export type Stats = {
  total: number;
  window_ms: number;
  req_per_sec: number;
  errors: number;
  error_rate: number;
  server_errors_5xx: number;
  client_errors_4xx: number;
  failed_jobs: number;
  n_plus_one: number;
  slow: number;
  latency: Percentiles;
  endpoints: Endpoint[];
};

export type MaxRequestID = { service?: string; method: string; route: string; id: string };

/** The number of buckets in the load view's latency spread. */
export const HISTOGRAM_BUCKETS = 28;

/**
 * The scope's durations on a log scale: flows per bucket, where bucket(d) = min(27,
 * floor(log10(d+1) / log10(max_ms+1) × 28)), and the bucket p95 falls in.
 */
export type LatencyHistogram = { buckets: number[]; p95_bucket: number };

export type StatsResponse = {
  api_version: 1;
  scope: Scope;
  split_by_service: boolean;
  compute_ms: number;
  stats: Stats;
  latency_histogram: LatencyHistogram;
  max_request_ids: MaxRequestID[];
};

export type BaselineInfo = { name: string; saved_at: string; scope: Scope | null; readable: boolean; writable: boolean };

/** GET /api/v1/baselines: every snapshot file, newest first. */
export type Baselines = { api_version: 1; baselines: BaselineInfo[] };

/** POST /api/v1/baselines: what was written. */
export type SavedBaseline = BaselineInfo & { api_version: 1 };

export type EndpointDelta = {
  service?: string;
  method: string;
  route: string;
  base_p95_ms: number;
  cur_p95_ms: number;
  base_error_rate: number;
  cur_error_rate: number;
  new?: boolean;
  gone?: boolean;
};

/** stats.Diff: equals `rewynd stats --baseline <name> --json`. */
export type StatsDiff = { base: Stats; cur: Stats; endpoints: EndpointDelta[] };

export type CompareResponse = {
  api_version: 1;
  baseline: BaselineInfo;
  current_scope: Scope;
  scope_mismatch: boolean;
  diff: StatsDiff;
};

export type AmbiguousCandidate = { short_id: string; method: string; path: string; status_code: number; started_at: number };

/** RFC 9457 Problem Details, type urn:rewynd:problem:<slug>, with the extensions each slug names. */
export type Problem = {
  api_version?: 1;
  type: string;
  title: string;
  status: number;
  detail: string;
  param?: string; // invalid-parameter
  db_path?: string; // store-unavailable
  id?: string; // not-found
  name?: string; // not-found, conflict
  candidates?: AmbiguousCandidate[]; // ambiguous-id
};

export const PROBLEM_TYPE_PREFIX = "urn:rewynd:problem:";

/** The slug of a problem's type, such as "store-unavailable". */
export function problemSlug(p: Problem): string {
  return p.type.slice(PROBLEM_TYPE_PREFIX.length);
}

// ---- decoding ------------------------------------------------------------------------------

export class DecodeError extends Error {
  constructor(
    readonly at: string,
    readonly expected: string,
  ) {
    super(`${at}: expected ${expected}`);
    this.name = "DecodeError";
  }
}

export type Decoder<T> = (v: unknown, at?: string) => T;

type Fields = Record<string, unknown>;

function record(v: unknown, at: string): Fields {
  if (typeof v !== "object" || v === null || Array.isArray(v)) throw new DecodeError(at, "an object");
  return v as Fields;
}

function str(v: unknown, at: string): string {
  if (typeof v !== "string") throw new DecodeError(at, "a string");
  return v;
}

function num(v: unknown, at: string): number {
  if (typeof v !== "number" || !Number.isFinite(v)) throw new DecodeError(at, "a number");
  return v;
}

function int(v: unknown, at: string): number {
  if (!Number.isInteger(v)) throw new DecodeError(at, "a whole number");
  return v as number;
}

function bool(v: unknown, at: string): boolean {
  if (typeof v !== "boolean") throw new DecodeError(at, "true or false");
  return v;
}

function apiVersion(v: unknown, at: string): 1 {
  if (v !== API_VERSION) throw new DecodeError(at, `api_version ${API_VERSION}`);
  return API_VERSION;
}

function nullable<T>(d: (v: unknown, at: string) => T, v: unknown, at: string): T | null {
  return v === null ? null : d(v, at);
}

function list<T>(d: (v: unknown, at: string) => T, v: unknown, at: string): T[] {
  if (!Array.isArray(v)) throw new DecodeError(at, "an array");
  return v.map((x, i) => d(x, `${at}[${i}]`));
}

function strings(v: unknown, at: string): string[] {
  return list(str, v, at);
}

function stringMap(v: unknown, at: string): Record<string, string> {
  const o = record(v, at);
  const out: Record<string, string> = {};
  for (const [k, x] of Object.entries(o)) out[k] = str(x, `${at}.${k}`);
  return out;
}

function anyMap(v: unknown, at: string): Record<string, unknown> {
  return { ...record(v, at) };
}

/**
 * optional reads the optional fields of o into out, each through its decoder, and leaves a field
 * absent when o does not hold it.
 */
function optional<T extends object>(out: T, o: Fields, at: string, decoders: { [K in keyof T]?: (v: unknown, at: string) => T[K] }): T {
  for (const key of Object.keys(decoders) as (keyof T & string)[]) {
    const v = o[key];
    if (v !== undefined) out[key] = decoders[key]!(v, `${at}.${key}`);
  }
  return out;
}

export const decodeMeta: Decoder<Meta> = (v, at = "meta") => {
  const o = record(v, at);
  if (o.product !== "rewynd") throw new DecodeError(`${at}.product`, '"rewynd"');
  const otlp = record(o.otlp, `${at}.otlp`);
  return {
    api_version: apiVersion(o.api_version, `${at}.api_version`),
    product: "rewynd",
    version: str(o.version, `${at}.version`),
    build_id: str(o.build_id, `${at}.build_id`),
    schema_version: int(o.schema_version, `${at}.schema_version`),
    db_path: str(o.db_path, `${at}.db_path`),
    capacity: int(o.capacity, `${at}.capacity`),
    ui_url: str(o.ui_url, `${at}.ui_url`),
    otlp: { http: str(otlp.http, `${at}.otlp.http`), grpc: nullable(str, otlp.grpc, `${at}.otlp.grpc`) },
    token: str(o.token, `${at}.token`),
  };
};

export const decodeHead: Decoder<Head> = (v, at = "head") => {
  const o = record(v, at);
  return {
    api_version: apiVersion(o.api_version, `${at}.api_version`),
    build_id: str(o.build_id, `${at}.build_id`),
    db_id: str(o.db_id, `${at}.db_id`),
    ingest_seq: int(o.ingest_seq, `${at}.ingest_seq`),
    clear_epoch: int(o.clear_epoch, `${at}.clear_epoch`),
    count: int(o.count, `${at}.count`),
    capacity: int(o.capacity, `${at}.capacity`),
    oldest_started_at: nullable(int, o.oldest_started_at, `${at}.oldest_started_at`),
    newest_started_at: nullable(int, o.newest_started_at, `${at}.newest_started_at`),
    cursor: str(o.cursor, `${at}.cursor`),
  };
};

function decodeCounts(v: unknown, at: string): Counts {
  const o = record(v, at);
  return {
    queries: int(o.queries, `${at}.queries`),
    outbound: int(o.outbound, `${at}.outbound`),
    logs: int(o.logs, `${at}.logs`),
    exceptions: int(o.exceptions, `${at}.exceptions`),
  };
}

function decodePayload(v: unknown, at: string): HTTPPayload {
  return optional<HTTPPayload>({}, record(v, at), at, {
    headers: stringMap,
    query: stringMap,
    body: str,
    content_type: str,
    bytes: int,
    truncated: bool,
  });
}

function decodeSpan(v: unknown, at: string): Span {
  const o = record(v, at);
  return optional<Span>(
    {
      span_id: str(o.span_id, `${at}.span_id`),
      trace_id: str(o.trace_id, `${at}.trace_id`),
      request_id: str(o.request_id, `${at}.request_id`),
      name: str(o.name, `${at}.name`),
      type: str(o.type, `${at}.type`),
      started_at: int(o.started_at, `${at}.started_at`),
      ended_at: int(o.ended_at, `${at}.ended_at`),
      duration_ms: num(o.duration_ms, `${at}.duration_ms`),
    },
    o,
    at,
    { parent_span_id: str, service: str, status: str, attributes: anyMap },
  );
}

function decodeQueryParam(v: unknown, at: string): QueryParam {
  const o = record(v, at);
  return { key: str(o.key, `${at}.key`), value: str(o.value, `${at}.value`) };
}

function decodeQuery(v: unknown, at: string): Query {
  const o = record(v, at);
  return optional<Query>(
    {
      span_id: str(o.span_id, `${at}.span_id`),
      request_id: str(o.request_id, `${at}.request_id`),
      statement: str(o.statement, `${at}.statement`),
      statement_normalized: str(o.statement_normalized, `${at}.statement_normalized`),
      duration_ms: num(o.duration_ms, `${at}.duration_ms`),
      started_at: int(o.started_at, `${at}.started_at`),
    },
    o,
    at,
    { service: str, db_system: str, error: bool, params: (x, a) => list(decodeQueryParam, x, a) },
  );
}

function decodeOutbound(v: unknown, at: string): Outbound {
  const o = record(v, at);
  return optional<Outbound>(
    {
      span_id: str(o.span_id, `${at}.span_id`),
      request_id: str(o.request_id, `${at}.request_id`),
      url: str(o.url, `${at}.url`),
      duration_ms: num(o.duration_ms, `${at}.duration_ms`),
      started_at: int(o.started_at, `${at}.started_at`),
    },
    o,
    at,
    { service: str, method: str, status_code: int, error: bool },
  );
}

function decodeLog(v: unknown, at: string): Log {
  const o = record(v, at);
  return optional<Log>(
    { id: str(o.id, `${at}.id`), at: int(o.at, `${at}.at`), message: str(o.message, `${at}.message`) },
    o,
    at,
    { request_id: str, service: str, trace_id: str, span_id: str, level: str, source: str, attributes: anyMap },
  );
}

function decodeException(v: unknown, at: string): Exception {
  const o = record(v, at);
  return optional<Exception>(
    { id: str(o.id, `${at}.id`), message: str(o.message, `${at}.message`), at: int(o.at, `${at}.at`) },
    o,
    at,
    { request_id: str, span_id: str, type: str, stack: str },
  );
}

function decodeDetection(v: unknown, at: string): Detection {
  const o = record(v, at);
  return optional<Detection>(
    {
      type: str(o.type, `${at}.type`),
      severity: str(o.severity, `${at}.severity`),
      title: str(o.title, `${at}.title`),
      summary: str(o.summary, `${at}.summary`),
    },
    o,
    at,
    { id: str, request_id: str, evidence: anyMap, suggestion: str },
  );
}

export const decodeModelRequest: Decoder<ModelRequest> = (v, at = "request") => {
  const o = record(v, at);
  return optional<ModelRequest>(
    {
      id: str(o.id, `${at}.id`),
      schema_version: int(o.schema_version, `${at}.schema_version`),
      trace_id: str(o.trace_id, `${at}.trace_id`),
      method: str(o.method, `${at}.method`),
      path: str(o.path, `${at}.path`),
      status_code: int(o.status_code, `${at}.status_code`),
      started_at: int(o.started_at, `${at}.started_at`),
      ended_at: int(o.ended_at, `${at}.ended_at`),
      duration_ms: num(o.duration_ms, `${at}.duration_ms`),
      error: bool(o.error, `${at}.error`),
      counts: decodeCounts(o.counts, `${at}.counts`),
    },
    o,
    at,
    {
      service: str,
      kind: str,
      route: str,
      detections: (x, a) => list(decodeDetection, x, a),
      request: decodePayload,
      response: decodePayload,
      spans: (x, a) => list(decodeSpan, x, a),
      queries: (x, a) => list(decodeQuery, x, a),
      outbound: (x, a) => list(decodeOutbound, x, a),
      logs: (x, a) => list(decodeLog, x, a),
      exceptions: (x, a) => list(decodeException, x, a),
    },
  );
};

function decodeItem(v: unknown, at: string): Item {
  const o = record(v, at);
  return {
    short_id: str(o.short_id, `${at}.short_id`),
    updated_seq: int(o.updated_seq, `${at}.updated_seq`),
    request: decodeModelRequest(o.request, `${at}.request`),
  };
}

export const decodeRequestPage: Decoder<RequestPage> = (v, at = "page") => {
  const o = record(v, at);
  const out = optional<RequestPage>(
    {
      api_version: apiVersion(o.api_version, `${at}.api_version`),
      items: list(decodeItem, o.items, `${at}.items`),
      next_before: nullable(str, o.next_before, `${at}.next_before`),
    },
    o,
    at,
    { unmatched_ids: strings },
  );
  if (o.reset !== undefined) {
    if (o.reset !== true) throw new DecodeError(`${at}.reset`, "true");
    out.reset = true;
  }
  return out;
};

function decodeServiceCount(v: unknown, at: string): ServiceCount {
  const o = record(v, at);
  return { name: str(o.name, `${at}.name`), requests: int(o.requests, `${at}.requests`) };
}

export const decodeServices: Decoder<Services> = (v, at = "services") => {
  const o = record(v, at);
  return {
    api_version: apiVersion(o.api_version, `${at}.api_version`),
    services: list(decodeServiceCount, o.services, `${at}.services`),
  };
};

/** POST /api/v1/clear: the whole buffer was cleared; clear_epoch is the head's after the clear, cursor the head's before it. */
export type ClearResult = { api_version: 1; cleared: true; clear_epoch: number; cursor: string };

export const decodeClearResult: Decoder<ClearResult> = (v, at = "clear") => {
  const o = record(v, at);
  if (o.cleared !== true) throw new DecodeError(`${at}.cleared`, "true");
  return {
    api_version: apiVersion(o.api_version, `${at}.api_version`),
    cleared: true,
    clear_epoch: int(o.clear_epoch, `${at}.clear_epoch`),
    cursor: str(o.cursor, `${at}.cursor`),
  };
};

function decodeDiagProblem(v: unknown, at: string): DiagProblem {
  const o = record(v, at);
  return optional<DiagProblem>({ type: str(o.type, `${at}.type`), summary: str(o.summary, `${at}.summary`) }, o, at, {
    suggestion: str,
  });
}

/**
 * The detail's problems are diag.Diagnose's list as `rewynd diagnose --json` prints it, which is
 * null, not [], when there are none; the page holds them as [] either way.
 */
export const decodeRequestDetail: Decoder<RequestDetail> = (v, at = "detail") => {
  const o = record(v, at);
  return {
    api_version: apiVersion(o.api_version, `${at}.api_version`),
    short_id: str(o.short_id, `${at}.short_id`),
    updated_seq: int(o.updated_seq, `${at}.updated_seq`),
    request: decodeModelRequest(o.request, `${at}.request`),
    problems: o.problems === null ? [] : list(decodeDiagProblem, o.problems, `${at}.problems`),
  };
};

export const decodeScope: Decoder<Scope> = (v, at = "scope") =>
  optional<Scope>({}, record(v, at), at, { services: strings, last: int });

function decodePercentiles(v: unknown, at: string): Percentiles {
  const o = record(v, at);
  return {
    p50_ms: num(o.p50_ms, `${at}.p50_ms`),
    p95_ms: num(o.p95_ms, `${at}.p95_ms`),
    p99_ms: num(o.p99_ms, `${at}.p99_ms`),
    max_ms: num(o.max_ms, `${at}.max_ms`),
  };
}

function decodeEndpoint(v: unknown, at: string): Endpoint {
  const o = record(v, at);
  return optional<Endpoint>(
    {
      method: str(o.method, `${at}.method`),
      route: str(o.route, `${at}.route`),
      count: int(o.count, `${at}.count`),
      errors: int(o.errors, `${at}.errors`),
      error_rate: num(o.error_rate, `${at}.error_rate`),
      p95_ms: num(o.p95_ms, `${at}.p95_ms`),
      max_ms: num(o.max_ms, `${at}.max_ms`),
    },
    o,
    at,
    { service: str, n_plus_one: bool },
  );
}

export const decodeStats: Decoder<Stats> = (v, at = "stats") => {
  const o = record(v, at);
  return {
    total: int(o.total, `${at}.total`),
    window_ms: num(o.window_ms, `${at}.window_ms`),
    req_per_sec: num(o.req_per_sec, `${at}.req_per_sec`),
    errors: int(o.errors, `${at}.errors`),
    error_rate: num(o.error_rate, `${at}.error_rate`),
    server_errors_5xx: int(o.server_errors_5xx, `${at}.server_errors_5xx`),
    client_errors_4xx: int(o.client_errors_4xx, `${at}.client_errors_4xx`),
    failed_jobs: int(o.failed_jobs, `${at}.failed_jobs`),
    n_plus_one: int(o.n_plus_one, `${at}.n_plus_one`),
    slow: int(o.slow, `${at}.slow`),
    latency: decodePercentiles(o.latency, `${at}.latency`),
    endpoints: list(decodeEndpoint, o.endpoints, `${at}.endpoints`),
  };
};

function decodeMaxRequestID(v: unknown, at: string): MaxRequestID {
  const o = record(v, at);
  return optional<MaxRequestID>(
    { method: str(o.method, `${at}.method`), route: str(o.route, `${at}.route`), id: str(o.id, `${at}.id`) },
    o,
    at,
    { service: str },
  );
}

function decodeLatencyHistogram(v: unknown, at: string): LatencyHistogram {
  const o = record(v, at);
  const buckets = list(int, o.buckets, `${at}.buckets`);
  if (buckets.length !== HISTOGRAM_BUCKETS || buckets.some((n) => n < 0)) throw new DecodeError(`${at}.buckets`, `${HISTOGRAM_BUCKETS} counts`);
  const p95 = int(o.p95_bucket, `${at}.p95_bucket`);
  if (p95 < 0 || p95 >= HISTOGRAM_BUCKETS) throw new DecodeError(`${at}.p95_bucket`, `a bucket from 0 to ${HISTOGRAM_BUCKETS - 1}`);
  return { buckets, p95_bucket: p95 };
}

export const decodeStatsResponse: Decoder<StatsResponse> = (v, at = "stats_response") => {
  const o = record(v, at);
  return {
    api_version: apiVersion(o.api_version, `${at}.api_version`),
    scope: decodeScope(o.scope, `${at}.scope`),
    split_by_service: bool(o.split_by_service, `${at}.split_by_service`),
    compute_ms: num(o.compute_ms, `${at}.compute_ms`),
    stats: decodeStats(o.stats, `${at}.stats`),
    latency_histogram: decodeLatencyHistogram(o.latency_histogram, `${at}.latency_histogram`),
    max_request_ids: list(decodeMaxRequestID, o.max_request_ids, `${at}.max_request_ids`),
  };
};

export const decodeBaselineInfo: Decoder<BaselineInfo> = (v, at = "baseline") => {
  const o = record(v, at);
  return {
    name: str(o.name, `${at}.name`),
    saved_at: str(o.saved_at, `${at}.saved_at`),
    scope: nullable(decodeScope, o.scope, `${at}.scope`),
    readable: bool(o.readable, `${at}.readable`),
    writable: bool(o.writable, `${at}.writable`),
  };
};

export const decodeBaselines: Decoder<Baselines> = (v, at = "baselines") => {
  const o = record(v, at);
  return { api_version: apiVersion(o.api_version, `${at}.api_version`), baselines: list(decodeBaselineInfo, o.baselines, `${at}.baselines`) };
};

export const decodeSavedBaseline: Decoder<SavedBaseline> = (v, at = "saved") => {
  const o = record(v, at);
  return { api_version: apiVersion(o.api_version, `${at}.api_version`), ...decodeBaselineInfo(o, at) };
};

function decodeEndpointDelta(v: unknown, at: string): EndpointDelta {
  const o = record(v, at);
  return optional<EndpointDelta>(
    {
      method: str(o.method, `${at}.method`),
      route: str(o.route, `${at}.route`),
      base_p95_ms: num(o.base_p95_ms, `${at}.base_p95_ms`),
      cur_p95_ms: num(o.cur_p95_ms, `${at}.cur_p95_ms`),
      base_error_rate: num(o.base_error_rate, `${at}.base_error_rate`),
      cur_error_rate: num(o.cur_error_rate, `${at}.cur_error_rate`),
    },
    o,
    at,
    { service: str, new: bool, gone: bool },
  );
}

export const decodeStatsDiff: Decoder<StatsDiff> = (v, at = "diff") => {
  const o = record(v, at);
  return {
    base: decodeStats(o.base, `${at}.base`),
    cur: decodeStats(o.cur, `${at}.cur`),
    endpoints: list(decodeEndpointDelta, o.endpoints, `${at}.endpoints`),
  };
};

export const decodeCompareResponse: Decoder<CompareResponse> = (v, at = "compare") => {
  const o = record(v, at);
  return {
    api_version: apiVersion(o.api_version, `${at}.api_version`),
    baseline: decodeBaselineInfo(o.baseline, `${at}.baseline`),
    current_scope: decodeScope(o.current_scope, `${at}.current_scope`),
    scope_mismatch: bool(o.scope_mismatch, `${at}.scope_mismatch`),
    diff: decodeStatsDiff(o.diff, `${at}.diff`),
  };
};

function decodeCandidate(v: unknown, at: string): AmbiguousCandidate {
  const o = record(v, at);
  return {
    short_id: str(o.short_id, `${at}.short_id`),
    method: str(o.method, `${at}.method`),
    path: str(o.path, `${at}.path`),
    status_code: int(o.status_code, `${at}.status_code`),
    started_at: int(o.started_at, `${at}.started_at`),
  };
}

export const decodeProblem: Decoder<Problem> = (v, at = "problem") => {
  const o = record(v, at);
  const type = str(o.type, `${at}.type`);
  if (!type.startsWith(PROBLEM_TYPE_PREFIX)) throw new DecodeError(`${at}.type`, `a ${PROBLEM_TYPE_PREFIX}<slug> type`);
  const out = optional<Problem>(
    { type, title: str(o.title, `${at}.title`), status: int(o.status, `${at}.status`), detail: str(o.detail, `${at}.detail`) },
    o,
    at,
    { param: str, db_path: str, id: str, name: str, candidates: (x, a) => list(decodeCandidate, x, a) },
  );
  if (o.api_version !== undefined) out.api_version = apiVersion(o.api_version, `${at}.api_version`);
  return out;
};

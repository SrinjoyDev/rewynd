// The read API client (Technical Design §6.1): JSON over same-origin fetch under /api/v1.
//
// The mutation token from GET /api/v1/meta is held in this module's memory only. It is sent as the
// X-Rewynd-Token header on POST and DELETE and nowhere else: never in a URL, never in localStorage or
// sessionStorage, never on a GET (threat T14). Paths must be the API's own absolute paths, so no
// request, and no token, can leave the dashboard's origin. Errors are typed: a Problem Details body
// (application/problem+json) becomes an ApiError carrying the decoded Problem.

import { decodeMeta, decodeProblem, DecodeError, type Decoder, type Meta, type Problem } from "./types.ts";

export const TOKEN_HEADER = "X-Rewynd-Token";

/** Why a call failed: the server answered with an error, the network failed, or the answer did not fit the contract. */
export type ApiErrorKind = "http" | "network" | "decode";

export class ApiError extends Error {
  constructor(
    readonly kind: ApiErrorKind,
    message: string,
    readonly status: number | null = null,
    readonly problem: Problem | null = null,
  ) {
    super(message);
    this.name = "ApiError";
  }
}

export type RequestOptions = { signal?: AbortSignal };

let token: string | null = null;

/** setToken sets the mutation token that meta returned; null forgets it. */
export function setToken(t: string | null): void {
  token = t;
}

/** loadMeta reads the boot document and keeps its token for mutations. */
export async function loadMeta(options: RequestOptions = {}): Promise<Meta> {
  const meta = await get("/api/v1/meta", decodeMeta, options);
  setToken(meta.token);
  return meta;
}

export function get<T>(path: string, decode: Decoder<T>, options: RequestOptions = {}): Promise<T> {
  return send("GET", path, undefined, decode, options) as Promise<T>;
}

/** What a conditional GET answered: the value and its version, or that the page already holds that version. */
export type Versioned<T> = { notModified: false; value: T; etag: string | null } | { notModified: true };

/**
 * getIfChanged is a GET that sends If-None-Match when the page holds a version (etag), and reports
 * a 304 as notModified instead of an error: the detail's refresh (Technical Design §5.9).
 */
export async function getIfChanged<T>(path: string, decode: Decoder<T>, etag: string | null, options: RequestOptions = {}): Promise<Versioned<T>> {
  let version: string | null = null;
  const value = await send("GET", path, undefined, decode, options, etag, (res) => (version = res.headers.get("ETag")));
  return value === NOT_MODIFIED ? { notModified: true } : { notModified: false, value: value as T, etag: version };
}

const NOT_MODIFIED = Symbol("not modified");

/**
 * getRaw is a GET whose body the page keeps as the core sent it, never decoded: the bytes of
 * `rewynd show --json` (?format=cli) and of the HTML export, which are copied and saved as they are
 * (TD-19, REQ-051, REQ-052). A refusal is an ApiError, as for every other call.
 */
export async function getRaw(path: string, options: RequestOptions = {}): Promise<Response> {
  checkPath(path);
  const init: RequestInit = { method: "GET", credentials: "same-origin", cache: "no-store", redirect: "error" };
  if (options.signal) init.signal = options.signal;
  let res: Response;
  try {
    res = await fetch(path, init);
  } catch (err) {
    throw new ApiError("network", `GET ${path}: ${errorText(err)}`);
  }
  if (!res.ok) throw await httpError("GET", path, res);
  return res;
}

export function post<T>(path: string, body: unknown, decode: Decoder<T>, options: RequestOptions = {}): Promise<T> {
  return send("POST", path, body, decode, options) as Promise<T>;
}

export async function del(path: string, options: RequestOptions = {}): Promise<void> {
  await send("DELETE", path, undefined, null, options);
}

// An API path: /api/v1/ then path characters, with no scheme, host, backslash or "//", so fetch
// can only resolve it against the page's own origin.
const apiPath = /^\/api\/v1\/[A-Za-z0-9\-._~%!$&'()*+,;=:@/?]*$/;

function checkPath(path: string): void {
  if (!apiPath.test(path) || path.includes("//")) throw new ApiError("network", `not a dashboard API path: ${JSON.stringify(path)}`);
}

async function send<T>(
  method: "GET" | "POST" | "DELETE",
  path: string,
  body: unknown,
  decode: Decoder<T> | null,
  options: RequestOptions,
  ifNoneMatch: string | null = null,
  onResponse?: (res: Response) => void,
): Promise<T | typeof NOT_MODIFIED> {
  checkPath(path);
  const headers: Record<string, string> = { Accept: "application/json" };
  // With cache "no-store" the browser keeps no copy, so a 304 to the page's own If-None-Match comes back as it is.
  if (ifNoneMatch !== null) headers["If-None-Match"] = ifNoneMatch;
  const init: RequestInit = { method, headers, credentials: "same-origin", cache: "no-store", redirect: "error" };
  if (options.signal) init.signal = options.signal;
  if (method !== "GET") {
    if (token === null) throw new ApiError("network", `${method} ${path}: no mutation token yet; meta has not loaded`);
    headers[TOKEN_HEADER] = token;
  }
  if (method === "POST") {
    headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body ?? {});
  }

  let res: Response;
  try {
    res = await fetch(path, init);
  } catch (err) {
    throw new ApiError("network", `${method} ${path}: ${errorText(err)}`);
  }

  if (res.status === 304 && ifNoneMatch !== null) return NOT_MODIFIED;
  if (!res.ok) throw await httpError(method, path, res);
  onResponse?.(res);
  if (decode === null || res.status === 204) return undefined as T;
  let value: unknown;
  try {
    value = await res.json();
  } catch (err) {
    throw new ApiError("decode", `${method} ${path}: the answer is not JSON: ${errorText(err)}`, res.status);
  }
  try {
    return decode(value);
  } catch (err) {
    if (err instanceof DecodeError) throw new ApiError("decode", `${method} ${path}: ${err.message}`, res.status);
    throw err;
  }
}

async function httpError(method: string, path: string, res: Response): Promise<ApiError> {
  const type = res.headers.get("Content-Type") ?? "";
  if (type.split(";")[0]!.trim().toLowerCase() === "application/problem+json") {
    try {
      const problem = decodeProblem(await res.json());
      return new ApiError("http", problem.detail, res.status, problem);
    } catch {
      // Not a Problem after all: fall through to the status alone.
    }
  }
  return new ApiError("http", `${method} ${path} answered ${res.status}`, res.status);
}

/**
 * reasonOf is why a call failed, as a message names it after "Not cleared:" or "Not copied:": the
 * core's one-line reason (Problem Details never end in a full stop), or that it did not answer.
 */
export function reasonOf(err: unknown): string {
  return err instanceof ApiError && err.kind === "http" ? err.message.replace(/[.\s]+$/, "") : "the core did not answer";
}

function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

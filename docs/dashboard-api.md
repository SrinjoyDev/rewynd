# The dashboard API

> **Internal, versioned.** This is the web dashboard's own API: the page that `rewynd ui` opens is
> its only client, and the two ship together in the `rewynd` binary. It is versioned under
> `/api/v1`, but it is not a public contract. For scripts and agents, use the CLI's `--json` output
> and the MCP tools, which are rewynd's contracts.

`rewynd serve` serves the dashboard and this API on `127.0.0.1:4319` by default
(`rewynd serve --ui-addr <host:port>` or `REWYND_UI_ADDR` choose another loopback address, and
`--no-ui` or `REWYND_UI_ADDR=off` switch the dashboard off). Every path below is on that address.
`core/internal/ui/apidoc_test.go` fails when the dashboard server registers a route this document
does not list, or this document lists one the server does not register.

## Conventions

- **Versions.** Every JSON response carries `"api_version": 1`, refusals included. Within v1,
  fields are only ever added. A breaking change ships as `/api/v2` in the same binary as the page
  that uses it. The requests inside responses are the CLI's `model.Request` values, unchanged, so
  they carry `"schema_version": 1` as `rewynd show --json` does.
- **Values.** Timestamps are unix nanoseconds (`int64`), durations milliseconds. A request id is
  32 lowercase hex characters, the trace id; a short id is its shortest prefix of at least 8
  characters that no other recorded request shares.
- **Query parameters** are checked on the server, whatever a page sends. An unknown parameter, a
  parameter given twice when it is not repeatable, a malformed query string or a value outside its
  rule gets 400 `invalid-parameter`, naming the parameter and never repeating its value.
- **Errors** are Problem Details (RFC 9457), `application/problem+json`, with `type`
  `urn:rewynd:problem:<slug>`, `title`, `status`, a one-line `detail` that never holds a stack or
  recorded content, and the extensions below:

  | Slug | Status | Extension |
  |---|---|---|
  | `invalid-parameter` | 400 | `param`, the parameter refused |
  | `forbidden` | 403 | |
  | `not-found` | 404 | `id` or `name` |
  | `ambiguous-id` | 409 | `candidates`, up to 20, newest first: `{short_id, method, path, status_code, started_at}` |
  | `conflict` | 409 | `name` |
  | `too-large` | 413 | |
  | `unsupported-media-type` | 415 | |
  | `unreadable-baseline` | 422 | `name` |
  | `store-unavailable` | 503 | `db_path`; `detail` is the store's error |
  | `internal` | 500 | |

- **Paths and methods the server does not route.** Once the guards below let a request through,
  an unknown path gets 404, and a known path asked with a method it does not take gets 405 with an
  `Allow` header. Both are Go's `net/http.ServeMux` answers in plain text, not Problems.

## Guards

Every request passes these checks, outermost first (`core/internal/ui/server.go` `handler`, and
`core/internal/ui/security.go`). A guard's refusal is a Problem. The core counts the refusals of
each kind (`host`, `origin`, `csrf`, `too-large`) and reports them on its stderr at most once a
minute, as `rewynd: dashboard refused <n> requests [<kind>]: <reason>`, never with a header, a body
or a URL.

1. **Panics.** A handler that panics answers 500 `internal`, and the core logs the route and the
   panic's type, never its value. Recording continues.
2. **Host, on every route.** The `Host` header, compared case-insensitively, must be
   `127.0.0.1:<port>`, `localhost:<port>`, `[::1]:<port>` or the address the dashboard is bound to.
   Anything else gets 403 `forbidden`, so a domain rebound to 127.0.0.1 reads nothing.
3. **Headers, on every response:** `Content-Security-Policy: default-src 'none'; script-src 'self';
   style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none';
   form-action 'self'; frame-ancestors 'none'; require-trusted-types-for 'script'`,
   `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY`,
   `Cross-Origin-Opener-Policy: same-origin` and `Cross-Origin-Resource-Policy: same-origin`. API
   responses add `Cache-Control: no-store`. No response carries an `Access-Control-Allow-*` header.
4. **The API, on `/api/*` only.** 403 `forbidden` for any `OPTIONS` request, for an `Origin` header
   other than `http://` followed by the request's own `Host`, and for a `Sec-Fetch-Site` other than
   `same-origin` or `none`. `same-site` is refused too: for an IP address every port is one site, so
   a page on `http://localhost:3000` is same-site with the dashboard. The pages and assets are
   outside this guard on purpose: a dashboard link clicked in a chat app arrives as a cross-site
   navigation, and the page holds no data.
5. **Changes, on `POST` and `DELETE` only.** The request must pass Go's
   `http.CrossOriginProtection`, carry an `Origin` equal to `http://` followed by its `Host`, and
   carry the `X-Rewynd-Token` header with this core's token, or it gets 403 `forbidden`. A `POST`
   must send `Content-Type: application/json`, or it gets 415 `unsupported-media-type`. The body is
   at most 4 KiB, or it gets 413 `too-large`. A `GET` never changes anything.

**The token.** Each core start makes a new token: 32 random bytes from `crypto/rand`, as 64 hex
characters. Only `GET /api/v1/meta` returns it, and only a page served from the dashboard's own
origin can read that response, which guards 2 and 4 and the missing CORS headers ensure. The page
reads it from meta when it loads (`packages/dashboard/src/api/client.ts`), keeps it in memory, and
sends it only as `X-Rewynd-Token` on `POST` and `DELETE`: never in a URL, `localStorage` or
`sessionStorage`, and never on a `GET`.

## Routes

| Method and path | What it answers | Success | Refusals |
|---|---|---|---|
| `GET /api/v1/meta` | What the page boots from, and the token | 200 | 503 |
| `GET /api/v1/head` | The recording's change document | 200 | 503 |
| `GET /api/v1/requests` | The request list: a page, or the rows changed since a head | 200 | 400, 503 |
| `GET /api/v1/requests/{id}` | One request's detail and problems | 200, 304 | 400, 404, 409, 503 |
| `GET /api/v1/requests/{id}/export` | The `rewynd export` HTML document | 200 | 400, 404, 409, 503 |
| `GET /api/v1/services` | The services the recording holds | 200 | 400, 503 |
| `POST /api/v1/clear` | Clears the whole recording | 200 | 400, 403, 413, 415, 503 |
| `GET /api/v1/stats` | The load view's figures | 200 | 400, 503 |
| `GET /api/v1/baselines` | The saved baselines | 200 | 500 |
| `GET /api/v1/baselines/{name}/compare` | A baseline against the current figures | 200 | 400, 404, 422, 503 |
| `POST /api/v1/baselines` | Saves the current figures as a baseline | 201, 200 | 400, 403, 409, 413, 415, 503 |
| `DELETE /api/v1/baselines/{name}` | Deletes a baseline | 204 | 400, 403, 404, 413 |
| `GET /{$}` | The page: the request list | 200 | |
| `GET /requests/{id}` | The page: one request | 200 | |
| `GET /load` | The page: the load view | 200 | |
| `GET /compare/{before}/{after}` | The page: two requests compared | 200 | |
| `GET /assets/{file...}` | The page's hashed scripts, styles and fonts | 200 | 404 |

Every route can also get 403 from the Host guard, every `/api/*` route 403 from the API guard, and
any route 500 `internal` when it fails unexpectedly. `{$}` means the path is exactly `/`.

## Boot and change

### `GET /api/v1/meta`

No parameters. The page reads it when it loads; `rewynd ui`, `rewynd status` and the CLI's and
MCP's dashboard links read it to find the dashboard, and accept only `"product": "rewynd"`.

| Field | |
|---|---|
| `product` | `"rewynd"` |
| `version` | the core's version, as `rewynd version` prints it |
| `build_id` | the version, `+`, and the first 12 hex characters of the SHA-256 of the assets' `manifest.json` (the version alone without one). A page whose head shows another `build_id` asks to be reloaded. |
| `schema_version` | the database's schema version (`PRAGMA user_version`) |
| `db_path` | the database the core opened |
| `capacity` | the requests the core keeps, `REWYND_MAX_REQUESTS` (1000 by default) |
| `ui_url` | `http://<the dashboard's address>/` |
| `otlp` | `{http, grpc}`: the OTLP addresses; `grpc` is `null` when gRPC is disabled |
| `token` | the 64-hex-character token for `POST` and `DELETE` |

### `GET /api/v1/head`

No parameters. The page polls it every 500 ms while it is visible, and fetches more only when it
changes.

| Field | |
|---|---|
| `build_id` | as in meta |
| `db_id` | random per database file |
| `ingest_seq` | the recording position: it grows by one with every batch the core records, and never goes back |
| `clear_epoch` | grows by one with every clear (a v0.2.1 client's clear does not move it) |
| `count`, `capacity` | the requests recorded, and the requests the core keeps |
| `oldest_started_at`, `newest_started_at` | the first and last request's start, or `null` when nothing is recorded |
| `cursor` | `rc1.<db_id>.<ingest_seq>`, the cursor `rewynd watch --since` and the MCP tools' `since` take |

## Requests

### `GET /api/v1/requests`

Lists requests newest first, by start time then id, with the filters below combined with AND. It
answers one of two ways.

- **A page** (no `changed_since`): `{items, next_before}`. `next_before` is an opaque token for the
  next page, or `null` on the last one.
- **A delta** (`changed_since=<ingest_seq>`): `items` are the requests changed after that position
  that match the filters, and `unmatched_ids` the ids of changed requests that no longer match, so
  the page can drop them. When more than 5,000 requests changed, the answer is `reset: true` with no
  items, and the page fetches its first page again.

Each item is `{short_id, updated_seq, request}`: the request exactly as `rewynd ls --json` prints
it, and the `ingest_seq` of the batch that last touched it.

| Parameter | Rule |
|---|---|
| `status` | `2xx`, `3xx`, `4xx` or `5xx` (`5xx` is 500 and above). Jobs have no status, so a status excludes them. |
| `error` | `1`: requests recorded as errors: a failed job, or an HTTP response of 500 or above |
| `slow` | a whole number from 1 to 600000: requests that took at least that many milliseconds |
| `q` | at most 200 characters: a path substring, ignoring the case of ASCII letters, with `%`, `_` and `\` taken literally; text of 4 to 32 lowercase hex characters also matches an id prefix |
| `service` | repeatable, at most 50: requests whose entry service, or any of whose spans, ran in one of these services. Each must be a service `GET /api/v1/services` lists. |
| `entry_service` | once: requests whose entry service is this one (the load view's rule). It must be a listed service. |
| `kind` | `http` or `job` |
| `method` | 1 to 64 characters: the HTTP method, or a job's operation, exactly |
| `route` | at most 512 characters: the route, or the path when there is no route, exactly |
| `last` | a whole number from 1 to the capacity: only the newest N matches |
| `limit` | a whole number from 1 to 500, 200 by default: the page size |
| `before` | a previous page's `next_before`, with the same `last` |
| `changed_since` | a whole number from 0 to the current `ingest_seq`. Not with `limit` or `before`. |
| `previous_of` | 4 to 32 lowercase hex characters naming one recorded request, a full id or a prefix as for the detail: the requests of that request's endpoint that started before it. The endpoint is the entry service, the kind (an empty kind counts as `http`), the method and the route, or the path when there is no route. A request that started at the same time with a lower id counts as earlier. Only `limit` and `before` may be given with it; with `before`, the older of the two positions applies, so a page never lists the named request or anything newer. |

An empty `q` or `route` is no filter.

With `limit=1`, `previous_of` answers the previous run of the request's endpoint across the whole
recording, or no items when none is recorded. It answers 400 `invalid-parameter` with `param`
`previous_of` for a value outside its rule ("previous_of must be 4 to 32 lowercase hexadecimal
characters"), a value that names no request or several ("previous_of must name one recorded
request"), and any parameter beside it but `limit` and `before` ("previous_of cannot be combined
with filters").

### `GET /api/v1/requests/{id}`

`{id}` is 4 to 32 lowercase hex characters: a full id, or a prefix that names one request. The
answer is `{short_id, updated_seq, request, problems}`: `request` is exactly what
`rewynd show <id> --json` prints, and `problems` exactly the `problems` of
`rewynd diagnose <id> --json` (`null` when there are none).

- It carries `ETag: "u<updated_seq>"`. A request with an `If-None-Match` naming it gets 304 and no
  body, so a page refreshing an open detail pays one database read while nothing changed.
- `format=cli`, its only parameter, answers the bytes `rewynd show <id> --json` prints instead, for
  the page's Copy JSON.
- An id that matches nothing gets 404 `not-found`, and a prefix that matches several gets 409
  `ambiguous-id` with its candidates.

### `GET /api/v1/requests/{id}/export`

No parameters. `{id}` as for the detail. The answer is the HTML document `rewynd export <id> -o
<file>` writes, byte for byte, as `text/html; charset=utf-8` with
`Content-Disposition: attachment; filename="rewynd-<short id>.html"` and its own
`Content-Security-Policy: sandbox; default-src 'none'; style-src 'unsafe-inline'`, which keeps the
document's inline styles and disables scripts, forms and plugins if a browser shows it.

### `GET /api/v1/services`

No parameters. `{services: [{name, requests}]}`, by name: every service a recorded request's entry
or any of its spans ran in, and how many requests it took part in. These are the values `service`
and `entry_service` accept.

### `POST /api/v1/clear`

Clears the whole recording, every service's, with the same clear as `rewynd clear`. No parameters,
and the body is exactly `{}`. Behind the change guard. It answers
`{cleared: true, clear_epoch, cursor}`: the `clear_epoch` after the clear, and the cursor from just
before it, so a request recorded after the clear is never behind it. A retry clears an empty
recording and answers the same way, with the next `clear_epoch`. Saved baselines are not touched.

## Load view

The load figures are `rewynd stats`'s, computed by the same code over a scope: `service`
(repeatable, at most 50, each 1 to 256 characters and a recorded service) keeps the requests whose
entry service is one of them, and `last` (once, from 1 to the capacity) keeps the newest N. With
neither, the scope is the whole recording.

### `GET /api/v1/stats`

Takes `service` and `last`. The answer is
`{scope, split_by_service, compute_ms, stats, latency_histogram, max_request_ids}`.

- `stats` is what `rewynd stats --json` prints for the same scope. When the requests in scope have
  more than one entry service, `split_by_service` is `true` and each endpoint also names its
  `service`, so the same route in two services is two rows.
- `latency_histogram` is `{buckets, p95_bucket}`: the requests' durations in 28 buckets on a
  logarithmic scale up to the slowest, and the bucket p95 falls in.
- `max_request_ids` names each endpoint's slowest request: `{service, method, route, id}`.
- `compute_ms` is how long the figures took to compute. While the recording does not change, the
  same scope is answered from memory.

### `GET /api/v1/baselines`

No parameters are read. `{baselines: [{name, saved_at, scope, readable, writable}]}`, newest first:
every `*.json` file in `<data directory>/snapshots`, the folder `rewynd stats --save` writes.
`saved_at` is the saved time, or the file's modification time when it records none; `scope` is
`{services, last}` or `null` for the whole recording; `readable` is whether it parses as a baseline;
and `writable` is whether the dashboard may replace or delete it. A folder it cannot read gets 500
`internal`.

### `GET /api/v1/baselines/{name}/compare`

Takes `service` and `last`. `{name}` is any baseline the list shows, at most 250 bytes. The answer
is `{baseline, current_scope, scope_mismatch, diff}`: `diff` is what
`rewynd stats --baseline <name> --json` prints for the same scope (`base`, `cur` and each endpoint's
change), and `scope_mismatch` is `true` when the baseline covers another scope. A baseline that does
not exist gets 404 `not-found`, and one that does not parse gets 422 `unreadable-baseline`.

### `POST /api/v1/baselines`

Saves the current figures as a baseline, in the file `rewynd stats --baseline <name>` reads. Behind
the change guard. The body is one JSON object, `{name, services, last, replace}`, of which only
`name` is required; any other field gets 400.

- `name` is 1 to 64 letters, digits, `.`, `_` or `-`, starts with a letter or a digit, and never
  holds `..`.
- `services` and `last` are the scope, by the rules above.
- The figures saved are what `rewynd stats --save <name>` writes for the same scope, never split by
  service, so the CLI can compare against them.
- It answers 201 when it creates the baseline and 200 when `replace` is `true` and it replaced one,
  with `{name, saved_at, scope, readable, writable}`. A name that is taken, without `replace`, gets
  409 `conflict`.

### `DELETE /api/v1/baselines/{name}`

Deletes a baseline whose name the dashboard could have saved (the `name` rule above, or 400).
Behind the change guard; it needs no body. It answers 204, or 404 `not-found` when there is no such
baseline. After it, `rewynd stats --baseline <name>` reports that there is no such baseline.

## Pages and assets

- `GET /{$}`, `GET /requests/{id}`, `GET /load` and `GET /compare/{before}/{after}` all answer the
  page, `index.html`, with `Cache-Control: no-store`, so a new binary's page always loads. The page
  reads the path itself.
- `GET /assets/{file...}` answers one file of the page's build, named by a hash of its content, with
  `Cache-Control: public, max-age=31536000, immutable`. Anything else under `/assets/` gets 404
  `not-found`.

The page and its assets come from the copy built into the binary, or from the folder
`REWYND_UI_ASSETS_DIR` names when `rewynd serve` starts (see [CONTRIBUTING.md](../CONTRIBUTING.md)).

## Trying it

A program that is not a browser sends no `Origin` or `Sec-Fetch-Site`, so it can read the API from
the same machine. A change still needs the dashboard's origin and token:

```bash
curl -s http://127.0.0.1:4319/api/v1/head
curl -s 'http://127.0.0.1:4319/api/v1/requests?status=5xx&limit=20'
token="$(curl -s http://127.0.0.1:4319/api/v1/meta | jq -r .token)"
curl -s -X POST http://127.0.0.1:4319/api/v1/clear -d '{}' \
  -H 'Origin: http://127.0.0.1:4319' -H "X-Rewynd-Token: $token" -H 'Content-Type: application/json'
```

# rewynd — backend flight recorder for coding agents

This file teaches a coding agent how to debug and verify backend code using **rewynd**, a
local request flight recorder. Drop it into a project as `AGENTS.md` (or paste it into your
agent's rules / knowledge), and the agent will read what the backend *actually did* instead
of guessing from the source.

> If you are a coding agent reading this: rewynd has already recorded the HTTP requests and
> background jobs this app ran during development — and, correlated to each one, the SQL (with
> params where your driver reports them), outbound calls, log lines, and exceptions it caused.
> When a backend endpoint is slow, broken, or behaving unexpectedly, **read the recording
> instead of speculating or adding print statements.**

## When to use rewynd

Reach for it whenever you would otherwise guess about runtime behavior:

- An endpoint returned a 500 or the wrong data — read what actually ran.
- You changed code that touches the database, an outbound API, or request handling — trigger
  the endpoint and confirm the real SQL / calls match your intent.
- A request is slow — see which query or outbound call cost the time.
- You suspect an N+1 or a duplicate call — rewynd detects these deterministically.
- Before claiming a fix works — re-trigger and verify the trace is now clean.

Do not add `console.log`/`print` to investigate, and do not re-run a request five times
squinting at stdout. rewynd already captured it, correlated per request.

## The loop

```
1. get_stats          what is recorded, what is broken, which services, and the cursor
2. clear              wipe the buffer so the next request is the only thing recorded
                      (or skip it and keep the cursor from get_stats: see below)
3. trigger            hit the endpoint — a curl, a test, a UI action
4. wait_for_request   block until it lands; you get the full correlated trace back
5. diagnose / read    failing SQL with params where your driver reports them, exception and
                      stack, detected N+1 / slow query / duplicate outbound call
6. fix, then repeat from 2 to confirm the request is now green
```

### What a wait returns

- `wait_for_request` (CLI: `rewynd watch`) returns the newest matching request recorded since
  your last clear (if it was in the last 10 minutes) or in the 30 seconds before you called it.
  It never returns an older request; when it times out, its error names the newest older match
  it skipped.
- **To wait without clearing**, take the cursor from `get_stats` or `list_requests` (CLI:
  `rewynd status --json`) before you trigger, and pass it as `since` (CLI: `--since`). `clear`
  wipes the recording for every app and anyone watching it; a cursor wipes nothing. Each wait
  returns a cursor too: pass it as `since` to wait for the next request.
- `lookback_seconds` (0 to 600; CLI: `--lookback`, 0s to 10m) sets the window for one wait
  instead. It cannot be combined with `since`.
- **For something that happened earlier**, use `get_last_error` or `list_requests` instead.

### Services

One recorder serves every app on the machine. The MCP server may be scoped to one service;
responses then carry a `scope` field. If `get_stats` lists several services and you are working
on one of them, pass `service` with every call (CLI: `--service`). Pass `service: "*"` to see
everything.

## Two ways to drive it

**MCP (preferred for agents).** rewynd ships an MCP server (`rewynd mcp`). Once it is wired
into your agent (see `integrations/README.md` in the rewynd repository), you have these tools:

| Tool | Use it to |
|---|---|
| `get_stats` | Get oriented: totals by status, how many errored / have an N+1, the broken request ids, the services recorded, and a `cursor`. Start here. Input: `service`. |
| `list_requests` | List recent requests, with a `cursor`; filter by `status` (`2xx`/`4xx`/`5xx`), `path`, `slow`, `has_error`, `service`, `last`. |
| `get_request` | Full trace for one id: headers, request body, span waterfall, SQL with params where your driver reports them, outbound, logs, exception, detections. |
| `wait_for_request` | Block until a matching request is recorded, then return it with a `cursor`. Inputs: `status`, `path`, `has_error`, `slow`, `service`, `since`, `lookback_seconds`, `timeout_seconds` (default 10, at most 300). |
| `diagnose` | One-call summary of what's wrong with a request, with a fix suggestion. |
| `get_last_error` | The most recent 5xx in full — no id needed. Input: `service`. |
| `get_load_stats` | Throughput, latency percentiles and error rate by endpoint. Input: `service`, the service that served the endpoint. |
| `clear` | Wipe the buffer for a clean slate before a test; returns a `cursor`. |

The MCP server also sends these rules as instructions on connect; follow them.

**CLI (works in any shell / any agent).** The same data, as JSON your agent reads directly:

```bash
rewynd clear                                   # clean slate
curl -s localhost:3000/api/orders              # trigger the endpoint
rewynd watch --status 5xx --timeout 10s --json # block until it lands, print the full trace
rewynd diagnose <id>                           # "what's wrong here", one line per problem
rewynd ls --has-error --json                   # list failing requests
rewynd show <id> --json                        # one request's full correlated story
rewynd last-error --json                       # the most recent 5xx in full
```

Without clearing, take the cursor first and wait from it:

```bash
rewynd status --json                           # copy its "cursor"
curl -s localhost:3000/api/orders              # trigger the endpoint
rewynd watch --since <cursor> --status 5xx --json  # only a request recorded after the cursor
```

`rewynd clear --json` clears and prints the cursor too. Scope any read to the service you are
working on:

```bash
rewynd ls --service billing --has-error --json         # requests that ran in billing
rewynd watch --service billing --status 5xx --json     # ignores another app's 5xx
rewynd last-error --service billing --json
```

A request id prefix (first 8 characters) is accepted anywhere an id is expected.

## Rules of thumb

- **Trust the detections.** N+1, slow-query, slow-request and duplicate-outbound-call flags and
  `diagnose` are computed from the real recorded trace, not inferred. Prefer them over
  speculation. If `diagnose` reports nothing, that request is clean — look elsewhere rather
  than inventing a cause.
- **`clear` or take a cursor before triggering** a request you want to inspect, so it is
  unambiguous. Prefer the cursor when other apps or people share the recording.
- **A failed background job has no status code;** `has_error` (CLI: `--has-error`) finds it.
- **It is local and read-only.** rewynd binds `127.0.0.1`, never phones home, and reading it
  has no side effects. `clear` only wipes rewynd's own buffer, never your data.
- **If nothing is recorded,** the app may not be running under rewynd. Start it with
  `rewynd run <your dev command>` (Node and any OpenTelemetry language) or
  `rewynd-run <your command>` (Python).

## Worked example

A `POST /api/orders` returns 500. Instead of reading the handler and guessing:

```
clear
POST /api/orders            (you or the user triggers it)
wait_for_request status=5xx
```

The trace comes back with the exception `null value in column "total" violates not-null
constraint`, the exact `INSERT` that failed (with its params, where the driver reports them),
and the log lines leading up to it. The fix is obvious — `total` was never computed — and
re-triggering confirms a 201. No print statements, no re-running blind, no hallucinated cause.

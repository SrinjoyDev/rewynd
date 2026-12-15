---
name: rewynd-backend-debugging
description: Use when debugging, verifying, or investigating backend runtime behavior — HTTP 500s, wrong responses, slow endpoints, suspected N+1 or duplicate queries or calls, "why did this request do that" — in a project running under rewynd. Reads the actual recorded request trace (SQL with params where the driver reports them, outbound calls, logs, exceptions, detections) instead of guessing from source or adding print statements.
---

# Debugging backends with rewynd

rewynd is a local flight recorder for the backend. It has already recorded the HTTP requests
and background jobs this app ran during development and, correlated to each one, the SQL (with
params where your driver reports them), outbound calls, log lines, and exceptions it caused.
**Read what actually happened — do not speculate from the source, and do not add
`console.log`/`print` to investigate.**

## When to use this skill

- An endpoint returned a 500 or the wrong data.
- You changed code touching the DB, an outbound call, or request handling and want to confirm
  the real runtime behavior matches your intent.
- A request is slow, or you suspect an N+1 / duplicate query or call.
- Before telling the user a fix works — re-trigger and confirm the trace is clean.

## The loop

1. **get_stats** — what is recorded, what is broken, which services, and the cursor.
2. **clear** the buffer so the next request is unambiguous (or skip it and keep the cursor).
3. **trigger** the endpoint (curl it, run the test, or ask the user to click it).
4. **wait_for_request** — it returns the full correlated trace once the request has landed.
5. **read / diagnose** — the failing SQL with params where your driver reports them, the
   exception and stack, any detected N+1, slow query or duplicate outbound call.
6. **fix** the code, then repeat from step 2 to confirm it is now green.

## What a wait returns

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

## Services

The MCP server may be scoped to one service; responses then carry a `scope` field. If
`get_stats` lists several services and you are working on one of them, pass `service` with
every call (CLI: `--service`). Pass `service: "*"` to see everything.

## How to drive it

**If the rewynd MCP server is connected** (tools `get_stats`, `get_load_stats`,
`list_requests`, `get_request`, `wait_for_request`, `diagnose`, `get_last_error`, `clear`):
prefer these tools. `wait_for_request` takes `status`, `path`, `has_error`, `slow`, `service`,
`since`, `lookback_seconds` and `timeout_seconds` (default 10, at most 300); `list_requests`
takes `status`, `path`, `slow`, `has_error`, `service` and `last`; `get_stats`,
`get_last_error` and `get_load_stats` take `service`. The server sends these rules as
instructions on connect — follow them.

**Otherwise use the CLI** (works in any shell):

```bash
rewynd clear                                   # clean slate
curl -s localhost:3000/api/orders              # trigger
rewynd watch --status 5xx --timeout 10s --json # block until it lands, print full trace
rewynd diagnose <id>                           # what's wrong, one line per problem
rewynd ls --has-error --json                   # list failing requests
rewynd show <id> --json                        # one request's full story
rewynd last-error --json                       # most recent 5xx, in full
```

Without clearing, and scoped to the service you are working on:

```bash
rewynd status --json                                       # copy its "cursor"
curl -s localhost:3000/api/orders                          # trigger
rewynd watch --since <cursor> --service billing --status 5xx --json
rewynd ls --service billing --has-error --json             # requests that ran in billing
```

A request id prefix (first 8 chars) works anywhere an id is expected.

## Rules

- **Trust the detections and `diagnose`** — N+1, slow query, slow request and duplicate
  outbound call are computed from the real trace, not inferred. If `diagnose` is empty, the
  request is clean; look elsewhere rather than inventing a cause.
- **`clear` or take a cursor before triggering** the request you want to inspect; prefer the
  cursor when other apps or people share the recording.
- A failed background job has no status code; `has_error` (CLI: `--has-error`) finds it.
- If nothing is recorded, the app is probably not running under rewynd — start it with
  `rewynd run <dev command>` (Node and any OpenTelemetry language) or `rewynd-run <command>`
  (Python).
- rewynd is local and read-only; `clear` only wipes rewynd's buffer, never your data.

## Setup (if rewynd is not yet wired in)

Install: `npm i -D @rewynd/cli` (Node) or `pip install rewynd` (Python), or
`curl -fsSL https://raw.githubusercontent.com/SrinjoyDev/rewynd/main/scripts/install.sh | sh`.

Connect the MCP server (run once in the project; add `--service <your-service>` after `mcp` to
scope it to one app):

```bash
claude mcp add rewynd -- rewynd mcp
```

Then run the app under rewynd (`rewynd run <dev command>`) so requests are recorded.

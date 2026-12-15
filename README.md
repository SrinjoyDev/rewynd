<p align="center">
  <img src="demo/banner.png" alt="rewynd — the flight recorder for your backend, for humans and the agents that debug with them" width="100%">
</p>

<p align="center">
  <a href="https://github.com/SrinjoyDev/rewynd/actions/workflows/ci.yml"><img src="https://github.com/SrinjoyDev/rewynd/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/SrinjoyDev/rewynd/releases/latest"><img src="https://img.shields.io/github/v/release/SrinjoyDev/rewynd?label=release" alt="Latest release"></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="MIT License"></a>
  <img src="https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white" alt="Go 1.25+">
  <img src="https://img.shields.io/badge/Node-20%20%7C%2022%20%7C%2024-339933?logo=node.js&logoColor=white" alt="Node 20 | 22 | 24">
  <img src="https://img.shields.io/badge/Python-3.10%E2%80%933.14-3776AB?logo=python&logoColor=white" alt="Python 3.10–3.14">
  <img src="https://img.shields.io/badge/PRs-welcome-brightgreen.svg" alt="PRs welcome">
</p>

**A zero-config, OTLP-native flight recorder for your backend.** It silently records every
request — and background job — your backend handles, with the database queries, outbound calls,
logs, and exceptions each one caused, **correlated per request**, during local development. You
— or your coding agent — see exactly what happened. No `console.log`, no re-running.

<p align="center">
  <img src="demo/tui.gif" alt="rewynd TUI — live requests with the N+1 waterfall" width="100%">
</p>

<p align="center"><sub>Above: the human view — click the broken request, see its whole story. Below: the same recording, driven by your coding agent.</sub></p>

<p align="center">
  <img src="demo/agent-loop.gif" alt="rewynd agent loop — clear, trigger, watch, diagnose" width="100%">
</p>

> Laravel Telescope, reborn for the terminal and language-agnostic — the first backend recorder
> your coding agent can actually drive. Works with any OpenTelemetry stack (Node, Python, Go,
> Ruby, Java, …); OpenTelemetry under the hood, zero config on top. Runs entirely on your machine.

> **Released and live.** The core, the **TUI**, the CLI, the agent loop, the **MCP server**,
> capture across **Node / Python / Go / Ruby / any OpenTelemetry language**, distributed
> traces, background jobs, and the load view all work today — install below. Stars and
> feedback welcome.

---

## Install

```bash
# npm (the CLI + the Node capture shim) — the command it installs is `rewynd`:
npm i -D @rewynd/cli

# …Python (the capture shim + `rewynd-run`):
pip install rewynd

# …or grab the binary directly (macOS / Linux):
curl -fsSL https://raw.githubusercontent.com/SrinjoyDev/rewynd/main/scripts/install.sh | sh

# …or with Go:
go install github.com/SrinjoyDev/rewynd/core/cmd/rewynd@latest
```

Windows binaries are on the [releases page](https://github.com/SrinjoyDev/rewynd/releases),
or build from source — see [CONTRIBUTING](./CONTRIBUTING.md).

> The npm package is **`@rewynd/cli`** (npm reserves the bare `rewynd` name); the installed
> command is still `rewynd`. Python is `pip install rewynd` then `rewynd-run <your command>`.

Runtimes: CI tests the Node shim on Node.js 20, 22 and 24 (22 and 24 on macOS and Windows), and
the Python launcher on Python 3.10 and 3.14, the oldest and newest the OpenTelemetry Python
packages support, on Linux, macOS and Windows.

## The problem

Frontend devs have the Chrome DevTools network tab. Backend devs have `print`. When an
endpoint is slow or broken, you sprinkle `console.log`, re-run the request five times, and
squint at which SQL fired. And coding agents have it worse — they write backend code and fly
blind, unable to see what it actually did.

rewynd is the network tab for your backend — for humans **and** agents.

## Quick start

```bash
# In your Node project (Express, Fastify, …), after installing (see Install above):
# run your normal dev command through rewynd — it auto-starts the recorder:
rewynd run npm run dev

# In another terminal:
rewynd tui                     # the live terminal view — watch requests stream in, click the broken one
rewynd ls                      # or list them; `rewynd show <id>` for one request's full story
```

```text
$ rewynd show 6928a80f
GET /api/users  ->  200  (15ms)

DETECTIONS
  ! n_plus_one — N+1 query — 10 identical statements

QUERIES (11)
      2ms  SELECT id, name FROM users ORDER BY id
     18ms  SELECT id, title FROM posts WHERE user_id = ?   ×10 (avg 1.8ms)

LOGS (2)
  [info] listing users
  [info] assembled users with posts
```

## The dashboard

`rewynd ui` opens rewynd's web dashboard in your browser, and starts the core in the background
when it is not running. The core serves the dashboard on `http://127.0.0.1:4319/`, on your machine
only, and it loads nothing from the internet: the live list of requests and jobs with its filters,
each request's span tree with its queries, logs and exceptions, and a load view with baselines.
`rewynd status` prints its address, and `rewynd show`, `rewynd diagnose` and `rewynd last-error`
end with a link to the request.

```bash
rewynd ui                             # print the dashboard's URL and open it in your browser
rewynd ui --no-open                   # print the URL only
rewynd ui --path /requests/6928a80f   # open one request; --path /load opens the load view
```

- **Switching it off.** `rewynd serve --no-ui` starts a core without the dashboard, and
  `REWYND_UI_ADDR=off` in the environment does the same for `rewynd serve` and for the core that
  `rewynd run` starts in the background. Recording is unchanged, and `rewynd ui` then exits with an
  error and opens nothing. A core that is already running keeps its dashboard until you stop it.
- **Another address.** `rewynd serve --ui-addr 127.0.0.1:5999`, or `REWYND_UI_ADDR=127.0.0.1:5999`.
  The dashboard binds only a loopback address and refuses any other.
- **Its API** is the dashboard's own, internal and versioned, and guarded against other web pages:
  see [docs/dashboard-api.md](./docs/dashboard-api.md).

## For your coding agent — the differentiator

rewynd gives agents a tight, structured **`clear → trigger → watch → read → fix`** loop so they
can debug a backend autonomously:

```bash
rewynd clear                                   # clean slate
curl localhost:3000/api/orders                 # the agent triggers the endpoint
rewynd watch --status 5xx --timeout 10s --json # blocks until it lands, prints the full trace
rewynd diagnose <id>                           # "what's wrong here", one line per problem
```

`watch` returns the failing SQL with its params where your driver reports them, the exception and
stack, and any detected N+1 or duplicate outbound call — as JSON the agent reads directly.

It returns the newest matching request recorded since your last clear (if it was in the last 10
minutes) or in the 30 seconds before it started, never an older one; when it times out, it names
the newest older match it skipped. For something that happened earlier, use `rewynd last-error`
or `rewynd ls`. To wait without clearing — `clear` wipes the recording for every app and anyone
watching it — take the cursor from `rewynd status --json` before you trigger and pass it as
`--since`. When several apps record into one rewynd, scope every read to yours with `--service`:

```bash
rewynd status --json                                         # copy its "cursor"
curl localhost:3000/api/orders                               # the agent triggers the endpoint
rewynd watch --since <cursor> --service billing --status 5xx --json
rewynd ls --service billing --has-error --json               # requests that ran in billing
```

Or skip the CLI: rewynd ships an **MCP server** so agents introspect the backend natively. The
server starts as `rewynd mcp`; for example, in Cursor's `.cursor/mcp.json`:

```json
{
  "mcpServers": {
    "rewynd": { "type": "stdio", "command": "rewynd", "args": ["mcp"] }
  }
}
```

`"args": ["mcp", "--service", "<your-service>"]` scopes every call to one app by default; a call
passes `service: "*"` to see everything, and scoped responses carry a `scope` field.

Tools: `get_stats`, `get_load_stats`, `list_requests`, `get_request`, `wait_for_request`,
`diagnose`, `get_last_error`, `clear`. `wait_for_request` takes `status`, `path`, `has_error`,
`slow`, `service`, `since`, `lookback_seconds` and `timeout_seconds`, and `get_stats`,
`list_requests`, `clear` and every wait return the cursor to pass as `since`. The server also
sends the whole debugging protocol as MCP instructions on connect, so the agent knows *when* and
*how* to use them.

**Integrations.** [`AGENTS.md`](./integrations/AGENTS.md) teaches the loop to any agent that reads
it (Codex, Windsurf, Cline, OpenCode, Devin, Cursor and others); Claude Code and Cursor also get a
dedicated skill and rule. Setup for each, with the MCP configuration in each tool's own format, is
in [`integrations/`](./integrations/).

## Does it actually help an agent? — a benchmark

We measured it. Four realistic backend bugs; the **same** coding agent and the **same** prompt
in both arms — the only difference is whether it can read the rewynd trace.

<p align="center">
  <img src="bench/agent-eval/chart.png" alt="Does rewynd help a coding agent find the bug? Without rewynd 3/4; with rewynd 4/4." width="100%">
</p>

The agent found the root cause in **4/4 bugs with rewynd vs 3/4 without** — and, more telling,
was correct *and confident* **4/4 vs 2/4**. The miss was a silently-failing background job: with
only the source and the logs the agent **confidently invented the wrong cause** (a job-type
mismatch); with the recorded trace it read the actual `SMTPConnectError` and got it right.
Without ground truth, agents don't just fail — they *hallucinate a fix.* rewynd replaces the
guess with what actually happened.

It's fully reproducible — the tasks, the OTLP seeder, and the grader live in
[`bench/agent-eval/`](./bench/agent-eval/). Bring your own agent and add your own bugs.

## What it captures, correlated per flow

| | |
|---|---|
| **HTTP requests** | method, path, status, timing |
| **Background jobs** | queue consumers, workers, cron — recorded as first-class flows, ok/fail ([example](./examples/jobs/)) |
| **DB queries** | SQL + duration, with **N+1 detection**; the bound parameters where your driver reports them — Node `pg`, Python `psycopg2` (and `psycopg` with its instrumentation installed), the Java agent with its capture flag; `mysql2` gives the statement template only ([per driver](./docs/languages.md#query-parameters)). Secrets in them are redacted before anything is stored |
| **Outbound calls** | method, URL, status, duration |
| **Logs** | Node `console` (recorded by the shim) and `pino`, Python `logging`, and any OpenTelemetry log record, each labelled with where it came from and stamped with the flow's trace. `winston` logs arrive only when your app installs `@opentelemetry/winston-transport`, which rewynd neither installs nor tests; rewynd then labels them `winston` |
| **Exceptions** | type, message, stack — thrown on a span or sent as an OpenTelemetry log record, each type and message kept once per request |

## Commands

| Command | What it does |
|---|---|
| `rewynd run <cmd>` | Run your dev command with recording on (auto-starts the core) |
| `rewynd ui` | Open the dashboard in your browser (auto-starts the core; `--no-open`, `--path /requests/<id>`) |
| `rewynd ls` | List requests (`--status 5xx`, `--slow`, `--has-error`, `--path`, `--json`) |
| `rewynd show <id>` | Full correlated trace for one request (`--json`) |
| `rewynd export <id>` | Write the trace as a self-contained HTML file (`-o trace.html`) — share it, attach it to a PR or CI |
| `rewynd stats` | Load summary: throughput, latency p50/p95/p99, error rate, by endpoint. `--save <name>` then `--baseline <name>` to see if a fix helped (`--json`) |
| `rewynd watch` | Block until a matching request is recorded, then print it (`--json`) |
| `rewynd tail` | Stream requests as they arrive |
| `rewynd diagnose <id>` | Summarize what's wrong (N+1, exceptions, slow queries) |
| `rewynd last-error` | The most recent 5xx, in full |
| `rewynd clear` | Wipe the buffer |
| `rewynd status` | Is the core running, how many requests buffered |

## Privacy — it's all local

No cloud, no account, no telemetry on you. The core binds `127.0.0.1` and never makes an
outbound connection. A hard **prod guard** refuses to start under `NODE_ENV=production`.
Secrets are redacted by the core before anything is written to disk — in headers, bodies, SQL
parameters, and log and exception text — and the Node shim caps request bodies at 16 KB. Your
request data never leaves your machine.

- **Turning capture off.** `REWYND_CAPTURE_PARAMS=0` stops the Node and Python shims recording
  query parameters, and `REWYND_CAPTURE_CONSOLE=0` stops the Node shim recording `console` output
  while pino logs are still recorded. Redaction has no off switch.
- **Export delay.** `rewynd run`, `rewynd-run` and the Node shim set a 200 ms export delay for
  spans and logs, so a request reaches rewynd within about a second. Set `OTEL_BSP_SCHEDULE_DELAY`
  (spans) or `OTEL_BLRP_SCHEDULE_DELAY` (logs), in milliseconds, to choose your own; yours wins.
- **Deleted rows.** SQLite does not overwrite the rows it deletes, so after `rewynd clear` or
  pruning, fragments of old recordings can stay in the free pages of the database file until
  SQLite reuses them. Redaction before storage is what keeps secrets out of them; turn parameter
  and console capture off if you need more.
- **Browsers.** The OTLP/HTTP receiver refuses posts from web pages, so browser-side
  OpenTelemetry export (a frontend's SDK sending to rewynd) is not supported. Record your backend.
- **Going back to v0.2.1**, the release before parameter and console capture, core redaction and
  the cursor and service scope: install it the way you installed rewynd —
  `npm i -D @rewynd/cli@0.2.1`, `pip install rewynd==0.2.1` (whose `rewynd-run` records only into
  a core started by another install), an archive from the
  [v0.2.1 release](https://github.com/SrinjoyDev/rewynd/releases/tag/v0.2.1), or
  `go install github.com/SrinjoyDev/rewynd/core/cmd/rewynd@eaa33e6d6d40` (the commit tagged
  v0.2.1) — then stop the running core (`rewynd serve`) so the next `rewynd run` starts the old
  one. Your recording stays readable: v0.2.1 reads a database a newer core wrote, and a newer core
  upgrades a v0.2.1 database in place. v0.2.x has no dashboard, so `rewynd ui` is not a command there
  and nothing answers on port 4319.

## How it works

```
your app ─(stock OpenTelemetry, configured by the shim)→ OTLP ─→ rewynd core ─→ SQLite
                                            (HTTP :4318 · gRPC :4317)  │
                                              TUI · CLI · MCP read the same recording
```

The shim stands on OpenTelemetry's auto-instrumentation (you never see OTel config). The Go
core is a single static binary: OTLP receiver (HTTP **and** gRPC) → correlation → detections →
embedded SQLite, with the TUI, CLI, and MCP as thin clients over it. Any OTel-emitting
service connects — gRPC is what most SDKs default to.

**It scales with your project.** Because correlation keys on the OpenTelemetry trace, this is
not a single-app toy: run a whole polyglot stack locally — several Node and Python services, a
worker, a gateway — all pointed at the one core. A request that fans out across services is
**stitched back into one trace**: the entry service is the root, and every query, outbound
call, and log is tagged with the service it ran in, so you see the whole distributed flow in
one view ([runnable example](./examples/distributed/)). The store is a WAL'd ring buffer that
keeps the newest `REWYND_MAX_REQUESTS` flows (1000 by default) with everything they caused, plus
at most ten times that many logs and spans that belong to no request, and `rewynd clear` removes
all of it. Set `REWYND_MAX_REQUESTS` higher for a long session or a busy app that wants to leave
nothing behind.

## Supported stacks

**Node.js** — Express, Fastify, NestJS (anything on Node's `http`); `pg`, `mysql2`, Drizzle,
Sequelize, Knex; `fetch` / axios; `console`, `pino` (`winston` with `@opentelemetry/winston-transport`
installed). One command: `rewynd run <your dev command>`.

**Python** — FastAPI, Flask, Django; `psycopg2`, SQLAlchemy; `requests`, `httpx`; stdlib
`logging`. One command: `pip install rewynd && rewynd-run <your command>`.

These lists are what OpenTelemetry's own instrumentation covers. Verified in this release: for
Node, Express on `http`, `pg`, `fetch` and `http` outbound calls, `console` and pino end to end, and
`mysql2` statement templates through the shim; for Python, FastAPI, Flask, `psycopg2` and `logging`.

**Go** — `go get github.com/SrinjoyDev/rewynd/sdk/go`, then `rewynd.Start(ctx)` at boot and
standard OpenTelemetry instrumentation (`otelhttp`, `otelsql`). Go has no runtime
auto-instrumentation, so it's minimal setup rather than zero — but it feeds the same core. See
[`sdk/go`](./sdk/go/) and [`examples/go-service`](./examples/go-service/).

**Any other language** — Java, .NET, Ruby, PHP, Rust, … — works through its standard
OpenTelemetry auto-instrumentation. `rewynd run -- <your command>` sets the OTLP environment
variables, so e.g. `rewynd run -- java -javaagent:opentelemetry-javaagent.jar -jar app.jar`
records a JVM app with no code change. See **[docs/languages.md](./docs/languages.md)**.

They all feed the **same** core over OTLP, so the TUI, CLI, and MCP work identically across
languages — one local recorder for every backend, human or agent.

## Roadmap

- [x] Zero-config capture + per-request correlation (Node, ESM/`tsx`)
- [x] Go core: OTLP receiver, SQLite store, N+1 detection
- [x] CLI + the agent `watch` loop, `rewynd run` launcher
- [x] MCP server (`rewynd mcp`) + `mcp.json` quickstart
- [x] The live TUI (request list + waterfall)
- [x] N+1, slow-query, and slow-request detection
- [x] Header capture + redaction; outbound HTTP
- [x] **Python** shim (FastAPI/Flask/Django) over the same core — the multi-language unlock
- [x] Request body capture (redacted, size-capped); response headers
- [x] **v0.2.1** released: cross-platform binaries + `curl | sh` installer + `go install`
- [x] **Agent-native**: MCP instructions + `get_stats`; drop-in [integrations](./integrations/) for Claude Code, Cursor, Windsurf, OpenCode, Codex, Cline, Devin
- [x] TUI control panel: live search, slow filter, scrollable enriched detail
- [x] **OTLP/gRPC** intake (:4317) alongside HTTP — most SDKs default to gRPC
- [x] **Distributed traces**: multi-service stitching with per-service attribution
- [x] **Background jobs / queue consumers** recorded as first-class flows (not just HTTP)
- [x] **Load view**: `rewynd stats` + `get_load_stats` + TUI `S` panel (throughput, p50/p95/p99, error rate, by endpoint)
- [x] **Go SDK** (`sdk/go`) — `rewynd.Start(ctx)` + standard OTel instrumentation
- [x] **Any OTel language** via `rewynd run` (Java/.NET/Ruby/PHP); **regression diff** (`stats --save`/`--baseline`)
- [x] **npm** (`@rewynd/cli`) and **PyPI** (`rewynd`) published — install paths all live
- [x] **Shareable trace export**: `rewynd export <id>` → a self-contained HTML page for PRs/CI
- [x] **Agent-value benchmark**: reproducible eval showing agents debug better with the trace ([`bench/agent-eval`](./bench/agent-eval/))
- [ ] Zero-config shims that bundle the OTel agent for more languages (Ruby gem, Java helper)

## Contributing

See [CONTRIBUTING.md](./CONTRIBUTING.md). The repo is a pnpm + Go monorepo: `core/` (the Go
core + CLI/TUI/MCP), `packages/` (the Node shim + npm wrapper + Python shim), `sdk/go/` (the Go
SDK), and `examples/` (express-postgres, distributed, jobs, go-service, ruby-service).

## License

[MIT](./LICENSE)

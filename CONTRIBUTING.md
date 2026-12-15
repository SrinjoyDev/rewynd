# Contributing to rewynd

Thanks for your interest. rewynd is a pnpm + Go monorepo.

## Layout

- `core/` — the single Go binary: OTLP receiver (HTTP + gRPC), correlation, SQLite store,
  detections, and the CLI, TUI, and MCP server.
- `packages/shim-node/` — `@rewynd/shim`, the OpenTelemetry capture shim that runs in your app.
- `packages/cli/` — `@rewynd/cli`, the npm wrapper that ships the platform binary.
- `packages/shim-python/` — the Python shim (`rewynd-run`).
- `packages/dashboard/` — `@rewynd/dashboard`, the web dashboard (Preact, TypeScript, esbuild). Its
  build is committed in `core/internal/ui/static/`, which the core embeds; it is never published.
- `sdk/go/` — the Go SDK (`rewynd.Start(ctx)`).
- `examples/` — runnable demos: `express-postgres` (N+1 + a 500), `distributed`, `jobs`,
  `go-service`, `ruby-service`.
- `docs/` — `languages.md` (recording any OTel language) and the launch kit.

## Prerequisites

- Go 1.25+ (the toolchain is auto-managed)
- Node 22 (22.13 or later, which pnpm 11 needs; CI builds the dashboard on Node 22) and pnpm 11+
- A local Postgres for the example app:

  ```bash
  docker run -d --name rewynd-pg \
    -e POSTGRES_PASSWORD=rewynd -e POSTGRES_USER=rewynd -e POSTGRES_DB=app \
    -p 5433:5432 postgres:16-alpine
  ```

## Build & run from source

```bash
pnpm install
go -C core build -o "$PWD/core/rewynd" ./cmd/rewynd

# Run the example app with recording on (auto-starts the core):
cd examples/express-postgres
DATABASE_URL=postgresql://rewynd:rewynd@localhost:5433/app \
  ../../core/rewynd run -- node_modules/.bin/tsx src/server.ts

# In another terminal:
../../core/rewynd ls
../../core/rewynd show <id>
```

## Tests

```bash
go -C core test ./...      # the core: store, ingest, detect, mcp, tui, stats, cli, otlp
go -C sdk/go build ./...   # the Go SDK
pnpm install --frozen-lockfile
```

## The dashboard

The core embeds the dashboard's build from `core/internal/ui/static/`, so `go install` users and
contributors who change only Go never need Node. When you change anything in `packages/dashboard`,
rebuild it and commit `core/internal/ui/static/` in the same commit:

```bash
make dashboard                          # runs the line below
pnpm --filter @rewynd/dashboard build   # writes core/internal/ui/static/
```

The build is byte-for-byte reproducible. CI's `dashboard` job rebuilds it and fails when the
committed folder differs, and so does a release.

**Working on it.** The package has no watch mode. Build into a folder of your own (`--out` takes an
absolute path) and start a core that serves the dashboard from that folder instead of its embedded
copy. After each change, run the build again and reload the page. Stop any running core first.

```bash
pnpm --filter @rewynd/dashboard build --out "${TMPDIR:-/tmp}/rewynd-dashboard"
go -C core build -o "$PWD/core/rewynd" ./cmd/rewynd
REWYND_UI_ASSETS_DIR="${TMPDIR:-/tmp}/rewynd-dashboard" ./core/rewynd serve
```

`REWYND_UI_ASSETS_DIR` is a development aid that only `rewynd serve` reads, and it refuses a path
that is not a directory.

**A conflict in `core/internal/ui/static/`.** On a merge or a rebase, never merge the generated
files. Resolve any conflict in `packages/dashboard` first, then rebuild and stage the whole folder,
which marks its files resolved:

```bash
make dashboard
git add -A core/internal/ui/static
```

**Its checks**, the scripts in `packages/dashboard/package.json`, as CI runs them:

```bash
pnpm --filter @rewynd/dashboard typecheck          # tsc --noEmit
pnpm --filter @rewynd/dashboard test               # unit tests (node --test), including the drift check
pnpm --filter @rewynd/dashboard check:sinks        # no HTML sink, string style or computed href/src in src/
pnpm --filter @rewynd/dashboard check:third-party  # THIRD_PARTY.md lists every embedded package and font
pnpm --filter @rewynd/dashboard e2e                # the browser tests: journeys, security, accessibility
```

`e2e` builds the core with Go and drives Playwright's Chromium; install it once with
`pnpm --filter @rewynd/dashboard exec playwright install chromium`.

## Conventions

- Go: `gofmt`, `go vet` clean. Comments are lean — only where the intent isn't obvious.
- The `--json` / MCP output is a **versioned contract**: additive changes only; bump
  `model.SchemaVersion` on anything breaking.
- **Correlation is the one invariant we never trade away.** When async context is ambiguous,
  show a log unattributed rather than attach it to the wrong request — show less, not wrong.

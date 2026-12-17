# Releasing rewynd

A release is fully automated by pushing a git tag.

## Manual checks before tagging

Some behaviour cannot be driven on hosted CI runners. Run these checks on the commit you are about
to tag, and record each result (date, OS build, Node version, pass or fail) in the GitHub Release
notes. Do not tag while one fails.

### Windows: Ctrl+C flushes the Node shim's spans

The Node shim suite (`pnpm run test`) proves the flush on SIGTERM and SIGINT on macOS and Linux
(`packages/shim-node/test/flush.test.mjs`). A hosted Windows runner cannot send a console Ctrl+C
event, so on Windows it is checked by hand, on Windows 10 or 11 with a Node LTS release, from a
checkout of the commit with `pnpm install` done:

1. Build and start the core in one PowerShell terminal:

   ```powershell
   go -C core build -o rewynd.exe ./cmd/rewynd
   .\core\rewynd.exe serve
   ```

2. In a second terminal, start the shim's test app with a 60 s batch delay, so that only the
   shim's flush can deliver its span:

   ```powershell
   $env:OTEL_EXPORTER_OTLP_ENDPOINT = "http://127.0.0.1:4318"
   $env:OTEL_BSP_SCHEDULE_DELAY = "60000"
   node --import ./packages/shim-node/src/register.mjs packages/shim-node/test/fixtures/server.mjs 3000
   ```

   It prints `listening 3000`.
3. In a third terminal, `curl.exe http://127.0.0.1:3000/ctrl-c-check` prints `ok`.
4. Within a minute, press Ctrl+C in the app's terminal. The check passes when the app exits at
   once, `$LASTEXITCODE` is `0`, and `.\core\rewynd.exe ls` lists `GET /ctrl-c-check`.

### Windows: `rewynd run` with npm.cmd, a path with a space, Ctrl+C and a closed terminal

`core/internal/cli/run_windows_test.go` covers `rewynd run` on Windows: `npm.cmd` and a `.cmd` on
`PATH` started from a folder whose path has a space, a real Ctrl+C on a console of its own, and
the detached core outliving that console. The core CI job runs it on `windows-latest`. Two things
no hosted runner can do are checked here by hand, on Windows 10 or 11 with a Node LTS release:

- **Closing a terminal window.** Windows raises that event only when a person closes the window.
- **`examples/express-postgres` under `rewynd run npm run dev`.** The core job installs no Node
  packages, and the example's embedded Postgres refuses the administrator account that hosted
  runners use.

1. Check out the commit into a folder whose path has a space, such as `C:\rewynd check\rewynd`, run
   `pnpm install`, and build the CLI with `go -C core build -o rewynd.exe ./cmd/rewynd`.
   `.\core\rewynd.exe status` reports `not running`.
2. In one terminal: `cd examples\express-postgres`, then `..\..\core\rewynd.exe run npm run dev`.
   The app logs `example app listening on http://localhost:3000`, and `.pgdata` appears in
   `examples\express-postgres`.
3. In a second terminal, at the checkout root: `curl.exe http://localhost:3000/api/feed`, then
   `.\core\rewynd.exe ls` lists `GET /api/feed`, and `.\core\rewynd.exe show <id>` shows its query
   and its log line.
4. Press Ctrl+C in the first terminal. The app stops, then `rewynd run` returns to the prompt with
   no error about a signal. If `npm.cmd` asks `Terminate batch job (Y/N)?`, answer `Y`; it asks
   that without rewynd too.
5. In the second terminal, `.\core\rewynd.exe status` reports `core: running`.
6. Close the first terminal window. In a new terminal, `.\core\rewynd.exe status` still reports
   `core: running`. Stop the core with `taskkill /IM rewynd.exe /F`.

### Windows: `rewynd-run` starts the core, waits for the app and flushes its spans on Ctrl+C

`packages/shim-python/tests/test_launcher.py` takes the launcher's Windows path on Linux: the app
runs as a child of `rewynd-run` (no `os.execvp`), a real app's exit code is passed on, and the core
starts detached. A hosted Windows runner cannot send a console Ctrl+C event, so on Windows it is
checked by hand, on Windows 10 or 11 with Python 3.10 or later, from a checkout of the commit, in
PowerShell:

1. Install the launcher into a virtual environment, and build the core into its `Scripts` folder,
   where the `win_amd64` wheel installs it:

   ```powershell
   py -m venv .venv
   .\.venv\Scripts\Activate.ps1
   pip install ./packages/shim-python flask
   go -C core build -o "$PWD\.venv\Scripts\rewynd.exe" ./cmd/rewynd
   ```

   `rewynd status` reports `not running`.
2. `rewynd-run python -c "import sys, time; time.sleep(5); sys.exit(3)"` prints
   `rewynd: recording (core started on 127.0.0.1:4318)`, the prompt returns after about 5 s, not at
   once, and `$LASTEXITCODE` is `3`. Run it again: it prints nothing of its own this time.
3. Start a Flask app with a 60 s batch delay, so that only the flush on exit can deliver its span:

   ```powershell
   Set-Content app.py "from flask import Flask`napp = Flask(__name__)`n@app.get('/ctrl-c-check')`ndef check():`n    return 'ok'"
   $env:OTEL_BSP_SCHEDULE_DELAY = "60000"
   rewynd-run flask --app app run --port 5000
   ```

4. In a second terminal, `curl.exe http://127.0.0.1:5000/ctrl-c-check` prints `ok`.
5. Within a minute, press Ctrl+C in the app's terminal. The check passes when the app and
   `rewynd-run` exit at once with no traceback, `rewynd ls` lists `GET /ctrl-c-check`, and
   `rewynd status` reports `core: running`. Stop the core with `taskkill /IM rewynd.exe /F`.

### .NET: the ASP.NET Core example records correctly

The [.NET example job](.github/workflows/dotnet-example.yml) runs this check on pull requests that
touch ingest, the store, `rewynd run` or the example, and again on the tag push. The tag push
cannot hold the release back, so run the check before tagging, on Linux or macOS with a .NET 10
SDK (10.0.113 or later), Go and Python 3.9 or later, from a checkout of the commit. Stop
any running core first (`rewynd status` reports `core: not running`), so that `rewynd run` starts
the commit's own core, on a recording of its own:

```bash
go -C core build -o "$PWD/core/rewynd" ./cmd/rewynd
export PATH="$PWD/core:$PATH" REWYND_HOME="$(mktemp -d)"
cd examples/dotnet-aspnet
dotnet publish -o out
python3 check_recording.py -- rewynd run -- env OTEL_DOTNET_AUTO_TRACES_ENTITYFRAMEWORKCORE_INSTRUMENTATION_ENABLED=false sh out/instrument.sh dotnet out/dotnet-shop.dll
```

The check passes when the last command exits with `0` and every TAP line it prints starts with
`ok`. Record the result with the SDK version (`dotnet --version`) and the
`OpenTelemetry.AutoInstrumentation` version in `dotnet-shop.csproj`. The core keeps running
afterwards; stop it with `pkill -f 'rewynd serve'`.

### Dashboard: a screen-reader pass over the list, a detail and the load view

CI's `e2e` job runs axe in both themes at 1280 and 1024 px and Journeys A, B and D with the
keyboard alone, in Chromium on Linux (`packages/dashboard/test/e2e/a11y.spec.ts`). Whether a screen
reader says the right things cannot be automated (NFR-014), so it is checked by hand, with VoiceOver
in Safari on macOS or with NVDA in Firefox or Chrome on Windows, from a checkout of the commit.

1. Stop any running core (`rewynd status` reports `core: not running`). Build the commit's core,
   start it on a recording of its own and record the dashboard fixtures, the requests the browser
   tests drive:

   ```bash
   go -C core build -o "$PWD/core/rewynd" ./cmd/rewynd
   export REWYND_HOME="$(mktemp -d)"
   ./core/rewynd ui
   go -C core run ./cmd/eval-seed -fixtures dashboard
   ```

   On Windows, in PowerShell: `go -C core build -o rewynd.exe ./cmd/rewynd`, then
   `$env:REWYND_HOME = (New-Item -ItemType Directory "$env:TEMP\rewynd-check").FullName`,
   `.\core\rewynd.exe ui` and `go -C core run ./cmd/eval-seed -fixtures dashboard`. `rewynd ui`
   opens `http://127.0.0.1:4319/`; reload it once the fixtures are recorded.
2. **The list.** Move through the rows with `j` and `k`. Each row is read with its method, path,
   status, duration and flags, and a status or an error is said in words, never only shown in colour.
   Run `go -C core run ./cmd/eval-seed`, which records the five benchmark requests: they are
   announced once, as a summary ("5 new requests, 3 errors"), not one by one.
3. **A detail.** Select `POST /api/orders` and press Enter. The header and the Problems block are
   read first. Show evidence moves to the exception and reads it. The span tree is read as a tree,
   with each span's level and whether it is expanded. Copy for agent says it copied.
4. **The load view.** Press Shift S. The figures are read with their names, the endpoint table with
   its column headers, and each sort control with its order. Save baseline… opens a dialog whose
   name field is read with its label.

The check passes when every control is reached and named and nothing is conveyed by colour alone.
Record the screen reader, the browser and the OS with their versions, and pass or fail with what was
heard where it failed. Stop the core with `pkill -f 'rewynd serve'` (`taskkill /IM rewynd.exe /F` on
Windows).

### Dashboard: text resized to 200 %

Text must resize to 200 % without loss of content (NFR-014), and no automated check does that. In
the latest Firefox, with the fixtures recorded as in the screen-reader check and the window 1280 px
wide, choose View → Zoom → Zoom Text Only, then press Ctrl + (⌘ + on macOS) until the zoom reads
200 %. Look at the list, the detail of `POST /api/orders` and the load view. The check passes when
no text is cut off or overlaps other text so that it cannot be read, and every control can still be
reached, scrolling if needed. Record the Firefox version and the OS, and pass or fail.

### Dashboard: a smoke check in the latest Firefox and Safari

CI's `e2e` job runs in Chromium only (Technical Design TD-16). The dashboard supports Chrome, Edge,
Firefox and Safari (NFR-016), so in the latest Firefox and in the latest Safari, with the fixtures
recorded as in the screen-reader check:

1. Open `http://127.0.0.1:4319/`. The list shows the nine fixtures, newest first, and
   `POST /api/orders` reads 500 with the `error` flag.
2. Open `POST /api/orders`. The detail shows its header, Problems led by `QueryFailedError`, the span
   tree, and in Queries the failed `INSERT` with its parameters `$1 7` and `$2 null`.
3. Open the load view (Load, or Shift S). The figures and every endpoint are shown.
4. Back in the detail, press Copy for agent and paste into a text editor. The text reads:

   ```text
   Use rewynd to debug request 6928a80f (POST /api/orders → 500). Call the rewynd MCP tool diagnose with id "6928a80f", then get_request for the full trace.
   ```

The check passes when every step works in both browsers and neither browser's console shows an
error. Record each browser's version and the OS, and pass or fail.

## Release checks

Confirm every check on the commit you are about to tag, and do not tag while one fails. The
[Release workflow](.github/workflows/release.yml) runs the first two itself, before anything is
published.

1. **The dashboard assets are the tag's own build.** Before GoReleaser, the workflow runs
   `pnpm install --frozen-lockfile` and `pnpm --filter @rewynd/dashboard build`, then fails when
   `core/internal/ui/static` differs from the committed files. `git status --porcelain` and
   `git diff --exit-code --stat` name each file that differs, the same check as CI's `dashboard`
   job. A release therefore never embeds assets that differ from its source (threat T16). If it
   fails, rebuild the dashboard on `main`, commit `core/internal/ui/static`, and tag again.
2. **The linux/amd64 binary is at most 22,992,760 bytes.** After GoReleaser, the workflow reads
   `dist/artifacts.json`, prints the size of the linux/amd64 `rewynd` binary and fails above
   22,992,760 bytes: the 19,992,760-byte baseline plus the 3,000,000 bytes the dashboard may add
   (NFR-013). On a tag push, GoReleaser has already uploaded the draft release by then, so delete
   the draft with the tag.
3. **REWYND-001 is merged.** Without its fix, logs and exceptions recorded after a core restart are
   dropped, and the dashboard release must not ship without it.
   `git merge-base --is-ancestor 8932016 <commit>` exits 0.
4. **The release is built with the newest patch of a supported Go release.** That is the Go that
   `core/go.mod` names: its `toolchain` line, or its `go` line when it has no `toolchain` line.
   Before tagging, confirm on <https://go.dev/dl/> that it is the newest patch of a Go release still
   supported (each major release is supported until two newer ones ship), and raise it on `main`
   first if it is not. `actions/setup-go@v5` installs the `go` line, and Go's default
   `GOTOOLCHAIN=auto` then switches to the `toolchain` line, so CI and the release build with the
   same Go. `go version -m` on GoReleaser's linux/amd64 binary names the Go it was built with.
5. **GoReleaser still builds linux, darwin and windows on amd64 and arm64 with CGO disabled.**
   `.goreleaser.yaml` keeps `goos: [linux, darwin, windows]`, `goarch: [amd64, arm64]` and
   `CGO_ENABLED=0`, and a snapshot's `dist/artifacts.json` lists those six binaries.
6. **The performance budgets hold, and every figure is recorded.** The server check passes on the
   commit, the browser run on the reference laptop meets every NFR-010 budget, the NFR-011 run
   passes, and the database size at 50,000 requests is in the release notes. See
   [Performance](#performance) below.

To run the first two without a tag, use a throwaway clone with Go, Node 22 and pnpm:

```bash
git clone . "$TMPDIR/rewynd-checks" && cd "$TMPDIR/rewynd-checks"
pnpm install --frozen-lockfile
pnpm --filter @rewynd/dashboard build
git status --porcelain -- core/internal/ui/static        # prints nothing unless the assets drifted
goreleaser release --snapshot --clean
jq -r '.[] | select(.type == "Binary" and .goos == "linux" and .goarch == "amd64") | .path' \
  dist/artifacts.json | xargs stat -c '%s bytes %n'          # at most 22992760
```

### Dashboard: what a dashboard release needs

Each check is described where it lives; this list only gathers them.

- CI passes on the commit you tag, including the `dashboard`, `go-install` and `e2e` jobs of the
  [CI workflow](.github/workflows/ci.yml) (REWYND-017 and REWYND-030).
- [Release checks](#release-checks) 1 and 2, the assets and the binary size (REWYND-032), and 6,
  the performance budgets (REWYND-031).
- The founder's two passes by hand, before the release is published:
  - [the browser run on the reference laptop](#the-browser-run-on-the-reference-laptop-the-founders-manual-step-before-publishing)
    (REWYND-031);
  - [the screen-reader pass](#dashboard-a-screen-reader-pass-over-the-list-a-detail-and-the-load-view)
    (REWYND-030).

## Performance

NFR-010 sets the dashboard's budgets at the default buffer of 1,000 requests and at a raised
50,000 (team decision D-14), and NFR-011 says the dashboard never slows recording. Measure every
row on the commit you are about to tag, and record it in the GitHub Release notes. Above 50,000
requests the dashboard has no budget.

Every figure names the machine it was measured on, and none is ever presented as another machine's:

- **The reference laptop** is NFR-010's machine: a 4-core laptop from 2021 or later with 8 GB of
  RAM, such as an Apple M1 MacBook Air or a comparable x86 laptop, running the latest stable Chrome.
  Only its browser figures are NFR-010's.
- **CI server-class** is a GitHub-hosted `ubuntu-latest` runner, where the
  [Performance workflow](.github/workflows/perf.yml) runs the server check.
- **The builder's machine** is an i7-10610U laptop under WSL2, where the committed baseline was
  measured. Its label is `builder: i7-10610U under WSL2 — not the reference laptop, not CI`.

Every run records requests of D-14's average shape: 20 spans, 10 of them identical queries, and 5
logs. That shape is defined once, in `core/internal/perftest`, and `eval-seed -fixtures perf`
records it over OTLP. Run each step on a quiet machine: close other programs, and never run two
steps at once.

### The server check, at both sizes

The [Performance workflow](.github/workflows/perf.yml) runs the check every night and on demand
(Actions → Performance → Run workflow), and uploads its figures as JSON labelled CI server-class.
Confirm that a run on the commit you tag passed, or start one there. To run the check on a machine
of your own:

```bash
REWYND_PERF_OUT="$PWD/perf-server" REWYND_PERF_MACHINE="<what this machine is>" \
  go -C core test -tags perf -p 1 -count=1 -timeout 60m -v ./internal/ui ./internal/store
```

The check seeds 1,000 requests, then 50,000, and measures the dashboard API, the load view and the
store's reads. Each figure is the p95 of many samples, taken round-robin with the other figures'.
A figure fails in two cases:

- It is over its Technical Design §10.1 budget. Budgets are never relaxed.
- It is more than 20 % over its value in the committed baseline,
  `core/internal/ui/testdata/perf-baseline.json`. Differences of up to 0.5 ms never count. On a
  machine whose CPU probe reads slower than the baseline's, the limit grows in step, by at most 1.5
  times. A machine more than 1.5 times slower fails the run and says so.

A figure that fails is measured twice more and judged by its best attempt. The log and
`REWYND_PERF_OUT/<test>-<size>.json` show every attempt, the probe and the speed factor.

Do not tag while the check fails: a failure is a regression to fix. The baseline changes only on
purpose, in a reviewed pull request that says why, and only on the machine its label names:

```bash
REWYND_PERF_UPDATE=1 REWYND_PERF_MACHINE="builder: i7-10610U under WSL2 — not the reference laptop, not CI" \
  go -C core test -tags perf -p 1 -count=1 -timeout 120m -run '^TestPerf$' -v ./internal/ui
```

An update measures each figure three times and records the median p95. It refuses to write when a
budget fails. A figure missing from the baseline fails every normal run until it is added this way,
and a new label starts the baseline afresh.

### The browser run on the reference laptop: the founder's manual step before publishing

This step is Srinjoy's, done by hand on the reference laptop before the release is published. CI
cannot do it: NFR-010's budgets are for that laptop and the latest stable Chrome, and no hosted
runner is that machine. Use a checkout of the commit with Go, Node 22 and pnpm, run
`pnpm install --frozen-lockfile`, and install or update the latest stable Chrome. `PERF_CHANNEL=chrome`
makes Playwright drive that Chrome instead of its own Chromium.

```bash
export PERF=1 PERF_CHANNEL=chrome PERF_OUT="$PWD/perf-browser" \
  PERF_MACHINE="reference laptop: <model>, <cores> cores, <RAM> GB, <OS and version>"
for size in 1000 50000; do
  PERF_BUFFER=$size pnpm --filter @rewynd/dashboard e2e lcp-perf
  PERF_BUFFER=$size PERF_MINUTES=10 pnpm --filter @rewynd/dashboard e2e e2e/perf.spec.ts
  PERF_BUFFER=$size pnpm --filter @rewynd/dashboard e2e detail-perf
  PERF_BUFFER=$size pnpm --filter @rewynd/dashboard e2e test/e2e/keyboard-perf.spec.ts
  PERF_BUFFER=$size pnpm --filter @rewynd/dashboard e2e test/e2e/scroll-perf.spec.ts
  PERF_BUFFER=$size pnpm --filter @rewynd/dashboard e2e test/e2e/phases-perf.spec.ts
done
pnpm --filter @rewynd/dashboard e2e filters-perf load-perf    # both sizes each
node packages/dashboard/test/e2e/perf-table.mjs "$PERF_OUT"
```

The specs write one JSON file each into `PERF_OUT`, with the machine, the browser's version and the
commit. `perf-table.mjs` prints a row for each figure of NFR-201 to NFR-208 against its budget, with
NFR-010's filter and load-view rows, and the machine each was measured on: the first load, keyboard
moves and held `j`, scroll steps and loading older rows, filter controls and rows, search, opening
a detail of 20, 500 and 5,000 spans by click, Enter and `j`/`k`, find in trace, the live run's
figures, and the comparison's gestures, which read "missing" until its spec writes
`compare-<size>.json`. It exits 1 when a row is missing or over its budget. `phases-perf` has no
budget: its `phases-<size>.json` splits every journey into core, transfer, decode, script, style and
layout, paint, other main and waiting, which is what to read when a row is over. Paste the table
into the release notes with the machine model, the OS and the Chrome version it names. Do not
publish while a row is over its budget.

### NFR-011: a dashboard tab never slows recording

The run reads the core's CPU time from `/proc`, so it runs on Linux: the builder's machine under
WSL2, or any Linux machine, labelled as such.

```bash
PERF=1 PERF_OUT="$PWD/perf-browser" PERF_MACHINE="<what this machine is>" \
  pnpm --filter @rewynd/dashboard e2e ingest-cost
```

It runs the same OTLP load on a fresh core with no dashboard tab open, and with one tab open on the
live list, in ABBA order. The load has three parts:

- 50,000 requests through `eval-seed -fixtures perf` measure ingest throughput.
- 60 s of OTLP/HTTP exports at 50 a second measure the export p95.
- 60 s with no traffic measure the core's idle CPU at that raised buffer.

Another fresh core with 1,000 of D-14's requests, the default buffer, is then measured idle for
60 s, with and without a tab. The run passes when all of these hold:

- With a tab, throughput drops at most 10 % and the export p95 rises at most 20 ms.
- An idle tab costs the core at most 1 % of one CPU at both buffers.
- At the default buffer, the idle core with a tab open uses at most 1 % of one CPU in all.

NFR-011's absolute 1 % is asserted at the default buffer only. At a raised buffer, the prune loop's
reads every 15 s cost more than that with no tab at all: about 2.2 % of a CPU at 53,000 requests on
the builder's machine, against about 0.6 % more with a tab. `perf-table.mjs` prints the figures with
the rest; record them with the machine they ran on.

### The database size at 50,000 requests

The release notes state how large the database grows at 50,000 of D-14's requests. The reference
run's `lcp-50000.json` records it, and `perf-table.mjs` prints it. To measure it on its own, start a
core with room for 50,000 requests on a recording of its own, then seed it:

```bash
go -C core build -o "$PWD/core/rewynd" ./cmd/rewynd
export REWYND_HOME="$(mktemp -d)" REWYND_MAX_REQUESTS=50000
./core/rewynd serve &
go -C core run ./cmd/eval-seed -fixtures perf -requests 50000
kill %1
```

`eval-seed` prints its rate, then the database's size with its write-ahead log. Record the size with
the machine it was measured on.

## Cut a release

```bash
git tag v0.1.0
git push origin v0.1.0
```

The [Release workflow](.github/workflows/release.yml) then:

1. **goreleaser** builds cross-platform binaries (linux/darwin/windows × amd64/arm64), stamped
   with the tag's version, and uploads the archives + `checksums.txt` to a **draft** GitHub
   Release, which nobody can download yet.
2. `scripts/release/build-npm.mjs` turns those binaries into per-platform npm packages
   (`@rewynd/cli-<platform>-<arch>`) and stamps the tag's version on them, the `rewynd` wrapper
   and `@rewynd/shim`.
3. The tag's version is written into `packages/shim-python/pyproject.toml`, and
   `scripts/release/build-wheels.py` turns the same archives into one Python wheel per target,
   carrying its binary as the `rewynd` command, beside the launcher-only wheel and the sdist.
   `scripts/release/check-wheels.py` compares every binary with its archive's line in
   `checksums.txt` and holds every wheel to 15 MB.
4. `scripts/release/check-versions.mjs` checks that every artifact reports the tag's version:
   each binary's `rewynd version` (read with `go version -m` for other platforms), every npm
   `package.json` and the `@rewynd/*` versions it pins, every wheel's and the sdist's metadata,
   and `rewynd.__version__` in a fresh virtual environment. If anything reports another version,
   the workflow stops here and **nothing is published**.
5. The GitHub Release is published, and the tags `core/vX.Y.Z` and `sdk/go/vX.Y.Z` are pushed at
   the release commit, so `go install` and `go get` resolve the release.
6. The packages are published to **npm** and **PyPI**.

If the version check fails, fix the cause on `main`, delete the draft release and the tag, and
tag again.

## After the release

Record each result in the GitHub Release notes:

- **`go install` reports the release.** In a shell with Go and no rewynd on `PATH`:

  ```bash
  go install github.com/SrinjoyDev/rewynd/core/cmd/rewynd@latest
  rewynd version   # rewynd X.Y.Z
  ```

  The Go module mirror can take up to 30 minutes to see a new tag as `@latest` if anyone asked
  for `@latest` just before it was pushed; `go install …/core/cmd/rewynd@vX.Y.Z` works within a
  minute and makes the mirror fetch the version.

## Publishing credentials

| Target | Credential |
|---|---|
| **npm** (`@rewynd/cli`, `@rewynd/shim`, `@rewynd/cli-*`) | repo secret `NPM_TOKEN` |
| **PyPI** (`rewynd`) | **Trusted Publishing** (OIDC) — no token; configure at <https://pypi.org/manage/account/publishing/> with owner `SrinjoyDev`, repo `rewynd`, workflow `release.yml` |
| **GitHub Release** | `GITHUB_TOKEN` (provided automatically) |

If `NPM_TOKEN` is absent the npm step is skipped; if the PyPI trusted publisher isn't configured
the PyPI step fails — the GitHub Release still happens.

## Re-publishing for an existing tag

If you tagged a release before the credentials were in place, you do **not** need to re-tag.
Configure them, then go to **Actions → Release → Run workflow** and enter the existing tag
(e.g. `v0.2.1`). The manual run rebuilds the binaries locally (it does not re-upload the GitHub
Release's archives; the wheels are built from those), checks every artifact's version again,
publishes the GitHub Release if it is still a draft, pushes the Go module tags that are missing,
and pushes the npm + PyPI packages (the npm step skips versions already on the registry).

## Versioning

The release tag `vX.Y.Z` is the only version source. Committed manifests carry a development
placeholder, never a release number: `0.0.0-dev` in `packages/cli/package.json` and
`packages/shim-node/package.json`, `0.0.0.dev0` in `packages/shim-python/pyproject.toml`.

- The Go binary version is injected at build time via `-ldflags -X main.version={{.Version}}`.
  A binary built without it reports the module version from its build information when that is a
  release, as for `go install …/core/cmd/rewynd@vX.Y.Z`, and `0.0.0-dev` otherwise.
- npm package versions are stamped from the tag by `scripts/release/build-npm.mjs`.
- The PyPI package version is stamped from the tag in the workflow, and `rewynd.__version__` reads
  it from the installed package's metadata.
- `core/vX.Y.Z` and `sdk/go/vX.Y.Z` are pushed at the release commit by the workflow. Go takes
  them only while the major version is 0 or 1: before a v2 release, rename the modules to
  `…/core/v2` and `…/sdk/go/v2` (Go's semantic import versioning), or `go install …@latest`
  ignores the tag, builds a pseudo-version and reports `0.0.0-dev`.

## Local dry run (no publishing)

Run it in a throwaway clone, so the dry-run tag can never reach `origin`:

```bash
go install github.com/goreleaser/goreleaser/v2@latest
git clone . "$TMPDIR/rewynd-dry-run" && cd "$TMPDIR/rewynd-dry-run"
git tag v9.9.9
goreleaser release --clean --skip=publish,announce   # binaries + archives into ./dist
node scripts/release/build-npm.mjs v9.9.9            # the npm packages, stamped
sed -i 's/^version = .*/version = "9.9.9"/' packages/shim-python/pyproject.toml
python -m build packages/shim-python                 # the launcher-only wheel and the sdist
python scripts/release/build-wheels.py               # one platform wheel per target, from ./dist
python scripts/release/check-wheels.py release       # checksums, tags, sizes and pip resolution
node scripts/release/check-versions.mjs --expect 9.9.9 --dist dist --npm packages \
  --wheels packages/shim-python/dist                 # every artifact reports 9.9.9
```

`goreleaser release --snapshot` builds the same set without a tag, but names it
`<next patch>-snapshot`, a version no wheel can carry, so the version check needs the tag.

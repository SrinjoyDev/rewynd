# rewynd — Python capture shim

Zero-config OpenTelemetry capture for Python backends, exporting to the local
[rewynd](https://github.com/SrinjoyDev/rewynd) core. Same recorder, same TUI/CLI/MCP — for Python.

```bash
pip install rewynd

rewynd-run uvicorn app:app               # FastAPI / Starlette
rewynd-run flask --app app run           # Flask
rewynd-run gunicorn app:app              # WSGI
rewynd-run python manage.py runserver    # Django
```

`pip install rewynd` also installs the rewynd core as the `rewynd` command, the same binary as the
GitHub Release, on Linux (x86_64 and aarch64, glibc or musl), macOS 12 or later (Intel and Apple
silicon) and Windows (x64 and ARM64). When no core is running, `rewynd-run` starts it in the
background and prints `rewynd: recording (core started on 127.0.0.1:4318)`; the core keeps
recording after your app exits. On any other platform pip installs `rewynd-run` alone: it records
into a core that is already running, and otherwise tells you to get `rewynd` from
`npm i -D @rewynd/cli` or a [release archive](https://github.com/SrinjoyDev/rewynd/releases).

Then in another terminal: `rewynd tui` (or `rewynd ls` / `rewynd watch`). It captures HTTP
requests, DB queries (psycopg2 / SQLAlchemy), outbound calls (requests / httpx), and
trace-correlated logs — with N+1 and slow-query detection, exactly like the Node shim. These are
what OpenTelemetry's own instrumentation covers; verified in this release: FastAPI, Flask,
psycopg2 and `logging`.

**Query parameters.** `rewynd-run` records the values bound to each `psycopg2` query, as one string
under the key `values` (for example `(1,)`), and does the same for `psycopg` (version 3) once your
app installs `opentelemetry-instrumentation-psycopg`, which this package does not install. Other
drivers (`asyncpg`, `mysql-connector-python`, `pymysql`, `mysqlclient`, `sqlite3`, `aiopg`) are
recorded with their statement only, and SQLAlchemy's own spans carry no values. Before anything is
stored, the core replaces the whole `values` string with `[redacted]` when the statement touches a
sensitive column such as `password`, and redacts credential-shaped values anywhere.
`REWYND_CAPTURE_PARAMS=0` turns parameter capture off.

**Response bodies are not captured** in this release.

`rewynd-run` wraps OpenTelemetry's auto-instrumentation, points it at the core
(`http://127.0.0.1:4318`) and, where `rewynd` is installed, runs your app through `rewynd run`, so
your app's exit code and Ctrl+C behave the same on every OS. It never records in production:
under `REWYND_ENV=production` (or, when `REWYND_ENV` is unset, `ENV=production`) it prints a notice
and runs your command as-is, with no instrumentation, no `OTEL_*` settings added and no core
started, unless `REWYND_FORCE=1`.

## Company mirrors and offline installs

Nothing is downloaded when rewynd installs or first runs: the binary is inside the wheel. Company
PyPI mirrors such as Artifactory or Nexus proxy the rewynd wheels like any other package, so
`pip install rewynd` through your mirror is all it takes. Offline, fetch the wheels on a machine
with an index, using the same Python version as the target, then install from that directory:

```bash
pip download rewynd --platform manylinux_2_17_x86_64 --only-binary=:all: -d wheels
# copy the wheels directory to the offline machine
pip install --no-index --find-links wheels rewynd
```

Use the target's tag for `--platform`: `manylinux_2_17_x86_64` or `manylinux_2_17_aarch64` (Linux
with glibc), `musllinux_1_1_x86_64` or `musllinux_1_1_aarch64` (Alpine and other musl Linux),
`macosx_12_0_x86_64` or `macosx_12_0_arm64` (macOS), `win_amd64` or `win_arm64` (Windows).

#!/usr/bin/env python3
"""Run one example under `rewynd run` (`rewynd-run` for Python), call its routes, and check what
rewynd recorded through `rewynd show --json` (release check, REWYND-056 AC-1).

    python3 scripts/release-check/examples.py <example> --out <dir>

<example> is one of: express-postgres, fastify-postgres, fastapi-postgres, go-service,
distributed, jobs, java-spring, dotnet-aspnet. Each app is started with its documented command
from its own folder, under a REWYND_HOME of its own. `rewynd` on PATH must be the core built from
this checkout, and nothing may answer on 127.0.0.1:4318, because `rewynd run` records into
whatever core answers there.

What each example needs beforehand:
- express-postgres, fastify-postgres: `pnpm install`. Both start through tsx's loader,
  `node --import tsx src/server.ts`, the same TypeScript run as `npm run dev` (`tsx
  src/server.ts`) without tsx's command-line wrapper, which opens a unix socket for its IPC and so
  cannot start where unix sockets are refused (as in a sandbox).
- express-postgres, fastify-postgres, fastapi-postgres: DATABASE_URL naming a Postgres such as
  CONTRIBUTING.md's postgres:16-alpine container (express-postgres boots an embedded one without
  it). fastapi-postgres reads the schema the Node examples create, so it is created here when
  missing.
- fastapi-postgres: first on PATH, a virtual environment holding packages/shim-python, the
  example's requirements.txt and this checkout's core as bin/rewynd, where a platform wheel puts
  it: `rewynd-run` takes the core in its own environment, then in the user scripts directory
  (~/.local/bin), and only then the one on PATH.
- go-service: Go; java-spring: `mvn package` and Java 25; dotnet-aspnet: `dotnet publish -o out`.

Every request carries a secret made up for this run: an AWS-key-shaped value in its query string
(in an X-Ref header where a query string would miss the route, or in the path where the
instrumentation records no query) and a bearer token in its Authorization header. The check
passes only if neither ever appears in what rewynd shows or in any file under REWYND_HOME, and the
request shows the redaction marker wherever its instrumentation records the value. The secrets are
never printed: app output saved to <dir> has them replaced.

Prints TAP, one line per check, and writes each request's `rewynd show --json` to
<dir>/<example>/. Exit code 0 when every check passes. Standard library only, Python 3.10+, POSIX.
"""

from __future__ import annotations

import argparse
import json
import os
import random
import shutil
import signal
import socket
import sqlite3
import string
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parents[2]
EXAMPLES = ROOT / "examples"
OTLP = ("127.0.0.1", 4318)
SECRET = "{secret}"  # in a Call's url: put the AWS-key-shaped secret in the path, not the query
AWS_MARKER = "[redacted:aws_key]"
NODE_SERVICE = {"express-postgres": "@rewynd/example-express-postgres",
                "fastify-postgres": "@rewynd/example-fastify-postgres"}
TSX = ["node", "--import", "tsx", "src/server.ts"]
DOTNET_RUN = ["env", "OTEL_DOTNET_AUTO_TRACES_ENTITYFRAMEWORKCORE_INSTRUMENTATION_ENABLED=false",
              "sh", "out/instrument.sh", "dotnet", "out/dotnet-shop.dll"]
JAVA_RUN = ["java", "-javaagent:target/opentelemetry-javaagent.jar",
            "-Dotel.instrumentation.jdbc.experimental.capture-query-parameters=true",
            "-jar", "target/java-spring.jar"]
# The schema and rows the Node examples create (examples/fastify-postgres/src/db.ts), which
# examples/fastapi-postgres reads but does not create.
SEED = """
import sys, psycopg2
with psycopg2.connect(sys.argv[1]) as conn, conn.cursor() as cur:
    cur.execute('''
      CREATE TABLE IF NOT EXISTS users (id SERIAL PRIMARY KEY, name TEXT NOT NULL);
      CREATE TABLE IF NOT EXISTS posts (id SERIAL PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id), title TEXT NOT NULL);
      CREATE TABLE IF NOT EXISTS orders (id SERIAL PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id), total NUMERIC NOT NULL);''')
    cur.execute('SELECT COUNT(*) FROM users')
    if cur.fetchone()[0] == 0:
        for u in range(1, 11):
            cur.execute('INSERT INTO users (name) VALUES (%s)', (f'user{u}',))
        for p in range(1, 31):
            cur.execute('INSERT INTO posts (user_id, title) VALUES (%s, %s)', ((p - 1) % 10 + 1, f'post {p}'))
"""


@dataclass
class App:
    name: str
    command: list[str]
    cwd: Path
    env: dict[str, str] = field(default_factory=dict)
    port: int | None = None  # a server, ready once it listens; None runs to completion
    start_timeout: float = 90


@dataclass
class Call:
    """One request and what its recording must hold."""

    method: str
    url: str  # port and path; the secret query is added
    status: int
    service: str
    body: dict | None = None
    route: str | None = None
    queries: tuple[str, list[str] | None] | None = None  # a statement part and its params' values
    params_none: str | None = None  # a statement part whose query must carry no params
    logs: tuple[str, str] | None = None  # (source, a message part) under the request's id
    exception: str | None = None  # part of "type: message"
    outbound: tuple[str, str, int] | None = None  # method, URL part, status
    span_services: tuple[str, ...] = ()
    detection: str | None = None
    marker: str | None = None  # the redaction marker the AWS-key-shaped secret must leave
    secret_in: str = "query"  # where that secret goes: "query", or "header" (X-Ref); SECRET puts it in the path
    header_marker: bool = False  # the Authorization header is recorded, as "[redacted]"

    @property
    def path(self) -> str:
        """The path as recorded: a secret in it is stored as the AWS key marker."""
        return "/" + self.url.split("/", 1)[1].replace(SECRET, AWS_MARKER)


@dataclass
class Job:
    """A recorded flow nobody calls: a queue job the worker runs."""

    method: str
    path: str
    count: int
    service: str
    failed: int
    exception: str
    logs: tuple[str, str]
    outbound: tuple[str, str]


def examples(database_url: str | None) -> dict[str, tuple[list[App], list[Call], list[Job]]]:
    db = {"DATABASE_URL": database_url} if database_url else {}
    ex = EXAMPLES
    users = "SELECT id, title FROM posts WHERE user_id ="
    node_calls = lambda name, port: [  # noqa: E731
        Call("GET", f"{port}/api/feed", 200, NODE_SERVICE[name], logs=("pino", "fetching feed"),
             params_none="ORDER BY id DESC", marker=AWS_MARKER, header_marker=True),
        Call("GET", f"{port}/api/users", 200, NODE_SERVICE[name], queries=(users, ["1"]),
             logs=("pino", "listing users"), detection="n_plus_one"),
        Call("POST", f"{port}/api/orders", 500, NODE_SERVICE[name], body={"userId": 1},
             queries=("INSERT INTO orders", ["1", "null"]),
             exception='null value in column "total"', logs=("pino", "creating order")),
    ]
    return {
        "express-postgres": (
            [App("app", ["rewynd", "run", "--", *TSX], ex / "express-postgres", {"PORT": "41001", **db}, 41001)],
            node_calls("express-postgres", 41001),
            [],
        ),
        "fastify-postgres": (
            [App("app", ["rewynd", "run", "--", *TSX], ex / "fastify-postgres", {"PORT": "41002", **db}, 41002)],
            node_calls("fastify-postgres", 41002) + [
                Call("GET", "41002/api/proxy", 200, NODE_SERVICE["fastify-postgres"],
                     outbound=("GET", "/api/feed", 200))],
            [],
        ),
        "fastapi-postgres": (
            [App("app", ["rewynd-run", "uvicorn", "app:app", "--port", "41003"],
                 ex / "fastapi-postgres", db, 41003)],
            [
                Call("GET", "41003/api/feed", 200, "fastapi-postgres", logs=("logging", "fetching feed"),
                     marker=AWS_MARKER),
                Call("GET", "41003/api/users", 200, "fastapi-postgres", queries=(users, ["(1,)"]),
                     logs=("logging", "listing users"), detection="n_plus_one"),
                Call("POST", "41003/api/orders", 500, "fastapi-postgres",
                     queries=("INSERT INTO orders", ["(1, None)"]), exception="NotNullViolation"),
            ],
            [],
        ),
        "go-service": (
            [App("app", ["rewynd", "run", "--", "go", "run", "."], ex / "go-service", {}, 8090, 300)],
            # otelhttp records the path alone, no query and no headers: the path carries the secret.
            [Call("GET", "8090/api/widgets", 200, "widgets",
                  params_none="SELECT id, name FROM widgets WHERE active = $1"),
             Call("GET", f"8090/api/widgets/{SECRET}", 404, "widgets", marker=AWS_MARKER)],
            [],
        ),
        # gateway.mjs and sink.mjs match req.url exactly, so a query string would miss the route.
        "distributed": (
            [App("billing", ["rewynd", "run", "--", "node", "billing.mjs"], ex / "distributed",
                 {"REWYND_SERVICE": "billing"}, 3001),
             App("gateway", ["rewynd", "run", "--", "node", "gateway.mjs"], ex / "distributed",
                 {"REWYND_SERVICE": "gateway"}, 3000)],
            [Call("POST", "3000/api/checkout", 200, "gateway", outbound=("POST", "localhost:3001/charge", 200),
                  span_services=("gateway", "billing"), marker=AWS_MARKER, secret_in="header", header_marker=True)],
            [],
        ),
        "jobs": (
            [App("sink", ["rewynd", "run", "--", "node", "sink.mjs"], ex / "jobs", {"REWYND_SERVICE": "sink"}, 3002),
             App("worker", ["rewynd", "run", "--", "node", "worker.mjs"], ex / "jobs", {"REWYND_SERVICE": "worker"})],
            [Call("POST", "3002/charge", 200, "sink", body={"amount": 5}, marker=AWS_MARKER, secret_in="header",
                  header_marker=True)],
            [Job("process", "orders.created", 3, "worker", 1, "charge failed: 422",
                 ("console", "job "), ("POST", "localhost:3002/charge"))],
        ),
        "java-spring": (
            [App("app", ["rewynd", "run", "--", *JAVA_RUN], ex / "java-spring", {"SERVER_PORT": "41004"}, 41004, 180)],
            [
                Call("GET", "41004/api/users/1", 200, "spring-shop", route="/api/users/{id}",
                     queries=("FROM users WHERE id = ?", ["1"]), logs=("", "looked up user 1"),
                     marker=AWS_MARKER),
                Call("GET", "41004/api/users", 200, "spring-shop", detection="n_plus_one"),
                Call("GET", "41004/api/pay", 502, "spring-shop", outbound=("POST", "/stub/charge", 502)),
                Call("POST", "41004/api/orders", 500, "spring-shop", exception="NULL not allowed for column"),
            ],
            [],
        ),
        "dotnet-aspnet": (
            [App("app", ["rewynd", "run", "--", *DOTNET_RUN], ex / "dotnet-aspnet", {"PORT": "41005"}, 41005, 180)],
            [
                # The instrumentation stores query values as "Redacted" itself, so only a path
                # carries the secret as far as the core.
                Call("GET", "41005/api/users/1", 200, "dotnet-shop", params_none='FROM "Users"',
                     logs=("", "Looked up user 1")),
                Call("GET", f"41005/api/users/1/{SECRET}", 404, "dotnet-shop", marker=AWS_MARKER),
                Call("GET", "41005/api/users", 200, "dotnet-shop", detection="n_plus_one"),
                Call("GET", "41005/api/pay", 502, "dotnet-shop", outbound=("POST", "/stub/charge", 502)),
                Call("POST", "41005/api/orders", 500, "dotnet-shop",
                     exception="NOT NULL constraint failed: Orders.Item"),
            ],
            [],
        ),
    }


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description="Run one example under rewynd and check its recording.")
    parser.add_argument("example", choices=sorted(examples(None)))
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args(argv)
    apps, calls, jobs = examples(os.environ.get("DATABASE_URL"))[args.example]
    out = args.out.resolve() / args.example
    out.mkdir(parents=True, exist_ok=True)

    rewynd = shutil.which("rewynd")
    print("TAP version 13")
    print(f"# example {args.example}; rewynd {rewynd} ({run(['rewynd', 'version']).strip()})")
    if answers(OTLP):
        return bail("a core already answers on 127.0.0.1:4318; run where none does")
    if args.example in ("fastify-postgres", "fastapi-postgres") and "DATABASE_URL" not in os.environ:
        return bail("set DATABASE_URL to a Postgres")
    if args.example == "fastapi-postgres":
        subprocess.run(["python", "-c", SEED, os.environ["DATABASE_URL"]], check=True)

    home = Path(tempfile.mkdtemp(prefix=f"rewynd-home-{args.example}-"))
    env = {k: v for k, v in os.environ.items()
           if not k.startswith(("REWYND_", "OTEL_")) and k not in ("NODE_OPTIONS", "DATABASE_URL")}
    env["REWYND_HOME"] = str(home)
    os.environ.clear()
    os.environ.update(env)  # every rewynd command below reads this recording
    print(f"# REWYND_HOME {home}")

    aws = "AKIA" + "".join(random.choices(string.ascii_uppercase + "234567", k=16))
    token = "".join(random.choices(string.ascii_letters + string.digits, k=32))
    secrets = (aws, token)
    since = time.time_ns()
    procs: list[tuple[App, subprocess.Popen, Any]] = []
    results: list[tuple[str, bool, Any]] = []
    try:
        for app in apps:
            log = open(out / f"{app.name}.log", "w+")
            proc = subprocess.Popen(app.command, cwd=app.cwd, env={**env, **app.env}, stdout=log,
                                    stderr=subprocess.STDOUT, start_new_session=True)
            procs.append((app, proc, log))
            shown = [f"{k}={'<set>' if k == 'DATABASE_URL' else v}" for k, v in app.env.items()]
            print(f"# $ {' '.join(shown + app.command)}   (in examples/{app.cwd.name})")
            if app.port is None:
                code = proc.wait(timeout=app.start_timeout)
                results.append((f"{app.name} runs to completion with exit code 0", code == 0, code))
            elif not wait_port(app.port, proc, app.start_timeout):
                return bail(f"{app.name} did not listen on 127.0.0.1:{app.port}", procs, secrets)

        exe = os.path.realpath(shutil.which("rewynd") or "rewynd")
        results.append((f"the only core recording this run is {exe}", cores() == [exe], cores()))
        answers_got = []
        for c in calls:
            answers_got.append(send(c, aws, token))
        results.append(("each route answers as the example intends",
                        all(got == c.status for c, got in zip(calls, answers_got)),
                        [f"{c.method} {c.path} -> {got}" for c, got in zip(calls, answers_got)]))

        want = [(c.method, c.path) for c in calls] + [(j.method, j.path) for j in jobs for _ in range(j.count)]
        listed = wait_recorded(since, want, timeout=60)
        (out / "ls.json").write_text(json.dumps(listed, indent=2))
        shows: dict[str, dict] = {}
        for i, r in enumerate(sorted(listed, key=lambda r: r["started_at"]), 1):
            show = json.loads(run(["rewynd", "show", r["id"], "--json"]))
            shows[r["id"]] = show
            slug = "".join(ch if ch.isalnum() or ch in "-." else "_" for ch in r["path"].split("?")[0].strip("/"))
            name = f"{i:02d}-{r['method']}-{slug or 'root'}.show.json"
            (out / name).write_text(json.dumps(show, indent=2))
        results += checks(calls, jobs, listed, shows)
        results += secret_checks(secrets, shows, home)
        if args.example == "distributed":
            results.append(unattributed_console(home))
    finally:
        for app, proc, log in procs:
            stop(proc)
            scrub(log, out / f"{app.name}.log", secrets)
        stop_cores()

    failed = report(results)
    print(f"# show --json files in {out}")
    return 1 if failed else 0


def send(c: Call, aws: str, token: str) -> int:
    port, path = c.url.split("/", 1)
    headers = {"Authorization": f"Bearer {token}"}
    if SECRET in path:
        path = path.replace(SECRET, aws)
    elif c.secret_in == "header":
        headers["X-Ref"] = aws
    else:
        path = f"{path}?ref={aws}"
    data = json.dumps(c.body).encode() if c.body is not None else None
    if data:
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(f"http://127.0.0.1:{port}/{path}", data=data, method=c.method, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=60) as res:
            res.read()
            return res.status
    except urllib.error.HTTPError as err:
        return err.code


def wait_recorded(since: int, want: list[tuple[str, str]], timeout: float) -> list[dict]:
    """This run's requests, once every wanted one is listed and nothing changes for a second."""
    deadline, last = time.monotonic() + timeout, None
    while True:
        listed = [r for r in json.loads(run(["rewynd", "ls", "--json"]) or "null") or [] if r["started_at"] >= since]
        keys = sorted((r["method"], r["path"].split("?")[0]) for r in listed)
        snapshot = sorted((r["id"], json.dumps(r["counts"], sort_keys=True), r["status_code"]) for r in listed)
        if all(keys.count(k) >= want.count(k) for k in set(want)) and snapshot == last:
            return listed
        if time.monotonic() > deadline:
            return listed
        last = snapshot
        time.sleep(1)


def checks(calls: list[Call], jobs: list[Job], listed: list[dict], shows: dict[str, dict]):
    for c in calls:
        mine = [r for r in listed if r["method"] == c.method and r["path"].split("?")[0] == c.path]
        show = shows.get(mine[0]["id"], {}) if len(mine) == 1 else {}
        rid, label = show.get("id"), f"{c.method} {c.path}"
        yield (f"{label} is recorded once, under service {c.service!r}, with status {c.status}",
               len(mine) == 1 and show.get("service") == c.service and show.get("status_code") == c.status,
               [(r["id"], r.get("service"), r["status_code"]) for r in mine])
        if c.route:
            yield (f"{label} has route {c.route}", show.get("route") == c.route, show.get("route"))
        queries = [q for q in show.get("queries", []) if q.get("request_id") == rid]
        if c.queries:
            part, values = c.queries
            q = next((q for q in queries if part in q.get("statement", "")), {})
            got = [p.get("value") for p in q.get("params") or []]
            yield (f"{label} records the query {part!r} with params {values}",
                   got == values, {"statement": q.get("statement"), "params": q.get("params")})
        if c.params_none:
            q = next((q for q in queries if c.params_none in q.get("statement", "")), None)
            yield (f"{label} records the query {c.params_none!r}; its driver reports no params",
                   q is not None and not q.get("params"), q and {"statement": q.get("statement"), "params": q.get("params")})
        if c.logs:
            source, part = c.logs
            logs = [l for l in show.get("logs", []) if l.get("request_id") == rid and part in l.get("message", "")
                    and (not source or l.get("source") == source)]
            yield (f"{label} records the log {part!r}" + (f" from source {source}" if source else "") + " under its request id",
                   len(logs) >= 1, [(l.get("source"), l.get("level"), l.get("message")) for l in show.get("logs", [])])
        if c.exception:
            exc = [e for e in show.get("exceptions", []) if c.exception in f"{e.get('type')}: {e.get('message')}"]
            yield (f"{label} records the exception {c.exception!r} once",
                   len(exc) == 1 and exc[0].get("request_id") == rid,
                   [(e.get("type"), (e.get("message") or "")[:160]) for e in show.get("exceptions", [])])
        if c.outbound:
            method, part, status = c.outbound
            got = [(o.get("method"), o.get("url"), o.get("status_code")) for o in show.get("outbound", [])]
            yield (f"{label} records the outbound {method} …{part} -> {status}",
                   any(m == method and part in (u or "") and s == status for m, u, s in got), got)
        if c.span_services:
            got = sorted({s.get("service") for s in show.get("spans", [])})
            yield (f"{label} is one trace across services {', '.join(c.span_services)}",
                   set(c.span_services) <= set(got), got)
        if c.detection:
            got = [d.get("type") for d in show.get("detections", [])]
            yield (f"{label} carries a {c.detection} detection", c.detection in got, got)
        if c.marker:
            where = paths_of(show, c.marker)
            within = "path" if SECRET in c.url else {"query": "query string", "header": "X-Ref header"}[c.secret_in]
            yield (f"{label}: the AWS-key-shaped secret in its {within} is stored as {c.marker}", bool(where), where)
        if c.header_marker:
            auth = ((show.get("request") or {}).get("headers") or {}).get("authorization")
            span_auth = [s.get("attributes", {}).get("rewynd.request.headers") for s in show.get("spans", [])]
            yield (f"{label}: its Authorization header is stored as [redacted]",
                   auth == "[redacted]" or any('"authorization":"[redacted]"' in (h or "") for h in span_auth),
                   auth)
    for j in jobs:
        mine = [shows[r["id"]] for r in listed if r["method"] == j.method and r["path"] == j.path]
        failed = [s for s in mine if s.get("error")]
        yield (f"{j.count} {j.method} {j.path} job flows are recorded under service {j.service!r}, {j.failed} failed",
               len(mine) == j.count and all(s.get("service") == j.service and s.get("kind") == "job" for s in mine)
               and len(failed) == j.failed,
               [(s.get("id"), s.get("service"), s.get("kind"), s.get("error")) for s in mine])
        exc = [e for s in failed for e in s.get("exceptions", []) if j.exception in (e.get("message") or "")]
        yield (f"the failed job records the exception {j.exception!r}", len(exc) == len(failed) >= 1,
               [(e.get("type"), e.get("message")) for s in failed for e in s.get("exceptions", [])])
        source, part = j.logs
        ok = all(any(l.get("source") == source and part in l.get("message", "") and l.get("request_id") == s["id"]
                     for l in s.get("logs", [])) for s in mine)
        yield (f"each job records its console line from source {source} under its own id", ok and bool(mine),
               [[(l.get("source"), l.get("message")) for l in s.get("logs", [])] for s in mine])
        method, part = j.outbound
        ok = all(any(o.get("method") == method and part in (o.get("url") or "") for o in s.get("outbound", []))
                 for s in mine)
        yield (f"each job records its outbound {method} …{part}", ok and bool(mine),
               [[(o.get("method"), o.get("url"), o.get("status_code")) for o in s.get("outbound", [])] for s in mine])


def secret_checks(secrets: tuple[str, ...], shows: dict[str, dict], home: Path):
    shown = json.dumps(shows)
    yield ("no rewynd show --json output holds either secret", not any(s in shown for s in secrets),
           [i for i, s in enumerate(secrets) if s in shown])
    files = [p for p in home.rglob("*") if p.is_file()]
    holding = [str(p.relative_to(home)) for p in files if any(s.encode() in p.read_bytes() for s in secrets)]
    yield (f"no file under REWYND_HOME holds either secret ({len(files)} files read)",
           bool(files) and not holding, holding or sorted(str(p.relative_to(home)) for p in files))


def unattributed_console(home: Path):
    """console.log at startup belongs to no request, so no command shows it: read the store."""
    db = sqlite3.connect(f"file:{home / 'rewynd.sqlite'}?mode=ro", uri=True)
    rows = db.execute("SELECT message, source, COALESCE(request_id, '') FROM logs "
                      "WHERE message LIKE '%listening on :300%' ORDER BY message").fetchall()
    db.close()
    want = [("billing listening on :3001", "console", ""), ("gateway listening on :3000", "console", "")]
    return ("each service's startup console.log is stored as a console log that belongs to no request",
            [tuple(r) for r in rows] == want, rows)


def paths_of(value: Any, needle: str, path: str = "") -> list[str]:
    """The JSON paths in value whose string holds needle."""
    if isinstance(value, dict):
        return [p for k, v in value.items() for p in paths_of(v, needle, f"{path}.{k}")]
    if isinstance(value, list):
        return [p for i, v in enumerate(value) for p in paths_of(v, needle, f"{path}[{i}]")]
    return [path.lstrip(".")] if isinstance(value, str) and needle in value else []


def report(results) -> int:
    print(f"1..{len(results)}")
    failed = 0
    for i, (name, ok, details) in enumerate(results, 1):
        print(f"{'ok' if ok else 'not ok'} {i} - {name}")
        print(f"  # {json.dumps(details)[:1500]}")
        failed += not ok
    return failed


def bail(reason: str, procs=(), secrets=()) -> int:
    print(f"Bail out! {reason}")
    for app, proc, log in procs:
        stop(proc)
        log.seek(0)
        text = log.read()
        for s in secrets:
            text = text.replace(s, "<secret>")
        print(f"--- {app.name} output ---\n{text[-6000:]}", file=sys.stderr)
    stop_cores()
    return 1


def run(cmd: list[str]) -> str:
    return subprocess.run(cmd, check=True, capture_output=True, text=True, timeout=60).stdout


def answers(addr: tuple[str, int]) -> bool:
    try:
        socket.create_connection(addr, timeout=0.5).close()
        return True
    except OSError:
        return False


def wait_port(port: int, proc: subprocess.Popen, timeout: float) -> bool:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline and proc.poll() is None:
        if answers(("127.0.0.1", port)):
            return True
        time.sleep(0.25)
    return False


def stop(proc: subprocess.Popen) -> None:
    if proc.poll() is None:
        os.killpg(proc.pid, signal.SIGTERM)
        try:
            proc.wait(timeout=20)
        except subprocess.TimeoutExpired:
            os.killpg(proc.pid, signal.SIGKILL)
            proc.wait()


def scrub(log, dest: Path, secrets: tuple[str, ...]) -> None:
    log.flush()
    log.seek(0)
    text = log.read()
    log.close()
    for s in secrets:
        text = text.replace(s, "<secret>")
    dest.write_text(text)


def serving() -> list[tuple[int, str]]:
    """Each `rewynd serve` process and its executable: the cores `rewynd run` started."""
    found = []
    for proc in Path("/proc").glob("[0-9]*"):
        try:
            argv = (proc / "cmdline").read_bytes().split(b"\0")
        except OSError:
            continue
        if len(argv) > 1 and argv[1] == b"serve" and os.path.basename(argv[0]) == b"rewynd":
            found.append((int(proc.name), argv[0].decode()))
    return found


def cores() -> list[str]:
    return sorted({exe for _, exe in serving()})


def stop_cores() -> None:
    for pid, _ in serving():
        os.kill(pid, signal.SIGTERM)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

#!/usr/bin/env python3
"""Run the ASP.NET Core example under rewynd, call its four endpoints, and check what rewynd recorded.

    PORT=8080 python3 check_recording.py -- <the command that runs the app>

The command is the README's `rewynd run -- env ... sh out/instrument.sh dotnet out/dotnet-shop.dll`.
The script starts it, waits for the app's port, sends the four requests, stops the app (rewynd run
relays SIGTERM, and the instrumentation flushes what it holds), then reads the recording back
through `rewynd ls --service`, `rewynd show --json` and `rewynd diagnose --json` and prints one TAP
line per check (REQ-151 criteria 1 to 3). Only requests that started after the script did count, so
a buffer that already holds older requests does not change the result. Exit code 0 when every check
passes. `rewynd` must be on PATH and read the database the app records into.

Standard library only, on Python 3.9 or later; POSIX (the CI job runs on ubuntu-latest).
"""

from __future__ import annotations

import json
import os
import re
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from typing import Any

SERVICE = "dotnet-shop"  # the entry assembly's name, which the instrumentation records the app under
# What each endpoint must answer: method, path, status.
CALLS = [
    ("GET", "/api/users/1", 200),
    ("GET", "/api/users", 200),
    ("GET", "/api/pay", 502),
    ("POST", "/api/orders", 500),
]
# ILogger's Information level: the instrumentation sends the severity text "Information", which
# rewynd stores lower-cased.
INFO = "information"
# The failing insert's cause, the SQLite driver's exception, recorded on the driver's span; and EF
# Core's wrapper around it, which EF Core logs and the app logs again. The .NET log exporter names
# a log record's exception by its short type name.
SQLITE_ERROR, NOT_NULL = "Microsoft.Data.Sqlite.SqliteException", "NOT NULL constraint failed: Orders.Item"
EF_WRAPPER = "DbUpdateException"
# diagnose lists detections before exceptions; a cold first insert can run past the 100 ms
# slow-query threshold, so a detection may come ahead of the exception.
DETECTIONS = ("n_plus_one", "slow_query", "slow_request", "duplicate_outbound")
# A message template placeholder such as {Count}: what a log body holds when the instrumentation
# sends the template instead of the formatted message.
PLACEHOLDER = re.compile(r"\{[A-Za-z_][A-Za-z0-9_]*\}")


def main(argv: list[str]) -> int:
    if "--" not in argv or argv.index("--") == len(argv) - 1:
        print(__doc__, file=sys.stderr)
        return 2
    command = argv[argv.index("--") + 1 :]
    base = f"http://127.0.0.1:{os.environ.get('PORT', '8080')}"

    since = time.time_ns()
    with tempfile.TemporaryFile("w+") as log:
        app = subprocess.Popen(command, stdout=log, stderr=subprocess.STDOUT, start_new_session=True)
        try:
            if not wait_for_port(base, app, timeout=120):
                return bail("the app did not start listening on " + base, log)
            answers = [(method, path, want, *call(method, base + path)) for method, path, want in CALLS]
        finally:
            stop(app)
        try:
            recorded = wait_for_recording(since, len(CALLS), timeout=30)
        except RuntimeError as err:
            return bail(str(err), log)
        failed = report(checks(answers, recorded))
        if failed:
            dump(log)
        return 1 if failed else 0


def wait_for_port(base: str, app: subprocess.Popen, timeout: float) -> bool:
    host, port = base.rsplit("/", 1)[1].split(":")
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline and app.poll() is None:
        try:
            socket.create_connection((host, int(port)), timeout=1).close()
            return True
        except OSError:
            time.sleep(0.25)
    return False


def call(method: str, url: str) -> tuple[int, Any]:
    """The answer's status and its JSON body (None when it has none)."""
    req = urllib.request.Request(url, method=method)
    try:
        with urllib.request.urlopen(req, timeout=30) as res:
            status, body = res.status, res.read()
    except urllib.error.HTTPError as err:
        status, body = err.code, err.read()
    try:
        return status, json.loads(body)
    except ValueError:
        return status, None


def stop(app: subprocess.Popen) -> None:
    if app.poll() is None:
        app.send_signal(signal.SIGTERM)
        try:
            app.wait(timeout=30)
        except subprocess.TimeoutExpired:
            os.killpg(app.pid, signal.SIGKILL)
            app.wait()


def rewynd(*args: str):
    out = subprocess.run(["rewynd", *args], check=True, capture_output=True, text=True).stdout
    return json.loads(out) if out.strip() else None


def wait_for_recording(since: int, want: int, timeout: float) -> dict:
    """The requests of this run, by "METHOD path", once `want` are recorded and nothing changes."""
    deadline, last = time.monotonic() + timeout, None
    while True:
        listed = [r for r in rewynd("ls", "--service", SERVICE, "--json") or [] if r["started_at"] >= since]
        snapshot = sorted((r["id"], json.dumps(r["counts"], sort_keys=True)) for r in listed)
        if len(listed) >= want and snapshot == last:
            break
        if time.monotonic() > deadline:
            raise RuntimeError(f"rewynd recorded {len(listed)} of {want} requests for {SERVICE} within {timeout:.0f}s")
        last = snapshot
        time.sleep(0.5)
    out: dict[str, Any] = {"listed": listed}
    for r in listed:
        key = f"{r['method']} {r['path']}"
        out[key] = {"show": rewynd("show", r["id"], "--json"), "diagnose": rewynd("diagnose", r["id"], "--json")}
    return out


def logs_of(show: dict) -> list[tuple[str, str]]:
    """(level, message) of each log line recorded under the request's own id."""
    return [(l.get("level"), l.get("message")) for l in show.get("logs", []) if l.get("request_id") == show.get("id")]


def checks(answers, rec):
    """(name, ok, details) for every check, in order."""
    got = [f"{m} {p} {code}" for m, p, _, code, _ in answers]
    yield ("AC-3 the app answers GET /api/users/1 200, GET /api/users 200, GET /api/pay 502, POST /api/orders 500",
           all(code == want for _, _, want, code, _ in answers), got)

    listed = rec["listed"]
    keys = sorted(f"{r['method']} {r['path']}" for r in listed)
    yield (f"AC-3 rewynd ls --service {SERVICE} finds the four requests, each recorded under service {SERVICE}",
           keys == sorted(f"{m} {p}" for m, p, _ in CALLS) and all(r.get("service") == SERVICE for r in listed),
           [f"{r['method']} {r['path']} service={r.get('service')}" for r in listed])

    user = rec.get("GET /api/users/1", {}).get("show") or {}
    yield ("AC-3 GET /api/users/{id} is one request with route /api/users/{id} and status 200",
           keys.count("GET /api/users/1") == 1 and user.get("route") == "/api/users/{id}" and user.get("status_code") == 200,
           {"route": user.get("route"), "status_code": user.get("status_code")})
    rid = user.get("id")
    queries = [q for q in user.get("queries", []) if q.get("statement") and q.get("db_system") == "sqlite" and q.get("request_id") == rid]
    infos = [msg for level, msg in logs_of(user) if level == INFO]
    yield ("AC-3 GET /api/users/{id} has a non-empty sqlite query and one info log, 'Looked up user 1', under its request id",
           len(queries) >= 1 and infos == ["Looked up user 1"],
           {"queries": [(q.get("db_system"), q.get("statement")) for q in user.get("queries", [])], "logs": logs_of(user)})

    users = rec.get("GET /api/users", {}).get("show") or {}
    listing = [a for a in answers if a[1] == "/api/users"][0][4]
    n = len(listing) if isinstance(listing, list) else -1
    yield (f"AC-3 GET /api/users records {n + 1} queries: one for the list of {n} users, then one per user",
           n >= 5 and len(users.get("queries", [])) == n + 1,
           {"users answered": n, "queries": [q.get("statement") for q in users.get("queries", [])]})
    n1 = [d for d in users.get("detections", []) if d.get("type") == "n_plus_one"]
    yield (f"AC-3 GET /api/users carries an n_plus_one detection with a count of {n}, at least 5",
           n >= 5 and [d.get("evidence", {}).get("count") for d in n1] == [n],
           [(d.get("type"), d.get("evidence", {}).get("count")) for d in users.get("detections", [])])
    want = f"Listing {n} users"
    yield (f"AC-3 GET /api/users logs the formatted message '{want}', not its template 'Listing {{Count}} users'",
           any(msg == want for _, msg in logs_of(users)),
           logs_of(users))

    shows = [rec[key].get("show") or {} for key in sorted(k for k in rec if k != "listed")]
    nested = []
    for show in shows:
        query_spans = {q.get("span_id") for q in show.get("queries", [])}
        nested += [(show.get("path"), sp.get("name")) for sp in show.get("spans", [])
                   if sp.get("span_id") in query_spans and sp.get("parent_span_id") in query_spans]
    yield ("AC-3 each database call is one query: no query's span is the child of another query's span",
           bool(shows) and not nested,
           nested)

    pay = rec.get("GET /api/pay", {})
    out = (pay.get("show") or {}).get("outbound", [])
    yield ("AC-3 GET /api/pay records an outbound POST to the stub answering 502",
           any(o.get("method") == "POST" and o.get("url", "").endswith("/stub/charge") and o.get("status_code") == 502 for o in out),
           [(o.get("method"), o.get("url"), o.get("status_code")) for o in out])
    problems = (pay.get("diagnose") or {}).get("problems", [])
    yield ("AC-3 GET /api/pay answers 502 and diagnose lists an outbound_error",
           (pay.get("show") or {}).get("status_code") == 502 and any(p.get("type") == "outbound_error" for p in problems),
           [(p.get("type"), p.get("summary")) for p in problems])

    order = rec.get("POST /api/orders", {})
    show = order.get("show") or {}
    exc = show.get("exceptions", [])
    stored = [(e.get("type"), e.get("message"), bool(e.get("stack"))) for e in exc]
    cause = [e for e in exc if e.get("type") == SQLITE_ERROR and NOT_NULL in (e.get("message") or "")]
    problems = (order.get("diagnose") or {}).get("problems", [])
    first = next((p for p in problems if p.get("type") not in DETECTIONS), {})
    yield (f"AC-3 POST /api/orders answers 500; the cause, {SQLITE_ERROR} '{NOT_NULL}', is recorded exactly once with a stack, and diagnose lists it first after any detections",
           show.get("status_code") == 500 and len(cause) == 1 and bool(cause[0].get("stack"))
           and first.get("type") == "exception" and first.get("summary", "").startswith(f"{SQLITE_ERROR}: "),
           {"status_code": show.get("status_code"), "exceptions": stored, "diagnose": [(p.get("type"), p.get("summary")) for p in problems]})
    wrapper = [e for e in exc if (e.get("type") or "").split(".")[-1] == EF_WRAPPER]
    sent = [(l.get("source"), l.get("message")) for l in show.get("logs", [])
            if wrapper and (l.get("attributes") or {}).get("exception.type") == wrapper[0].get("type")
            and (l.get("attributes") or {}).get("exception.message") == wrapper[0].get("message")]
    yield (f"AC-3 POST /api/orders: EF Core's {EF_WRAPPER}, sent as two log records (EF Core's and the app's), is recorded exactly once",
           len(wrapper) == 1 and bool(wrapper[0].get("stack")) and len(sent) == 2,
           {"exceptions": stored, "log records carrying it": sent})
    pairs = [(e.get("type"), e.get("message")) for e in exc]
    yield ("AC-3 POST /api/orders records exactly those two exceptions, and no (type, message) pair twice",
           len(exc) == 2 and len(cause) == 1 and len(wrapper) == 1 and len(set(pairs)) == len(pairs),
           stored)

    messages = [(show.get("path"), msg) for show in shows for _, msg in logs_of(show)]
    yield ("AC-3 every log line of the four requests is a formatted message, with no {Name} placeholder left",
           bool(messages) and not any(PLACEHOLDER.search(msg or "") for _, msg in messages),
           messages)


def report(results) -> int:
    results = list(results)
    print("TAP version 13")
    print(f"1..{len(results)}")
    failed = 0
    for i, (name, ok, details) in enumerate(results, 1):
        print(f"{'ok' if ok else 'not ok'} {i} - {name}")
        if not ok:
            failed += 1
            print(f"  # got: {json.dumps(details)}")
    return failed


def bail(reason: str, log) -> int:
    print("TAP version 13")
    print(f"Bail out! {reason}")
    dump(log)
    return 1


def dump(log) -> None:
    log.flush()
    log.seek(0)
    print("--- app output ---", file=sys.stderr)
    sys.stderr.write(log.read()[-20000:])


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

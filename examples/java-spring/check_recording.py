#!/usr/bin/env python3
"""Run the Spring example under rewynd, call its four endpoints, and check what rewynd recorded.

    SERVER_PORT=8080 python3 check_recording.py -- <the command that runs the app>

The command is the README's, e.g. `rewynd run -- java -javaagent:... -jar target/java-spring.jar`.
The script starts it, waits for the app's port, sends the four requests, stops the app (rewynd run
relays SIGTERM, and the Java agent flushes what it holds), then reads the recording back through
`rewynd ls --service`, `rewynd show --json` and `rewynd diagnose --json` and prints one TAP line
per check (REQ-150 criteria 1 and 2). Only requests that started after the script did count, so a
buffer that already holds older requests does not change the result. Exit code 0 when every check
passes. `rewynd` must be on PATH and read the database the app records into.

Standard library only, on Python 3.9 or later; POSIX (the CI job runs on ubuntu-latest).
"""

from __future__ import annotations

import json
import os
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from typing import Any

SERVICE = "spring-shop"  # spring.application.name in src/main/resources/application.properties
# What each endpoint must answer: method, path, status.
CALLS = [
    ("GET", "/api/users/1", 200),
    ("GET", "/api/users", 200),
    ("GET", "/api/pay", 502),
    ("POST", "/api/orders", 500),
]
# Exception classes of the JDBC driver and of Spring's data-access layer.
DATA_ACCESS = ("java.sql.", "org.h2.jdbc.", "org.springframework.dao.", "org.springframework.jdbc.")


def main(argv: list[str]) -> int:
    if "--" not in argv or argv.index("--") == len(argv) - 1:
        print(__doc__, file=sys.stderr)
        return 2
    command = argv[argv.index("--") + 1 :]
    base = f"http://127.0.0.1:{os.environ.get('SERVER_PORT', '8080')}"

    since = time.time_ns()
    with tempfile.TemporaryFile("w+") as log:
        app = subprocess.Popen(command, stdout=log, stderr=subprocess.STDOUT, start_new_session=True)
        try:
            if not wait_for_port(base, app, timeout=120):
                return bail("the app did not start listening on " + base, log)
            answers = [(method, path, want, call(method, base + path)) for method, path, want in CALLS]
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


def call(method: str, url: str) -> int:
    req = urllib.request.Request(url, method=method)
    try:
        with urllib.request.urlopen(req, timeout=30) as res:
            return res.status
    except urllib.error.HTTPError as err:
        return err.code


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


def checks(answers, rec):
    """(name, ok, details) for every check, in order."""
    got = [f"{m} {p} {code}" for m, p, _, code in answers]
    yield ("AC-2 the app answers GET /api/users/1 200, GET /api/users 200, GET /api/pay 502, POST /api/orders 500",
           all(code == want for _, _, want, code in answers), got)

    listed = rec["listed"]
    keys = sorted(f"{r['method']} {r['path']}" for r in listed)
    yield (f"AC-3 rewynd ls --service {SERVICE} finds the four requests, each recorded under service {SERVICE}",
           keys == sorted(f"{m} {p}" for m, p, _ in CALLS) and all(r.get("service") == SERVICE for r in listed),
           [f"{r['method']} {r['path']} service={r.get('service')}" for r in listed])

    user = rec.get("GET /api/users/1", {}).get("show") or {}
    yield ("AC-2 GET /api/users/{id} is one request with route /api/users/{id} and status 200",
           keys.count("GET /api/users/1") == 1 and user.get("route") == "/api/users/{id}" and user.get("status_code") == 200,
           {"route": user.get("route"), "status_code": user.get("status_code")})
    rid = user.get("id")
    queries = [q for q in user.get("queries", []) if q.get("statement") and q.get("db_system") == "h2" and q.get("request_id") == rid]
    infos = [l for l in user.get("logs", []) if l.get("level") == "info" and l.get("request_id") == rid]
    yield ("AC-2 GET /api/users/{id} has a non-empty h2 query and one info log, under its request id",
           len(queries) >= 1 and len(infos) == 1 and infos[0]["message"] == "looked up user 1",
           {"queries": [(q.get("db_system"), q.get("statement")) for q in user.get("queries", [])],
            "logs": [(l.get("level"), l.get("message")) for l in user.get("logs", [])]})

    users = rec.get("GET /api/users", {}).get("show") or {}
    n1 = [d for d in users.get("detections", []) if d.get("type") == "n_plus_one"]
    yield ("AC-2 GET /api/users carries an n_plus_one detection with a count of at least 5",
           any(d.get("evidence", {}).get("count", 0) >= 5 for d in n1),
           [(d.get("type"), d.get("evidence", {}).get("count")) for d in users.get("detections", [])])

    pay = rec.get("GET /api/pay", {})
    out = (pay.get("show") or {}).get("outbound", [])
    yield ("AC-2 GET /api/pay records an outbound POST to the stub answering 502",
           any(o.get("method") == "POST" and o.get("url", "").endswith("/stub/charge") and o.get("status_code") == 502 for o in out),
           [(o.get("method"), o.get("url"), o.get("status_code")) for o in out])
    problems = (pay.get("diagnose") or {}).get("problems", [])
    yield ("AC-2 GET /api/pay answers 502 and diagnose lists an outbound_error",
           (pay.get("show") or {}).get("status_code") == 502 and any(p.get("type") == "outbound_error" for p in problems),
           [(p.get("type"), p.get("summary")) for p in problems])

    order = rec.get("POST /api/orders", {})
    show = order.get("show") or {}
    exc = show.get("exceptions", [])
    yield ("AC-2 POST /api/orders answers 500 with exactly one JDBC or Spring data-access exception with a stack",
           show.get("status_code") == 500 and len(exc) == 1 and exc[0].get("type", "").startswith(DATA_ACCESS) and bool(exc[0].get("stack")),
           {"status_code": show.get("status_code"), "exceptions": [(e.get("type"), e.get("message"), bool(e.get("stack"))) for e in exc]})
    problems = (order.get("diagnose") or {}).get("problems", [])
    first = problems[0] if problems else {}
    yield ("AC-2 POST /api/orders: diagnose lists that exception first",
           len(exc) == 1 and first.get("type") == "exception" and first.get("summary", "").startswith(exc[0].get("type", "?") + ":"),
           [(p.get("type"), p.get("summary")) for p in problems])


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

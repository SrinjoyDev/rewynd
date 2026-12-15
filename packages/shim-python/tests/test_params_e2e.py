"""rewynd-run records psycopg2 query parameters with no application code (REQ-043), end to end: the
FastAPI + Postgres example (examples/fastapi-postgres, unchanged) runs under rewynd-run against a
core built from this branch, and `rewynd show --json` lists each parameterised query's bound values
under the key "values", the one string psycopg2's instrumentation reports. When the statement
touches a sensitive column, the core replaces that string whole with [redacted] before it stores
anything (REQ-041). With REWYND_CAPTURE_PARAMS=0 no query has parameters.

Besides what tests/test_end_to_end.py needs (Go, a free 127.0.0.1:4318, Linux), this needs the
example's stack (FastAPI, uvicorn and psycopg2, in the test extra) and a Postgres 13+ server:
REWYND_TEST_DATABASE_URL names one on which the test creates a database of its own and drops it
afterwards, for example the container CONTRIBUTING.md starts,
postgresql://rewynd:rewynd@localhost:5433/app. Without them it skips locally and fails in CI. The
rewynd package must be installed (pip install ./packages/shim-python[test]), because
opentelemetry-instrument finds rewynd's distro through the installed entry point."""

import json
import os
import signal
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.request
import uuid
from pathlib import Path

import pytest

# rewynd-run's end-to-end harness (REWYND-042): the core built from this branch, a REWYND_HOME of
# each test's own whose cores are stopped afterwards, and the environment rewynd-run runs in.
from test_end_to_end import LAUNCHER, env, home, missing, recorded, rewynd  # noqa: F401

EXAMPLE = Path(__file__).resolve().parents[3] / "examples" / "fastapi-postgres"

pytestmark = [
    pytest.mark.e2e,
    pytest.mark.skipif(sys.platform != "linux", reason="stops the core it started through /proc"),
]

# The example's tables, as examples/express-postgres creates them for the database both share.
SCHEMA = """
CREATE TABLE users (id SERIAL PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE posts (
  id SERIAL PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id), title TEXT NOT NULL
);
CREATE TABLE orders (
  id SERIAL PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id), total NUMERIC NOT NULL
);
INSERT INTO users (name) VALUES ('user1'), ('user2'), ('user3');
INSERT INTO posts (user_id, title) VALUES (1, 'post 1'), (2, 'post 2'), (3, 'post 3');
"""

# The example's app, unchanged, and one route whose statement touches a sensitive column, as a
# sign-in would. Written beside the test's own files and run with the example on PYTHONPATH.
SESSIONS_APP = """import os

from app import app, db


@app.post("/api/sessions")
def sessions():
    with db() as conn, conn.cursor() as cur:
        cur.execute(
            "SELECT id FROM users WHERE name = %s AND password_hash = %s",
            ("user1", os.environ["E2E_PASSWORD_HASH"]),
        )
        return {"signed_in": cur.fetchone() is not None}
"""

USERS = "SELECT id, name FROM users ORDER BY id"
POSTS = "SELECT id, title FROM posts WHERE user_id = %s"
ORDER = "INSERT INTO orders (user_id, total) VALUES (%s, %s) RETURNING id"
SESSION = "SELECT id FROM users WHERE name = %s AND password_hash = %s"


@pytest.fixture(scope="module")
def server():
    """A Postgres server the test may create and drop databases on."""
    url = os.environ.get("REWYND_TEST_DATABASE_URL")
    if not url:
        missing("needs a Postgres server: set REWYND_TEST_DATABASE_URL (see this file's docstring)")
    try:
        import fastapi  # noqa: F401
        import psycopg2  # noqa: F401
        import uvicorn  # noqa: F401
    except ImportError:
        missing("needs FastAPI, uvicorn and psycopg2, the example's stack (the test extra)")
    return url


@pytest.fixture
def database(server):
    """A new database on the server with the example's tables and three users with a post each,
    as a DSN the example's DATABASE_URL takes; dropped after the test."""
    import psycopg2
    from psycopg2 import sql
    from psycopg2.extensions import make_dsn

    name = f"rewynd_e2e_{uuid.uuid4().hex[:12]}"
    admin = psycopg2.connect(server)
    admin.autocommit = True
    try:
        with admin.cursor() as cur:
            cur.execute(sql.SQL("CREATE DATABASE {}").format(sql.Identifier(name)))
        dsn = make_dsn(server, dbname=name)
        conn = psycopg2.connect(dsn)
        with conn, conn.cursor() as cur:
            cur.execute(SCHEMA)
        conn.close()
        yield dsn
    finally:
        drop = sql.SQL("DROP DATABASE IF EXISTS {} WITH (FORCE)").format(sql.Identifier(name))
        with admin.cursor() as cur:
            cur.execute(drop)
        admin.close()


@pytest.fixture
def example(env, database, tmp_path):
    """Starts `rewynd-run uvicorn <target>` (the example's app:app by default) in
    examples/fastapi-postgres with the given extra environment and returns its base URL; the app
    is stopped after the test."""
    apps = []

    def start(*target, **extra):
        port = free_port()
        log = open(tmp_path / f"app-{port}.log", "w")
        app = subprocess.Popen(
            [sys.executable, "-c", LAUNCHER, "uvicorn", *(target or ["app:app"]),
             "--host", "127.0.0.1", "--port", str(port)],
            cwd=EXAMPLE,
            env={**env, "DATABASE_URL": database, **extra},
            stdout=log,
            stderr=subprocess.STDOUT,
            start_new_session=True,  # its own process group, stopped as one below
        )
        apps.append((app, log))
        base = f"http://127.0.0.1:{port}"
        deadline = time.monotonic() + 60
        while time.monotonic() < deadline and app.poll() is None:
            try:
                socket.create_connection(("127.0.0.1", port), timeout=0.5).close()
                return base
            except OSError:
                time.sleep(0.2)
        log.flush()
        pytest.fail(f"the example never answered on {base}\n{Path(log.name).read_text()}")

    yield start
    for app, log in apps:
        stop(app)
        log.close()


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def stop(app):
    # Ctrl+C, as a developer stops it: rewynd run passes it on and uvicorn shuts down.
    if app.poll() is None:
        os.killpg(app.pid, signal.SIGINT)
        try:
            app.wait(timeout=15)
        except subprocess.TimeoutExpired:
            os.killpg(app.pid, signal.SIGKILL)
            app.wait()


def call(method, url):
    try:
        with urllib.request.urlopen(urllib.request.Request(url, method=method), timeout=30) as r:
            return r.status
    except urllib.error.HTTPError as err:
        return err.code


def queries(rewynd, env, path, count):
    """The queries of the recorded request to `path`, once `rewynd show --json` has `count`."""
    request = recorded(rewynd, env, path)
    assert request is not None, f"rewynd ls --json never listed {path}"
    deadline = time.monotonic() + 20
    while True:
        shown = subprocess.run(
            [str(rewynd), "show", request["id"], "--json"],
            env=env, capture_output=True, text=True, timeout=30, check=True,
        )
        found = json.loads(shown.stdout)["queries"] or []
        if len(found) >= count or time.monotonic() > deadline:
            return found
        time.sleep(0.25)


def statements_and_params(found):
    return [(q["statement"], q.get("params")) for q in found]


def values(text):
    return [{"key": "values", "value": text}]


def test_rewynd_run_records_each_psycopg2_querys_parameters_under_values(rewynd, env, example):
    base = example()

    assert call("GET", f"{base}/api/users") == 200
    assert call("POST", f"{base}/api/orders") == 500  # the example's NOT NULL violation

    assert statements_and_params(queries(rewynd, env, "/api/users", 4)) == [
        (USERS, None),  # no parameters bound, so none recorded
        (POSTS, values("(1,)")),
        (POSTS, values("(2,)")),
        (POSTS, values("(3,)")),
    ]
    [failed] = queries(rewynd, env, "/api/orders", 1)
    assert (failed["statement"], failed.get("params"), failed.get("error")) == (
        ORDER,
        values("(1, None)"),  # the failing query's values, which explain the 500
        True,
    )


def test_with_rewynd_capture_params_0_no_parameters_are_recorded(rewynd, env, example):
    base = example(REWYND_CAPTURE_PARAMS="0")

    assert call("GET", f"{base}/api/users") == 200

    assert statements_and_params(queries(rewynd, env, "/api/users", 4)) == [
        (USERS, None),
        (POSTS, None),
        (POSTS, None),
        (POSTS, None),
    ]


def test_a_statement_on_a_sensitive_column_has_its_values_replaced_whole_and_never_stored(
    rewynd, env, home, database, example, tmp_path
):
    import psycopg2

    secret = f"e2e-password-hash-{uuid.uuid4().hex}"
    conn = psycopg2.connect(database)
    with conn, conn.cursor() as cur:
        cur.execute("ALTER TABLE users ADD COLUMN password_hash TEXT")
    conn.close()
    (tmp_path / "rewynd_e2e_sessions.py").write_text(SESSIONS_APP)
    base = example(
        "rewynd_e2e_sessions:app",
        "--app-dir",
        str(tmp_path),
        PYTHONPATH=os.pathsep.join([env["PYTHONPATH"], str(EXAMPLE)]),
        E2E_PASSWORD_HASH=secret,
    )

    assert call("POST", f"{base}/api/sessions") == 200
    assert call("GET", f"{base}/api/users") == 200

    [session] = queries(rewynd, env, "/api/sessions", 1)
    assert (session["statement"], session.get("params")) == (SESSION, values("[redacted]"))
    # Only that statement's values: the posts query beside it keeps its own.
    posts = statements_and_params(queries(rewynd, env, "/api/users", 4))[1]
    assert posts == (POSTS, values("(1,)"))
    # And the value is nowhere in the recording: the database, its -wal, or anything else the core
    # keeps under REWYND_HOME.
    stored = {path.name: path.read_bytes() for path in home.rglob("*") if path.is_file()}
    assert {"rewynd.sqlite", "rewynd.sqlite-wal"} <= set(stored)
    assert [name for name, data in stored.items() if secret.encode() in data] == []

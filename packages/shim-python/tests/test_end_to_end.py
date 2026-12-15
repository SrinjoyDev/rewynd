"""rewynd-run end to end, with a real core built from this branch (REQ-144 criterion 1).

- REQ-131 criterion 1: with no core running and the rewynd binary installed, `rewynd-run python
  app.py` starts a core, the request the app makes to itself through Flask is recorded, and
  `rewynd ls --json` lists it. At d72bf91 nothing is recorded: the launcher never started a core.
- REQ-134 criterion 3: on macOS and Linux one Ctrl+C typed in the terminal reaches the app once,
  as it did before rewynd-run handed the launch to rewynd run, and the app's exit code comes back.

The launcher runs from this source tree. It always starts the core on 127.0.0.1:4318, so the tests
need that port free. Without Go, Flask or a free port they skip locally and fail in CI, which must
run them. Each core gets a REWYND_HOME of its own, and each test stops its core at the end,
finding it through /proc, so they run on Linux."""

import json
import os
import re
import select
import shutil
import signal
import socket
import subprocess
import sys
import sysconfig
import time
import uuid
from pathlib import Path

import pytest

PACKAGE = Path(__file__).resolve().parents[1]
CORE_MODULE = PACKAGE.parents[1] / "core"
CORE = ("127.0.0.1", 4318)
STARTED = "rewynd: recording (core started on 127.0.0.1:4318)"

# The launcher in this source tree, run as the rewynd-run console script runs it.
LAUNCHER = "from rewynd.launcher import main; main()"

# Serves GET /e2e/<run> through Flask, requests it once from itself, and exits.
APP = '''import sys
import threading
import urllib.request

from flask import Flask
from werkzeug.serving import make_server

app = Flask(__name__)


@app.get("/e2e/<run>")
def e2e(run):
    return "recorded"


server = make_server("127.0.0.1", 0, app)
threading.Thread(target=server.serve_forever, daemon=True).start()
url = f"http://127.0.0.1:{server.server_port}/e2e/{sys.argv[1]}"
with urllib.request.urlopen(url, timeout=10) as response:
    print(response.status, response.read().decode())
server.shutdown()
'''

# Counts Ctrl+C: after the first, it waits a second for more, prints how many came, and exits 3.
COUNT_INTERRUPTS = '''import signal
import sys
import time

interrupts = 0


def count(*_):
    global interrupts
    interrupts += 1


signal.signal(signal.SIGINT, count)
print("waiting for Ctrl+C", flush=True)
deadline = time.monotonic() + 30
while not interrupts and time.monotonic() < deadline:
    time.sleep(0.05)
time.sleep(1)
print("interrupts", interrupts, flush=True)
sys.exit(3)
'''

pytestmark = pytest.mark.skipif(
    sys.platform != "linux", reason="stops the core it started by finding it in /proc"
)


def missing(reason):
    if os.environ.get("CI"):
        pytest.fail(reason)
    pytest.skip(reason)


def core_answers():
    try:
        socket.create_connection(CORE, timeout=0.5).close()
    except OSError:
        return False
    return True


@pytest.fixture(scope="module")
def rewynd(tmp_path_factory):
    """The rewynd binary built from this branch."""
    if shutil.which("go") is None:
        missing("needs Go to build the core from this branch")
    binary = tmp_path_factory.mktemp("bin") / "rewynd"
    subprocess.run(
        ["go", "build", "-o", str(binary), "./cmd/rewynd"], cwd=CORE_MODULE, check=True, timeout=600
    )
    return binary


@pytest.fixture
def home(tmp_path):
    """The REWYND_HOME of the core rewynd-run starts. Afterwards every core using it is stopped."""
    home = tmp_path / "rewynd-home"
    yield home
    for pid in cores_using(home):
        os.kill(pid, signal.SIGTERM)
    deadline = time.monotonic() + 10
    while cores_using(home) and time.monotonic() < deadline:
        time.sleep(0.1)


def cores_using(home):
    marker = f"REWYND_HOME={home}".encode()
    pids = []
    for proc in Path("/proc").glob("[0-9]*"):
        try:
            argv = (proc / "cmdline").read_bytes().split(b"\0")
            environ = (proc / "environ").read_bytes().split(b"\0")
        except OSError:
            continue
        if argv[1:2] == [b"serve"] and marker in environ:
            pids.append(int(proc.name))
    return pids


def recorded(rewynd, env, path):
    """The request to `path` once rewynd ls --json lists it; None if it never does in 20 s."""
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        result = subprocess.run(
            [str(rewynd), "ls", "--json"], env=env, capture_output=True, text=True, timeout=30
        )
        if result.returncode == 0 and result.stdout.strip():
            for request in json.loads(result.stdout) or []:
                if request.get("path") == path:
                    return request
        time.sleep(0.25)
    return None


@pytest.fixture
def env(rewynd, home, tmp_path):
    """The environment rewynd-run runs in: the binary on PATH, after the interpreter's own scripts
    directories, a REWYND_HOME of its own, and nothing that steers rewynd or OpenTelemetry."""
    if core_answers():
        missing("127.0.0.1:4318 already answers; these tests need it free to start a core there")
    scripts = sysconfig.get_path("scripts")  # python and opentelemetry-instrument, as activated
    env = {k: v for k, v in os.environ.items() if not k.startswith(("OTEL_", "REWYND_"))}
    env.update(
        PATH=os.pathsep.join([str(rewynd.parent), scripts, os.environ.get("PATH", "")]),
        PYTHONUSERBASE=str(tmp_path / "user-base"),  # no user scripts directory with a rewynd
        PYTHONPATH=str(PACKAGE),
        REWYND_HOME=str(home),
    )
    return env


def test_regression_with_no_core_running_rewynd_run_starts_one_and_the_apps_request_is_recorded(
    rewynd, home, env, tmp_path
):
    try:
        import flask  # noqa: F401
    except ImportError:
        missing("needs Flask, the instrumented framework the app serves its request with")
    app = tmp_path / "app.py"
    app.write_text(APP)

    def rewynd_run(run_id):
        return subprocess.run(
            [sys.executable, "-c", LAUNCHER, "python", str(app), run_id],
            cwd=tmp_path,
            env=env,
            capture_output=True,
            text=True,
            timeout=60,
        )

    first = str(uuid.uuid4())
    result = rewynd_run(first)
    assert result.returncode == 0, result.stderr
    assert result.stdout.strip() == "200 recorded"
    request = recorded(rewynd, env, f"/e2e/{first}")
    assert request is not None, f"rewynd ls --json never listed GET /e2e/{first}\n{result.stderr}"
    assert (request["method"], request["status_code"]) == ("GET", 200)
    assert result.stderr.splitlines().count(STARTED) == 1, result.stderr
    assert core_answers(), "the core keeps running after the app exits"

    # With the core it started still running, a second run starts none and says nothing.
    second = str(uuid.uuid4())
    result = rewynd_run(second)
    assert result.returncode == 0, result.stderr
    assert not [line for line in result.stderr.splitlines() if line.startswith("rewynd: ")]
    assert recorded(rewynd, env, f"/e2e/{second}") is not None
    assert len(cores_using(home)) == 1


def test_one_ctrl_c_in_a_terminal_reaches_the_app_once_and_its_exit_code_comes_back(env, tmp_path):
    import pty  # Unix only: imported at the top, it would stop the suite loading on Windows

    app = tmp_path / "count_interrupts.py"
    app.write_text(COUNT_INTERRUPTS)
    # TERM=dumb: nothing behind this pty answers the colour query a terminal answers at once,
    # which rewynd's terminal library would otherwise wait 5 s for.
    env = {**env, "TERM": "dumb"}

    # rewynd-run leads a session whose controlling terminal is the pty, as in a terminal window.
    pid, terminal = pty.fork()
    if pid == 0:
        try:
            os.chdir(tmp_path)
            os.execve(sys.executable, [sys.executable, "-c", LAUNCHER, "python", str(app)], env)
        finally:
            os._exit(127)
    shown = read_until(terminal, b"waiting for Ctrl+C", 60)
    assert b"waiting for Ctrl+C" in shown, shown.decode(errors="replace")

    os.write(terminal, b"\x03")  # Ctrl+C, as typed
    shown += read_until(terminal, None, 30)
    _, status = os.waitpid(pid, 0)
    os.close(terminal)

    text = shown.decode(errors="replace")
    assert re.findall(r"interrupts (\d+)", text) == ["1"], text
    assert os.waitstatus_to_exitcode(status) == 3, text


def read_until(terminal, wanted, timeout):
    """What the terminal shows until `wanted` appears, it closes, or `timeout` seconds pass."""
    shown, deadline = b"", time.monotonic() + timeout
    while (wanted is None or wanted not in shown) and time.monotonic() < deadline:
        if select.select([terminal], [], [], 0.1)[0]:
            try:
                chunk = os.read(terminal, 65536)
            except OSError:  # the session ended
                break
            if not chunk:
                break
            shown += chunk
    return shown

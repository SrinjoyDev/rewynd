#!/usr/bin/env python3
"""Build the platform wheel from this checkout as CI does, install it with pip into a fresh
virtual environment with no other rewynd on PATH, and check that `rewynd-run` starts its own core
and records a request (release check, REWYND-056 AC-3).

    python3 scripts/release-check/wheel.py --python <python3.10> --out <dir>

The build runs in a clone of HEAD in a temporary directory, as the python-wheels CI job does:
`goreleaser release --snapshot --clean`, `python -m build packages/shim-python`,
`scripts/release/build-wheels.py` and `scripts/release/check-wheels.py release`. The install uses
<python> (`-m venv`) with PATH set to the new environment's bin, /usr/bin and /bin only, and a
REWYND_HOME of its own. A Flask app run as `rewynd-run python app.py` serves GET /wheel-check and
calls it once; the check passes when rewynd-run says it started the core, the only `rewynd serve`
running is the wheel's binary, and `rewynd ls --json` lists the request.

Needs goreleaser (on PATH or in $GOPATH/bin), Go, network access to PyPI, and nothing answering on
127.0.0.1:4318. Writes logs and the request's `rewynd show --json` to <dir>; prints TAP. Standard
library only, Python 3.10+, Linux x86_64.
"""

from __future__ import annotations

import argparse
import glob
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
APP = '''import threading, urllib.request
from flask import Flask
from werkzeug.serving import make_server

app = Flask(__name__)


@app.get("/wheel-check")
def wheel_check():
    return "recorded"


server = make_server("127.0.0.1", 0, app)
threading.Thread(target=server.serve_forever, daemon=True).start()
with urllib.request.urlopen(f"http://127.0.0.1:{server.server_port}/wheel-check", timeout=10) as r:
    print(r.status, r.read().decode())
server.shutdown()
'''
results: list[tuple[str, bool, object]] = []


def step(cmd: list[str], log: Path, cwd: Path | None = None, env: dict | None = None, timeout: float = 900) -> str:
    """Run cmd, append its output to log, and stop the check if it fails."""
    print(f"# $ {' '.join(cmd)}" + (f"   (in {cwd})" if cwd else ""), flush=True)
    res = subprocess.run(cmd, cwd=cwd, env=env, capture_output=True, text=True, timeout=timeout)
    with log.open("a") as f:
        f.write(f"$ {' '.join(cmd)}\n{res.stdout}{res.stderr}exit {res.returncode}\n\n")
    if res.returncode != 0:
        print(f"Bail out! {cmd[0]} exited {res.returncode}; see {log}\n{(res.stdout + res.stderr)[-3000:]}")
        sys.exit(1)
    return res.stdout


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description="Build the platform wheel and record through rewynd-run.")
    parser.add_argument("--python", required=True, help="the interpreter of the fresh environment, e.g. Python 3.10")
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args(argv)
    out = args.out.resolve()
    out.mkdir(parents=True, exist_ok=True)
    log = out / "wheel.log"
    log.write_text("")
    print("TAP version 13")
    try:
        socket.create_connection(("127.0.0.1", 4318), timeout=0.5).close()
        print("Bail out! a core already answers on 127.0.0.1:4318; run where none does")
        return 1
    except OSError:
        pass

    tmp = Path(tempfile.mkdtemp(prefix="rewynd-wheel-"))
    head = subprocess.run(["git", "-C", str(ROOT), "rev-parse", "HEAD"], check=True, capture_output=True,
                          text=True).stdout.strip()
    clone = tmp / "rewynd"
    step(["git", "clone", "--quiet", "--shared", "--no-checkout", str(ROOT), str(clone)], log)
    step(["git", "-C", str(clone), "checkout", "--quiet", head], log)
    goreleaser = shutil.which("goreleaser") or str(Path(os.environ.get("GOPATH", Path.home() / "go")) / "bin" / "goreleaser")
    step([goreleaser, "release", "--snapshot", "--clean"], log, cwd=clone)
    version = json.loads((clone / "dist" / "metadata.json").read_text())["version"]
    print(f"# built {head[:7]} as version {version}")

    builder = tmp / "build-venv"
    step([sys.executable, "-m", "venv", str(builder)], log)
    step([str(builder / "bin" / "python"), "-m", "pip", "install", "--quiet", "build"], log)
    step([str(builder / "bin" / "python"), "-m", "build", "packages/shim-python"], log, cwd=clone)
    step([str(builder / "bin" / "python"), "scripts/release/build-wheels.py", "--dist", "dist", "--wheels",
          "packages/shim-python/dist"], log, cwd=clone)
    step([str(builder / "bin" / "python"), "scripts/release/check-wheels.py", "release", "--dist", "dist",
          "--wheels", "packages/shim-python/dist"], log, cwd=clone)
    wheels = sorted(glob.glob(str(clone / "packages/shim-python/dist/rewynd-*-manylinux_2_17_x86_64*.whl")))
    results.append(("the platform wheel for this machine is built", len(wheels) == 1, [Path(w).name for w in wheels]))
    if len(wheels) != 1:
        return report()

    venv = tmp / "venv"
    step([args.python, "-m", "venv", str(venv)], log)
    bin_dir = venv / "bin"
    env = {k: v for k, v in os.environ.items()
           if not k.startswith(("REWYND_", "OTEL_", "PIP_", "VIRTUAL_ENV", "PYTHON"))}
    env.update(PATH=os.pathsep.join([str(bin_dir), "/usr/bin", "/bin"]), VIRTUAL_ENV=str(venv),
               REWYND_HOME=str(tmp / "rewynd-home"), PIP_DISABLE_PIP_VERSION_CHECK="1")
    py_version = step([str(bin_dir / "python"), "--version"], log, env=env).strip()
    results.append(("the fresh environment runs Python 3.10", py_version.startswith("Python 3.10."), py_version))
    before = [p for d in env["PATH"].split(os.pathsep) if (p := Path(d) / "rewynd").exists()]
    results.append(("before the install, no rewynd is on the environment's PATH", not before, [str(p) for p in before]))
    step([str(bin_dir / "python"), "-m", "pip", "install", wheels[0], "flask"], log, env=env)
    found = [str(p) for d in env["PATH"].split(os.pathsep) if (p := Path(d) / "rewynd").exists()]
    results.append(("after `pip install`, the only rewynd on PATH is the wheel's, in the environment's bin",
                    found == [str(bin_dir / "rewynd")], found))
    shown = step(["rewynd", "version"], log, env=env).strip()
    results.append((f"rewynd version prints the wheel's version {version}", shown == f"rewynd {version}", shown))

    app = tmp / "app.py"
    app.write_text(APP)
    print("# $ rewynd-run python app.py", flush=True)
    res = subprocess.run(["rewynd-run", "python", str(app)], cwd=tmp, env=env, capture_output=True, text=True, timeout=120)
    with log.open("a") as f:
        f.write(f"$ rewynd-run python app.py\n{res.stdout}{res.stderr}exit {res.returncode}\n\n")
    print("\n".join(f"#   {line}" for line in (res.stdout + res.stderr).strip().splitlines()))
    results.append(("rewynd-run runs the app and exits 0", res.returncode == 0 and "200 recorded" in res.stdout,
                    res.returncode))
    results.append(("rewynd-run starts its own core and says so",
                    "rewynd: recording (core started on 127.0.0.1:4318)" in res.stdout + res.stderr,
                    (res.stdout + res.stderr).strip()[-400:]))
    try:
        serving = cores()
        results.append(("the only core running is the wheel's binary", serving == [str(bin_dir / "rewynd")], serving))
        recorded = None
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline and recorded is None:
            listed = json.loads(step(["rewynd", "ls", "--json"], log, env=env) or "null") or []
            recorded = next((r for r in listed if r.get("path") == "/wheel-check"), None)
            if recorded is None:
                time.sleep(0.5)
        results.append(("rewynd ls --json lists GET /wheel-check",
                        recorded is not None and recorded.get("method") == "GET" and recorded.get("status_code") == 200,
                        recorded and {k: recorded.get(k) for k in ("id", "method", "path", "status_code", "service")}))
        if recorded:
            show = step(["rewynd", "show", recorded["id"], "--json"], log, env=env)
            (out / "wheel-check.show.json").write_text(show)
            print("# rewynd show --json: " + json.dumps({k: json.loads(show).get(k) for k in
                                                       ("id", "service", "method", "path", "route", "status_code")}))
        status = json.loads(step(["rewynd", "status", "--json"], log, env=env))
        results.append(("rewynd status --json reports the core running", status.get("running") is True,
                        {k: status.get(k) for k in ("running", "addr", "requests")}))
    finally:
        for pid, _ in serving_pids():
            os.kill(pid, signal.SIGTERM)
    return report()


def serving_pids() -> list[tuple[int, str]]:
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
    return sorted({exe for _, exe in serving_pids()})


def report() -> int:
    print(f"1..{len(results)}")
    failed = 0
    for i, (name, ok, details) in enumerate(results, 1):
        print(f"{'ok' if ok else 'not ok'} {i} - {name}")
        print(f"  # {json.dumps(details)[:800]}")
        failed += not ok
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

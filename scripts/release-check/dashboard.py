#!/usr/bin/env python3
"""Open the dashboard with `rewynd ui` on a machine where no core runs, then switch it off and move
it, and check each answer (release check, REWYND-059 AC-1).

    python3 scripts/release-check/dashboard.py --out <dir>

Under a REWYND_HOME of its own:
- `rewynd ui --no-open` starts the core and prints http://127.0.0.1:4319/; the page and
  GET /api/v1/meta answer 200 with the dashboard's own Host, and another Host is refused;
- a second `rewynd ui --no-open` reuses that core: the same `rewynd serve` process, no second one;
  `--path /load` prints the load view's address, and `rewynd status` names the dashboard;
- `rewynd serve --no-ui`, and `rewynd serve` with REWYND_UI_ADDR=off, record OTLP but serve no
  dashboard: 127.0.0.1:4319 refuses connections, `status --json` has a null dashboard_url, and
  `rewynd ui` says the core runs without the dashboard;
- REWYND_UI_ADDR and --ui-addr move the dashboard to another loopback address, and a
  non-loopback --ui-addr is refused.

`rewynd` on PATH must be the core built from this checkout, and nothing may answer on
127.0.0.1:4317, 4318 or 4319. Prints the transcript and TAP; writes the transcript to
<dir>/dashboard.txt. meta's per-run token is never printed. Exit code 0 when every check passes.
Standard library only, Python 3.10+, Linux (it finds the cores in /proc).
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any

DASHBOARD = "http://127.0.0.1:4319/"
OTLP, GRPC, UI = 4318, 4317, 4319
MOVED = 41011  # a loopback port of the card's block for the moved dashboard

lines: list[str] = []
results: list[tuple[str, bool, Any]] = []


def say(text: str) -> None:
    lines.append(text)
    print(f"# {text}", flush=True)


def check(name: str, ok: bool, details: Any = None) -> bool:
    results.append((name, bool(ok), details))
    return bool(ok)


def run(*args: str, env: dict[str, str] | None = None) -> tuple[int, str]:
    """`rewynd <args>`: its exit code and its output, stdout then stderr, as printed."""
    shown = " ".join(f"{k}={v}" for k, v in (env or {}).items())
    start = time.monotonic()
    p = subprocess.run(["rewynd", *args], capture_output=True, text=True, timeout=60,
                       env={**os.environ, **(env or {})})
    out = p.stdout + p.stderr
    say(f"$ {shown + ' ' if shown else ''}rewynd {' '.join(args)}   (exit {p.returncode}, {time.monotonic() - start:.2f} s)")
    for line in out.rstrip("\n").splitlines():
        say(f"  {line}")
    return p.returncode, out


def get(url: str, host: str | None = None) -> tuple[int, dict[str, str], bytes]:
    """GET url with the Host it names (or host): status, headers and body. Prints the status line."""
    req = urllib.request.Request(url, headers={"Host": host} if host else {})
    try:
        with urllib.request.urlopen(req, timeout=5) as res:
            status, headers, body = res.status, dict(res.headers), res.read()
    except urllib.error.HTTPError as err:
        status, headers, body = err.code, dict(err.headers), err.read()
    say(f"GET {url} (Host: {host or url.split('/')[2]}) -> {status} {headers.get('Content-Type', '')}, {len(body)} bytes")
    return status, headers, body


def answers(port: int) -> bool:
    try:
        socket.create_connection(("127.0.0.1", port), timeout=0.5).close()
        return True
    except OSError:
        return False


def wait_until(cond, timeout: float = 15) -> bool:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if cond():
            return True
        time.sleep(0.1)
    return cond()


def serving() -> list[tuple[int, str, list[str]]]:
    """Each `rewynd serve` process: its pid, executable and arguments."""
    found = []
    for proc in Path("/proc").glob("[0-9]*"):
        try:
            argv = [a.decode() for a in (proc / "cmdline").read_bytes().split(b"\0") if a]
        except OSError:
            continue
        if len(argv) > 1 and argv[1] == "serve" and os.path.basename(argv[0]) == "rewynd":
            found.append((int(proc.name), argv[0], argv[1:]))
    return found


def stop_cores() -> None:
    for pid, _, _ in serving():
        os.kill(pid, signal.SIGTERM)
    wait_until(lambda: not serving() and not answers(OTLP) and not answers(UI), 20)


def serve(*args: str, env: dict[str, str] | None = None) -> subprocess.Popen:
    """Start `rewynd serve <args>` and wait for its OTLP/HTTP port."""
    shown = " ".join([*(f"{k}={v}" for k, v in (env or {}).items()), "rewynd serve", *args, "&"])
    say(f"$ {shown}")
    proc = subprocess.Popen(["rewynd", "serve", *args], env={**os.environ, **(env or {})},
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    if not wait_until(lambda: answers(OTLP) or proc.poll() is not None):
        say("  OTLP/HTTP never answered on 127.0.0.1:4318")
    return proc


def stop(proc: subprocess.Popen) -> None:
    if proc.poll() is None:
        proc.send_signal(signal.SIGTERM)
        proc.wait(timeout=20)
    wait_until(lambda: not answers(OTLP) and not answers(UI), 20)


def meta_shown(body: bytes) -> dict:
    meta = json.loads(body)
    if "token" in meta:
        meta["token"] = f"<{len(meta['token'])} characters, not printed>"
    return meta


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description="Open, reuse, switch off and move the dashboard, and check each answer.")
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args(argv)
    out = args.out.resolve()
    out.mkdir(parents=True, exist_ok=True)

    print("TAP version 13")
    rewynd = os.path.realpath(shutil.which("rewynd") or "rewynd")
    busy = [p for p in (GRPC, OTLP, UI) if answers(p)]
    if busy or serving():
        print(f"Bail out! something already answers on 127.0.0.1 port(s) {busy} or a rewynd serve runs: {serving()}")
        return 1
    home = Path(tempfile.mkdtemp(prefix="rewynd-home-dashboard-"))
    env = {k: v for k, v in os.environ.items() if not k.startswith(("REWYND_", "OTEL_"))}
    env["REWYND_HOME"] = str(home)
    os.environ.clear()
    os.environ.update(env)
    say(f"rewynd {rewynd}; REWYND_HOME {home}; nothing answers on 127.0.0.1:4317, 4318 or 4319")
    try:
        opened(rewynd)
        stop_cores()
        switched_off()
        moved()
    finally:
        stop_cores()

    (out / "dashboard.txt").write_text("\n".join(lines) + "\n")
    print(f"1..{len(results)}")
    failed = 0
    for i, (name, ok, details) in enumerate(results, 1):
        print(f"{'ok' if ok else 'not ok'} {i} - {name}")
        print(f"  # {json.dumps(details)[:1500]}")
        failed += not ok
    return 1 if failed else 0


def opened(rewynd: str) -> None:
    say("--- rewynd ui with no core running ---")
    code, text = run("status")
    check("with no core running, `rewynd status` says the core is not running and no dashboard is available",
          code == 0 and "core: not running" in text and "dashboard: not available" in text, text)
    code, text = run("ui", "--no-open")
    first = serving()
    check("`rewynd ui --no-open` starts the core and prints http://127.0.0.1:4319/",
          code == 0 and text == f"rewynd dashboard: {DASHBOARD}\n" and len(first) == 1 and first[0][1] == rewynd,
          {"output": text, "cores": first})
    say(f"  the core it started: pid {first[0][0] if first else '-'}, {first[0][1] if first else '-'} {' '.join(first[0][2]) if first else ''}")

    status, headers, body = get(DASHBOARD)
    check("GET / with the dashboard's Host answers 200 with the HTML shell under the strict CSP",
          status == 200 and headers.get("Content-Type", "").startswith("text/html")
          and b'<div id="app"' in body and "default-src 'none'" in headers.get("Content-Security-Policy", ""),
          {"status": status, "content-type": headers.get("Content-Type"), "csp": headers.get("Content-Security-Policy")})
    status, headers, body = get(DASHBOARD + "api/v1/meta")
    meta = meta_shown(body) if status == 200 else {}
    say(f"  {json.dumps(meta)}")
    check("GET /api/v1/meta answers 200 and names the dashboard at http://127.0.0.1:4319/ and the core's OTLP addresses",
          status == 200 and meta.get("ui_url") == DASHBOARD and meta.get("otlp", {}).get("http") == "127.0.0.1:4318",
          meta)
    status, _, _ = get(DASHBOARD + "api/v1/meta", host="rebound.example:4319")
    check("the same request with another Host (a rebound domain) is refused with 403", status == 403, status)

    code, text = run("ui", "--no-open")
    second = serving()
    check("a second `rewynd ui --no-open` prints the same address and reuses the running core: the same one process",
          code == 0 and text == f"rewynd dashboard: {DASHBOARD}\n" and second == first, {"output": text, "cores": second})
    code, text = run("ui", "--no-open", "--path", "/load")
    check("`rewynd ui --no-open --path /load` prints the load view's address",
          code == 0 and text == f"rewynd dashboard: {DASHBOARD}load\n", text)
    code, text = run("status")
    check("`rewynd status` names the running dashboard", code == 0 and f"dashboard: {DASHBOARD}" in text, text)


def no_dashboard(how: str, proc: subprocess.Popen) -> None:
    running = answers(OTLP)
    refused = not answers(UI)
    say(f"127.0.0.1:4318 (OTLP/HTTP) {'answers' if running else 'does not answer'}; "
        f"127.0.0.1:4319 {'refuses connections' if refused else 'answers'}")
    code, text = run("status", "--json")
    status = json.loads(text) if code == 0 else {}
    code_ui, text_ui = run("ui", "--no-open")
    check(f"{how} records OTLP but serves no dashboard: 4319 refuses connections, status --json has a null "
          "dashboard_url, and `rewynd ui` says the core runs without the dashboard",
          running and refused and status.get("running") is True and status.get("dashboard_url") is None
          and code_ui != 0 and "running without the dashboard" in text_ui and len(serving()) == 1,
          {"otlp": running, "ui_refused": refused, "status": status, "ui_exit": code_ui, "ui_output": text_ui})
    stop(proc)


def switched_off() -> None:
    say("--- switching the dashboard off ---")
    no_dashboard("`rewynd serve --no-ui`", serve("--no-ui"))
    no_dashboard("`rewynd serve` with REWYND_UI_ADDR=off", serve(env={"REWYND_UI_ADDR": "off"}))


def moved() -> None:
    say("--- moving the dashboard ---")
    for how, args, env in ((f"REWYND_UI_ADDR=127.0.0.1:{MOVED}", (), {"REWYND_UI_ADDR": f"127.0.0.1:{MOVED}"}),
                           (f"--ui-addr 127.0.0.1:{MOVED}", ("--ui-addr", f"127.0.0.1:{MOVED}"), None)):
        proc = serve(*args, env=env)
        wait_until(lambda: answers(MOVED) or proc.poll() is not None, 5)
        status, _, body = get(f"http://127.0.0.1:{MOVED}/api/v1/meta")
        meta = meta_shown(body) if status == 200 else {}
        check(f"`rewynd serve` with {how} serves the dashboard there, not on 4319",
              proc.poll() is None and [pid for pid, _, _ in serving()] == [proc.pid] and status == 200
              and meta.get("ui_url") == f"http://127.0.0.1:{MOVED}/" and not answers(UI),
              {"serve_pid": proc.pid, "cores": serving(), "status": status, "ui_url": meta.get("ui_url"),
               "4319_answers": answers(UI)})
        stop(proc)
    code, text = run("serve", "--ui-addr", "0.0.0.0:4319")
    check("`rewynd serve --ui-addr 0.0.0.0:4319` is refused: the dashboard listens on loopback only",
          code != 0 and not serving(), text)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

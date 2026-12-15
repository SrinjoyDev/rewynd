#!/usr/bin/env python3
"""Check the rewynd Python wheel set: before it is published, and that it installs and records.

  release  Inspect every file build-wheels.py and python -m build wrote: one wheel per goreleaser
           target with its tags, each binary byte for byte against the release archive whose
           SHA-256 is in checksums.txt, its format and architecture, every wheel's size against
           the 15 MB cap, no install hooks, and the wheel pip resolves for each tag. The release
           job runs it before PyPI.
  install  On a clean Linux runner with Python and no Node or Go: install the wheel into a fresh
           virtual environment, then run rewynd version, rewynd run, ls, tui and mcp.
  offline  With outbound network blocked: install from a local wheel directory with
           pip install --no-index --find-links, and record a request with the first rewynd-run.

    python scripts/release/check-wheels.py release --dist dist --wheels packages/shim-python/dist
    python scripts/release/check-wheels.py install --wheels wheels --expect-version 0.2.2
    python scripts/release/check-wheels.py offline --wheelhouse wheelhouse

Standard library only, on Python 3.9 or later.
"""

from __future__ import annotations

import argparse
import base64
import csv
import hashlib
import importlib.util
import io
import json
import os
import re
import select
import shutil
import signal
import socket
import struct
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import zipfile
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]

MAX_WHEEL_BYTES = 15_000_000  # NFR-106: each wheel at most 15 MB

# Platforms that must get the launcher-only wheel: no goreleaser target serves them, or (macOS 11)
# the core's Go release no longer runs there.
ELSEWHERE = (
    "linux_i686",
    "manylinux_2_17_i686",
    "manylinux_2_17_ppc64le",
    "macosx_11_0_x86_64",
    "win32",
)

ELF_MACHINE = {"amd64": 0x3E, "arm64": 0xB7}
MACHO_CPU = {"amd64": 0x01000007, "arm64": 0x0100000C}
PE_MACHINE = {"amd64": 0x8664, "arm64": 0xAA64}


def load_builder():
    """build-wheels.py, whose target table, archive reading and tag rules this check shares."""
    spec = importlib.util.spec_from_file_location("build_wheels", HERE / "build-wheels.py")
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


# --- release: inspect the wheel set ---------------------------------------------------------


def binary_problems(data: bytes, goos: str, goarch: str, macos: str) -> list[str]:
    """What is wrong with a binary for goos/goarch: its format, its architecture, and that it
    runs where the wheel's tags say (static on Linux, no newer macOS than the tag)."""
    if goos == "linux":
        if data[:4] != b"\x7fELF" or data[4] != 2 or data[5] != 1:
            return ["not a 64-bit little-endian ELF executable"]
        (machine,) = struct.unpack_from("<H", data, 18)
        if machine != ELF_MACHINE[goarch]:
            return [f"ELF machine {machine:#x}, not {goarch}"]
        (phoff,) = struct.unpack_from("<Q", data, 32)
        phentsize, phnum = struct.unpack_from("<HH", data, 54)
        for i in range(phnum):
            (p_type,) = struct.unpack_from("<I", data, phoff + i * phentsize)
            if (
                p_type == 3
            ):  # PT_INTERP: dynamically linked, so it would not run on glibc and musl alike
                return [
                    "dynamically linked (has a program interpreter), so not manylinux and musllinux"
                ]
        return []
    if goos == "darwin":
        magic, cpu, _, _, ncmds, _ = struct.unpack_from("<IiiIII", data, 0)
        if magic != 0xFEEDFACF:
            return ["not a 64-bit Mach-O executable"]
        if cpu != MACHO_CPU[goarch]:
            return [f"Mach-O CPU type {cpu:#x}, not {goarch}"]
        offset, minos = 32, None
        for _ in range(ncmds):
            cmd, size = struct.unpack_from("<II", data, offset)
            if cmd == 0x32:  # LC_BUILD_VERSION: platform, minos
                (minos,) = struct.unpack_from("<I", data, offset + 12)
            elif cmd == 0x24:  # LC_VERSION_MIN_MACOSX: version
                (minos,) = struct.unpack_from("<I", data, offset + 8)
            offset += size
        if minos is None:
            return ["no minimum macOS version in the Mach-O load commands"]
        needs = (minos >> 16, (minos >> 8) & 0xFF)
        tagged = tuple(int(part) for part in macos.split("_"))
        if needs > tagged:
            return [
                f"needs macOS {needs[0]}.{needs[1]} but is tagged macOS {tagged[0]}.{tagged[1]}"
            ]
        return []
    if data[:2] != b"MZ":
        return ["not a PE executable"]
    (pe,) = struct.unpack_from("<I", data, 0x3C)
    if data[pe : pe + 4] != b"PE\0\0":
        return ["no PE header"]
    (machine,) = struct.unpack_from("<H", data, pe + 4)
    if machine != PE_MACHINE[goarch]:
        return [f"PE machine {machine:#x}, not {goarch}"]
    return []


def record_digest(data: bytes) -> str:
    return "sha256=" + base64.urlsafe_b64encode(hashlib.sha256(data).digest()).rstrip(b"=").decode()


def wheel_problems(
    path: Path, version: str, tags: list[str], exe: str | None
) -> tuple[list[str], bytes | None]:
    """What is wrong with one wheel, and the binary it carries (None for the launcher-only one)."""
    dist_info, data_dir = f"rewynd-{version}.dist-info", f"rewynd-{version}.data"
    problems, binary = [], None
    try:
        wheel = zipfile.ZipFile(path)
    except zipfile.BadZipFile as err:
        return [f"not a zip file: {err}"], None
    with wheel:
        members = {info.filename: info for info in wheel.infolist()}
        allowed = {f"{data_dir}/scripts/{exe}"} if exe else set()
        for name in members:
            if name.endswith(".pth"):
                problems.append(f"{name}: a .pth file runs code at every interpreter start")
            elif not (name.startswith(("rewynd/", f"{dist_info}/")) or name in allowed):
                problems.append(f"{name}: not part of the rewynd package")
        for needed in (
            "rewynd/launcher.py",
            f"{dist_info}/METADATA",
            f"{dist_info}/WHEEL",
            f"{dist_info}/RECORD",
            f"{dist_info}/entry_points.txt",
            *allowed,
        ):
            if needed not in members:
                problems.append(f"{needed} is missing")
        if problems:
            return problems, None

        rows = {
            row[0]: row
            for row in csv.reader(io.StringIO(wheel.read(f"{dist_info}/RECORD").decode()))
        }
        for name in members:
            if name == f"{dist_info}/RECORD":
                continue
            data = wheel.read(name)
            row = rows.pop(name, None)
            if row is None or row[1:] != [record_digest(data), str(len(data))]:
                problems.append(f"{name}: hash or size differs from RECORD")
        rows.pop(f"{dist_info}/RECORD", None)
        problems += [f"{name}: listed in RECORD but not in the wheel" for name in rows]

        meta = wheel.read(f"{dist_info}/METADATA").decode()
        if not re.search(r"^Name: rewynd$", meta, re.M) or not re.search(
            rf"^Version: {re.escape(version)}$", meta, re.M
        ):
            problems.append(f"METADATA does not name rewynd {version}")
        wheel_file = wheel.read(f"{dist_info}/WHEEL").decode().splitlines()
        wheel_tags = [
            line.split(":", 1)[1].strip() for line in wheel_file if line.startswith("Tag:")
        ]
        if wheel_tags != [f"py3-none-{tag}" for tag in tags]:
            problems.append(f"WHEEL tags {wheel_tags}, not {['py3-none-' + tag for tag in tags]}")
        purelib = "true" if exe is None else "false"
        if f"Root-Is-Purelib: {purelib}" not in wheel_file:
            problems.append(f"WHEEL does not say Root-Is-Purelib: {purelib}")
        if (
            "rewynd-run = rewynd.launcher:main"
            not in wheel.read(f"{dist_info}/entry_points.txt").decode()
        ):
            problems.append("entry_points.txt has no rewynd-run console script")
        if exe:
            info = members[f"{data_dir}/scripts/{exe}"]
            if not (info.external_attr >> 16) & 0o111:
                problems.append(f"{info.filename} is not executable")
            binary = wheel.read(info)
    return problems, binary


def sdist_problems(path: Path, version: str) -> list[str]:
    """The sdist builds with the declared setuptools backend alone and carries no binary."""
    root = f"rewynd-{version}/"
    try:
        with tarfile.open(path, "r:gz") as sdist:
            members = sdist.getmembers()
            pyproject = sdist.extractfile(root + "pyproject.toml")
            text = pyproject.read().decode() if pyproject else ""
    except (tarfile.TarError, KeyError) as err:
        return [f"not a readable sdist with {root}pyproject.toml: {err}"]
    problems = [f"{m.name}: outside {root}" for m in members if not (m.name + "/").startswith(root)]
    problems += [
        f"{m.name}: an executable or binary file"
        for m in members
        if m.isfile() and (m.mode & 0o111 or Path(m.name).name in ("rewynd", "rewynd.exe"))
    ]
    problems += [
        f"{m.name}: build code beyond the setuptools backend"
        for m in members
        if Path(m.name).name == "setup.py"
    ]
    if (
        not re.search(r'^build-backend = "setuptools\.build_meta"$', text, re.M)
        or "backend-path" in text
    ):
        problems.append("pyproject.toml does not build with setuptools.build_meta alone")
    return problems


def resolved(wheels: Path, version: str, platform: str) -> str:
    """The file pip install --only-binary=:all: --platform <platform> picks from the wheel set."""
    with tempfile.TemporaryDirectory() as tmp:
        report = Path(tmp) / "report.json"
        result = subprocess.run(
            [
                sys.executable,
                "-m",
                "pip",
                "install",
                "--isolated",
                "--disable-pip-version-check",
                "--no-cache-dir",
                "--quiet",
                "--dry-run",
                "--ignore-installed",
                "--report",
                str(report),
                "--target",
                str(Path(tmp) / "target"),
                "--no-deps",
                "--no-index",
                "--find-links",
                str(wheels),
                "--only-binary=:all:",
                "--platform",
                platform,
                f"rewynd=={version}",
            ],
            capture_output=True,
            text=True,
        )
        if result.returncode:
            return "none (" + (result.stderr.strip().splitlines() or ["pip failed"])[-1] + ")"
        url = json.loads(report.read_text())["install"][0]["download_info"]["url"]
        return url.rsplit("/", 1)[-1]


def check_release(dist: Path, wheels: Path, go_mod: Path, max_bytes: int) -> int:
    builder = load_builder()
    try:
        any_wheel, version = builder.find_any_wheel(wheels)
        macos = builder.min_macos(go_mod)
        binaries = builder.release_binaries(dist)  # each archive checked against checksums.txt
        sums = builder.read_checksums(dist / "checksums.txt")
    except builder.ReleaseError as err:
        print(f"FAIL {err}")
        return 1

    expected = {}  # wheel name -> (target, tags)
    for target in sorted(builder.TARGETS):
        tags = builder.platform_tags(target, macos)
        expected[f"rewynd-{version}-py3-none-{'.'.join(tags)}.whl"] = (target, tags)
    sdist = f"rewynd-{version}.tar.gz"
    present = sorted(p.name for p in wheels.iterdir() if p.name.endswith((".whl", ".tar.gz")))
    problems = [
        f"{name}: missing" for name in sorted({*expected, any_wheel.name, sdist} - set(present))
    ]
    problems += [
        f"{name}: not part of the rewynd {version} wheel set"
        for name in present
        if name not in {*expected, any_wheel.name, sdist}
    ]

    print(f"rewynd {version} wheel set in {wheels} (cap {max_bytes} bytes per wheel)")
    print(f"{'file':<72} {'bytes':>9}  tags / binary")
    for name in present:
        path, notes = wheels / name, []
        size = path.stat().st_size
        if name in expected:
            target, tags = expected[name]
            archive, release_binary, _ = binaries[target]
            print(f"{name:<72} {size:>9}  {' '.join(tags)}")
            found, binary = wheel_problems(path, version, tags, builder.exe_name(target[0]))
            notes += found
            if binary is not None:
                try:
                    notes += binary_problems(binary, target[0], target[1], macos)
                except struct.error:
                    notes.append("its binary's executable header is truncated")
                same = builder.sha256(binary) == builder.sha256(release_binary)
                print(
                    f"    binary sha256 {builder.sha256(binary)} {'==' if same else '!='} its "
                    f"release binary, from {archive} (sha256 {sums[archive]}, as in checksums.txt)"
                )
                if not same:
                    notes.append(f"its binary differs from the one in {archive}")
        elif name == any_wheel.name:
            notes += wheel_problems(path, version, ["any"], None)[0]
            print(f"{name:<72} {size:>9}  any (launcher only)")
        elif name == sdist:
            notes += sdist_problems(path, version)
            print(f"{name:<72} {size:>9}  sdist")
        else:
            print(f"{name:<72} {size:>9}  (not part of the set)")
        if name.endswith(".whl") and size > max_bytes:
            notes.append(f"{size} bytes is over the {max_bytes}-byte cap")
        problems += [f"{name}: {note}" for note in notes]

    print("pip install --only-binary=:all: --platform <tag> resolves:")
    checks = [(tag, name) for name, (_, tags) in expected.items() for tag in tags]
    checks += [(platform, any_wheel.name) for platform in ELSEWHERE]
    with ThreadPoolExecutor(max_workers=8) as pool:  # each pip run is mostly start-up time
        answers = list(pool.map(lambda check: resolved(wheels, version, check[0]), checks))
    for (platform, want), got in zip(checks, answers):
        print(f"  {platform:<26} -> {got}")
        if got != want:
            problems.append(f"--platform {platform} resolves {got}, not {want}")

    for problem in problems:
        print(f"FAIL {problem}")
    print("ok" if not problems else f"{len(problems)} problem(s)")
    return 1 if problems else 0


# --- install and offline: install the wheel and record --------------------------------------

APP = '''"""A Flask app that serves one request to itself and exits: the request rewynd records."""
import threading
import urllib.request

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
PATH_RECORDED = "/wheel-check"
OTLP = ("127.0.0.1", 4318)


class CheckFailed(Exception):
    pass


def step(text: str) -> None:
    print(f"--- {text}", flush=True)


def run(
    cmd: list[str], env: dict[str, str], timeout: float = 120, expect: int | None = 0
) -> subprocess.CompletedProcess:
    print("$ " + " ".join(cmd), flush=True)
    result = subprocess.run(cmd, env=env, capture_output=True, text=True, timeout=timeout)
    for stream in (result.stdout, result.stderr):
        if stream.strip():
            print(stream.rstrip())
    if expect is not None and result.returncode != expect:
        raise CheckFailed(f"{cmd[0]} {' '.join(cmd[1:2])} exited {result.returncode}, not {expect}")
    return result


def otlp_answers() -> bool:
    try:
        socket.create_connection(OTLP, timeout=0.5).close()
        return True
    except OSError:
        return False


def no_node_or_go(path: str) -> None:
    found = [
        f"{tool} at {shutil.which(tool, path=path)}"
        for tool in ("node", "go")
        if shutil.which(tool, path=path)
    ]
    if found:
        raise CheckFailed(
            f"this check needs a runner with Python and no Node or Go, found {', '.join(found)}"
        )
    print("PATH has no node and no go")


def fresh_venv(tmp: Path) -> tuple[Path, dict[str, str]]:
    """A new virtual environment and the environment its commands run in: its bin first, a
    REWYND_HOME of its own, and nothing that steers rewynd or OpenTelemetry."""
    venv = tmp / "venv"
    run([sys.executable, "-m", "venv", str(venv)], dict(os.environ))
    bin_dir = venv / ("Scripts" if os.name == "nt" else "bin")
    env = {
        k: v
        for k, v in os.environ.items()
        if not k.startswith(("REWYND_", "OTEL_", "PIP_", "VIRTUAL_ENV"))
    }
    env.update(
        PATH=str(bin_dir) + os.pathsep + os.environ.get("PATH", ""),
        VIRTUAL_ENV=str(venv),
        REWYND_HOME=str(tmp / "rewynd-home"),
        PIP_DISABLE_PIP_VERSION_CHECK="1",
    )
    return bin_dir, env


def expect_rewynd_on_path(bin_dir: Path, env: dict[str, str], version: str | None) -> Path:
    rewynd = shutil.which("rewynd", path=env["PATH"])
    if not rewynd or Path(rewynd).parent != bin_dir:
        raise CheckFailed(
            f"rewynd on PATH is {rewynd}, not the one the wheel installed in {bin_dir}"
        )
    out = run([rewynd, "version"], env).stdout.strip()
    if version and out != f"rewynd {version}":
        raise CheckFailed(f"rewynd version printed {out!r}, not 'rewynd {version}'")
    return Path(rewynd)


def wait_recorded(rewynd: Path, env: dict[str, str]) -> dict:
    """The recorded request for the app's path, once rewynd ls --json lists it."""
    print(f"$ {rewynd} ls --json   (until it lists GET {PATH_RECORDED})", flush=True)
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        result = subprocess.run(
            [str(rewynd), "ls", "--json"], env=env, capture_output=True, text=True, timeout=30
        )
        if result.returncode == 0 and result.stdout.strip():
            for request in json.loads(result.stdout):
                if request.get("path") == PATH_RECORDED:
                    print(
                        json.dumps(
                            {
                                k: request.get(k)
                                for k in ("id", "method", "path", "status_code", "service")
                            }
                        )
                    )
                    return request
        time.sleep(0.5)
    raise CheckFailed(f"rewynd ls --json never listed GET {PATH_RECORDED}")


def check_tui(rewynd: Path, env: dict[str, str]) -> None:
    """rewynd tui in a terminal of 120x40 shows the recorded request and quits on q."""
    import pty
    import termios
    import fcntl

    print(
        f"$ {rewynd} tui   (in a pseudo-terminal; wait for {PATH_RECORDED}, then press q)",
        flush=True,
    )
    pid, fd = pty.fork()
    if pid == 0:  # the child: a terminal of a real size, then the TUI
        fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 120, 0, 0))
        os.execve(str(rewynd), [str(rewynd), "tui"], {**env, "TERM": "xterm-256color"})
    screen, deadline = b"", time.monotonic() + 15
    while PATH_RECORDED.encode() not in screen and time.monotonic() < deadline:
        if select.select([fd], [], [], 0.2)[0]:
            try:
                screen += os.read(fd, 65536)
            except OSError:
                break
    shown = PATH_RECORDED.encode() in screen
    os.write(fd, b"q")
    for _ in range(50):
        done, status = os.waitpid(pid, os.WNOHANG)
        if done:
            break
        time.sleep(0.1)
    else:
        os.kill(pid, signal.SIGKILL)
        os.waitpid(pid, 0)
        raise CheckFailed("rewynd tui did not quit on q within 5 s")
    os.close(fd)
    code = (
        os.waitstatus_to_exitcode(status) if hasattr(os, "waitstatus_to_exitcode") else status >> 8
    )
    print(f"tui showed {PATH_RECORDED}: {shown}; exit code {code}")
    if not shown or code != 0:
        raise CheckFailed("rewynd tui did not show the recorded request and exit 0")


def check_mcp(rewynd: Path, env: dict[str, str]) -> None:
    """rewynd mcp answers initialize, lists its tools, and list_requests returns the request."""
    print(
        f"$ {rewynd} mcp   (initialize, tools/list, tools/call list_requests over stdio)",
        flush=True,
    )
    proc = subprocess.Popen(
        [str(rewynd), "mcp"], env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True
    )
    timer = threading.Timer(30, proc.kill)
    timer.start()
    stdin, stdout = proc.stdin, proc.stdout
    assert stdin and stdout

    def call(id_: int | None, method: str, params: dict) -> dict:
        message = {"jsonrpc": "2.0", "method": method, "params": params}
        if id_ is not None:
            message["id"] = id_
        stdin.write(json.dumps(message) + "\n")
        stdin.flush()
        while id_ is not None:
            line = stdout.readline()
            if not line:
                raise CheckFailed(f"rewynd mcp closed its output before answering {method}")
            reply = json.loads(line)
            if reply.get("id") == id_:
                if "error" in reply:
                    raise CheckFailed(f"rewynd mcp answered {method} with {reply['error']}")
                return reply["result"]
        return {}

    try:
        init = call(
            1,
            "initialize",
            {
                "protocolVersion": "2025-06-18",
                "capabilities": {},
                "clientInfo": {"name": "check-wheels", "version": "1"},
            },
        )
        call(None, "notifications/initialized", {})
        tools = sorted(tool["name"] for tool in call(2, "tools/list", {})["tools"])
        listed = call(3, "tools/call", {"name": "list_requests", "arguments": {}})
    finally:
        stdin.close()
        code = proc.wait()
        timer.cancel()
    print(f"server {init['serverInfo']}; tools {tools}; exit code {code}")
    if "list_requests" not in tools or PATH_RECORDED not in json.dumps(listed) or code != 0:
        raise CheckFailed("rewynd mcp did not list the recorded request through list_requests")


def stop_cores(rewynd: Path) -> None:
    """Stop every `rewynd serve` this check's binary runs, such as the core rewynd run detached."""
    for proc in Path("/proc").glob("[0-9]*"):
        try:
            argv = (proc / "cmdline").read_bytes().split(b"\0")
        except OSError:
            continue
        if argv[:2] == [
            os.path.realpath(rewynd).encode(),
            b"serve",
        ]:  # Go's os.Executable is the real path
            os.kill(int(proc.name), signal.SIGTERM)
            print(f"stopped the core (pid {proc.name})")


def check_install(wheels: Path, expect_version: str | None) -> None:
    no_node_or_go(os.environ.get("PATH", ""))
    if otlp_answers():
        raise CheckFailed(
            "a rewynd core already answers on 127.0.0.1:4318; run this where none does"
        )
    _, version = load_builder().find_any_wheel(wheels)
    with tempfile.TemporaryDirectory(prefix="rewynd-wheel-") as name:
        tmp = Path(name)
        bin_dir, env = fresh_venv(tmp)
        python = str(bin_dir / "python")
        step("install the wheel built from the branch; pip picks it for this platform")
        run(
            [
                python,
                "-m",
                "pip",
                "install",
                "--no-deps",
                "--no-index",
                "--find-links",
                str(wheels),
                f"rewynd=={version}",
            ],
            env,
        )
        run(
            [
                python,
                "-m",
                "pip",
                "install",
                "--find-links",
                str(wheels),
                f"rewynd=={version}",
                "flask",
            ],
            env,
            timeout=600,
        )
        step("rewynd version")
        rewynd = expect_rewynd_on_path(bin_dir, env, expect_version)
        try:
            step("rewynd run: starts the core and records the app run under rewynd-run")
            app = tmp / "app.py"
            app.write_text(APP)
            run([str(rewynd), "run", "--", "rewynd-run", "python", str(app)], env)
            step("rewynd ls")
            wait_recorded(rewynd, env)
            step("rewynd tui")
            check_tui(rewynd, env)
            step("rewynd mcp")
            check_mcp(rewynd, env)
        finally:
            stop_cores(rewynd)


def network_blocked() -> None:
    reasons = []
    for host in ("pypi.org", "1.1.1.1"):
        try:
            socket.create_connection((host, 443), timeout=3).close()
        except OSError as err:
            reasons.append(f"{host}:443 {err.__class__.__name__}: {err}")
        else:
            raise CheckFailed(f"outbound network is open ({host}:443 answered); block it first")
    print("outbound network is blocked: " + "; ".join(reasons))


def check_offline(wheelhouse: Path) -> None:
    network_blocked()
    no_node_or_go(os.environ.get("PATH", ""))
    print("wheelhouse: " + ", ".join(sorted(p.name for p in wheelhouse.iterdir())))
    with tempfile.TemporaryDirectory(prefix="rewynd-offline-") as name:
        tmp = Path(name)
        bin_dir, env = fresh_venv(tmp)
        step("pip install --no-index --find-links: everything from the local directory")
        run(
            [
                str(bin_dir / "python"),
                "-m",
                "pip",
                "install",
                "--no-index",
                "--find-links",
                str(wheelhouse),
                "rewynd",
                "flask",
            ],
            env,
        )
        rewynd = expect_rewynd_on_path(bin_dir, env, None)
        step("start the core from the wheel, then the first rewynd-run")
        print(f"$ {rewynd} serve &", flush=True)
        core = subprocess.Popen([str(rewynd), "serve"], env=env)
        try:
            for _ in range(50):
                if otlp_answers():
                    break
                time.sleep(0.1)
            else:
                raise CheckFailed("rewynd serve did not answer on 127.0.0.1:4318 within 5 s")
            app = tmp / "app.py"
            app.write_text(APP)
            run(["rewynd-run", "python", str(app)], env)
            wait_recorded(rewynd, env)
        finally:
            core.terminate()
            core.wait(timeout=10)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Check the rewynd Python wheel set.")
    sub = parser.add_subparsers(dest="mode", required=True)
    release = sub.add_parser("release", help="inspect the wheel set before it is published")
    release.add_argument(
        "--dist",
        type=Path,
        default=ROOT / "dist",
        help="goreleaser's dist directory: checksums.txt and the release archives",
    )
    release.add_argument(
        "--wheels",
        type=Path,
        default=ROOT / "packages" / "shim-python" / "dist",
        help="the wheels and sdist to publish",
    )
    release.add_argument(
        "--go-mod",
        type=Path,
        default=ROOT / "core" / "go.mod",
        help="the core's go.mod, whose Go release sets the macOS tag",
    )
    release.add_argument("--max-bytes", type=int, default=MAX_WHEEL_BYTES)
    install = sub.add_parser(
        "install", help="install on a clean runner and run rewynd version, run, ls, tui and mcp"
    )
    install.add_argument("--wheels", type=Path, required=True)
    install.add_argument("--expect-version", help="what rewynd version must print after 'rewynd '")
    offline = sub.add_parser(
        "offline", help="install from a local directory with the network blocked, and record"
    )
    offline.add_argument("--wheelhouse", type=Path, required=True)
    args = parser.parse_args(argv)

    if args.mode == "release":
        return check_release(args.dist, args.wheels, args.go_mod, args.max_bytes)
    try:
        if args.mode == "install":
            check_install(args.wheels.resolve(), args.expect_version)
        else:
            check_offline(args.wheelhouse.resolve())
    except (CheckFailed, subprocess.TimeoutExpired) as err:
        print(f"FAIL {err}", flush=True)
        return 1
    print("ok", flush=True)
    return 0


if __name__ == "__main__":
    sys.exit(main())

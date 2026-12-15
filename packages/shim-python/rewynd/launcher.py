"""rewynd-run: launch a Python app with recording on (OpenTelemetry -> the local rewynd core)."""

import os
import shutil
import subprocess
import sys

from rewynd import core, service_name

# Point OpenTelemetry at the local core (OTLP/HTTP on 4318) with sane defaults. setdefault
# means a user's own OTEL_* env still wins.
_DEFAULTS = {
    "OTEL_TRACES_EXPORTER": "otlp",
    "OTEL_LOGS_EXPORTER": "otlp",
    # The core records traces and logs and has no metrics endpoint, so exported metrics would only
    # log 404s. rewynd run sets the same.
    "OTEL_METRICS_EXPORTER": "none",
    "OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
    # The address the core binds, so no name lookup or IPv6-first localhost sits in between.
    "OTEL_EXPORTER_OTLP_ENDPOINT": core.ENDPOINT,
    "OTEL_PYTHON_LOGGING_AUTO_INSTRUMENTATION_ENABLED": "true",
    "OTEL_PYTHON_LOG_CORRELATION": "true",
    # Export batches every 200 ms instead of the SDK's 5 s, so a request reaches the core within
    # a second of its response (D-104). Batching stays; only the wait shortens.
    "OTEL_BSP_SCHEDULE_DELAY": "200",
    "OTEL_BLRP_SCHEDULE_DELAY": "200",
    # rewynd's distro (rewynd/distro.py): the standard one, plus query parameters from the drivers
    # that can report them (TD-13).
    "OTEL_PYTHON_DISTRO": "rewynd",
}

_NO_RECORDER = (
    "rewynd: no recorder is running and no rewynd binary was found. Install a build for this "
    "platform (pip install --force-reinstall rewynd), use npm i -D @rewynd/cli, or download one "
    "from https://github.com/SrinjoyDev/rewynd/releases — then run this command again.\n"
)


def main() -> None:
    args = sys.argv[1:]
    if args and args[0] == "--":
        args = args[1:]
    if not args:
        sys.stderr.write("usage: rewynd-run <command> [args...]   e.g. rewynd-run uvicorn app:app\n")
        sys.exit(1)

    # Production guard, like the Node shim: the app still runs, but uninstrumented and with no
    # OTEL_* defaults injected, so no request data is exported, and no core is started.
    env = os.environ.get("REWYND_ENV", os.environ.get("ENV", ""))
    if env == "production" and os.environ.get("REWYND_FORCE") != "1":
        sys.stderr.write(
            "[rewynd] production detected: running your command without recording "
            "(set REWYND_FORCE=1 to record anyway)\n"
        )
        _launch(args)
    else:
        for key, value in _DEFAULTS.items():
            os.environ.setdefault(key, value)
        # REWYND_SERVICE, then the user's own OTel settings, then the project (D-107).
        os.environ["OTEL_SERVICE_NAME"] = service_name.resolve(os.environ, os.getcwd())
        _record(args)


def _record(args: list[str]) -> None:
    binary = core.find_binary()
    if not core.answers():
        if binary is None:
            sys.stderr.write(_NO_RECORDER)
            sys.exit(1)
        if not core.start(binary):
            sys.stderr.write(f"rewynd: the recorder did not start within {core.START_TIMEOUT:g}s\n")
            sys.exit(1)
        sys.stderr.write(f"rewynd: recording (core started on {core.ADDRESS})\n")

    if os.name == "nt":
        # opentelemetry-instrument starts the app with os.execl, which on Windows also starts it
        # and returns at once, so here the app is instrumented the way it would set it up.
        _put_sitecustomize_first()
        command = args
    else:
        command = ["opentelemetry-instrument", *args]
    if binary is not None:
        # D-110: rewynd run starts the app with the core's OTLP settings, and passes on its
        # signals and exit code.
        command = [binary, "run", "--", *command]
    _launch(command)


def _put_sitecustomize_first() -> None:
    """What opentelemetry-instrument does before it execs the app (run() in
    opentelemetry.instrumentation.auto_instrumentation, 0.66b1): its sitecustomize directory
    first on PYTHONPATH, then the working directory, so the app's interpreter instruments it at
    startup."""
    from opentelemetry.instrumentation import auto_instrumentation

    sitecustomize_dir = os.path.dirname(os.path.abspath(auto_instrumentation.__file__))
    python_path = os.environ.get("PYTHONPATH")
    paths = python_path.split(os.pathsep) if python_path else []
    cwd = os.getcwd()
    if cwd not in paths:
        paths.insert(0, cwd)
    paths = [path for path in paths if path != sitecustomize_dir]
    os.environ["PYTHONPATH"] = os.pathsep.join([sitecustomize_dir, *paths])


def _launch(command: list[str]) -> None:
    """Runs command in place of rewynd-run. On macOS and Linux it replaces this process, so the
    signals, output and exit status are the command's own. Windows has no exec: os.execvp starts
    the program and returns to the prompt at once (CPython issue 19124), so there the command runs
    as a child and its exit code is passed on."""
    if os.name == "nt":
        sys.exit(_run_as_child(command))
    else:
        os.execvp(command[0], command)


def _run_as_child(command: list[str]) -> int:
    # Resolved as opentelemetry-instrument and os.execvp resolve it, PATHEXT included.
    child = subprocess.Popen(
        [shutil.which(command[0]) or command[0], *command[1:]], env=dict(os.environ)
    )
    while True:
        try:
            code = child.wait()
            break
        except KeyboardInterrupt:
            # The console delivered Ctrl+C to the child as well. Wait while it flushes its spans
            # and exits, as rewynd run does on Windows, instead of handing back the prompt early.
            pass
    # A Windows exit code is an unsigned 32-bit value (Ctrl+C ends Python with 0xC000013A), and
    # sys.exit takes a C int: pass on the same 32 bits.
    return code - (1 << 32) if code > 0x7FFFFFFF else code

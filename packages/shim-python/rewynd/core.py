"""The local rewynd core as rewynd-run sees it: the `rewynd` binary a platform wheel installs beside
rewynd-run (the launcher-only wheel and an sdist install none), whether a core answers on its OTLP
port, and starting one the way `rewynd run` does (core/internal/cli/run.go, ensureDaemon)."""

import os
import shutil
import socket
import subprocess
import sys
import sysconfig
import time
from typing import Optional

# Where every core listens for OTLP/HTTP (core/internal/config, DefaultOTLPAddr). rewynd run
# checks and starts the core at this fixed address too.
HOST, PORT = "127.0.0.1", 4318
ADDRESS = f"{HOST}:{PORT}"
ENDPOINT = f"http://{ADDRESS}"

START_TIMEOUT = 3.0  # seconds a core rewynd-run started has to answer (REQ-132)

# How core/internal/cli/detach_windows.go starts the core on Windows: with no console, so closing
# the terminal does not end it, and in a process group of its own, so Ctrl+C there does not either.
_DETACHED_PROCESS = 0x00000008
_CREATE_NEW_PROCESS_GROUP = 0x00000200


def find_binary() -> Optional[str]:
    """The rewynd binary, or None. First the interpreter's scripts directory, where a platform wheel
    installs it; then its user scripts directory (pip install --user, which on Windows is not on
    PATH); then PATH. The order ruff's find_ruff_bin uses for its own wheel-installed binary."""
    name = "rewynd" + (sysconfig.get_config_var("EXE") or "")
    for scripts in (sysconfig.get_path("scripts"), sysconfig.get_path("scripts", _user_scheme())):
        candidate = os.path.join(scripts, name)
        if os.path.isfile(candidate):
            return candidate
    return shutil.which("rewynd")


def _user_scheme() -> str:
    if sys.version_info >= (3, 10):
        return sysconfig.get_preferred_scheme("user")
    if os.name == "nt":
        return "nt_user"
    if sys.platform == "darwin" and getattr(sys, "_framework", None):
        return "osx_framework_user"
    return "posix_user"


def answers(timeout: float = 0.3) -> bool:
    """Whether something accepts connections on the core's OTLP port, checked as rewynd run checks
    it (dialOK)."""
    try:
        socket.create_connection((HOST, PORT), timeout=timeout).close()
    except OSError:
        return False
    return True


def start(binary: str) -> bool:
    """Starts `rewynd serve` detached, so the core outlives the app and rewynd-run, and waits up to
    START_TIMEOUT for it to answer. False when it cannot be started or does not answer in time."""
    windows = os.name == "nt"
    try:
        subprocess.Popen(
            [binary, "serve"],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            # setsid elsewhere, as core/internal/cli/detach_unix.go does
            start_new_session=not windows,
            creationflags=_DETACHED_PROCESS | _CREATE_NEW_PROCESS_GROUP if windows else 0,
        )
    except OSError:
        return False
    deadline = time.monotonic() + START_TIMEOUT
    while not answers():
        if time.monotonic() >= deadline:
            return False
        time.sleep(0.1)
    return True

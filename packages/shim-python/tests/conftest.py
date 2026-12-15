"""The machine rewynd-run runs on, faked at the OS boundary for the launcher tests (REQ-144, AC-6):
the port check, process creation and exec, the places the rewynd binary is looked for, and the
clock. Nothing here imports the launcher's own modules, so the tests also run on a commit that
lacks them and show what that commit does."""

import contextlib
import os
import shutil
import socket
import subprocess
import sysconfig
import time

import pytest

CORE = ("127.0.0.1", 4318)

_real_popen = subprocess.Popen
_real_which = shutil.which
_real_get_path = sysconfig.get_path


class Machine:
    """By default a core answers on 127.0.0.1:4318 and no rewynd binary is installed: the
    launcher-only path. No test starts a real process (unless it sets real_apps), connects to a
    real port, finds a developer's own rewynd or waits in real time."""

    def __init__(self, root):
        self.core_running = True
        # How a core that rewynd-run starts behaves: it answers after this many seconds, or never
        # (None); or starting it fails with this error.
        self.core_answers_after = 0.0
        self.core_start_error = None
        self.app_exit_code = 0
        self.app_interrupts = 0  # Ctrl+C events the app's wait sees before the app exits
        self.real_apps = False  # start apps as real processes; a core start is always faked
        self.processes = []  # every process started: (argv, Popen keyword arguments)
        self.execs = []  # every os.execvp: (file, argv, the environment it would get)
        self.now = 0.0
        self._core_started_at = None
        self.dirs = {}
        for where in ("scripts", "user-scripts", "path"):
            self.dirs[where] = root / where
            self.dirs[where].mkdir(parents=True)

    def install(self, where="scripts"):
        """Puts a rewynd binary where rewynd-run looks for one: the interpreter's scripts directory
        (where a platform wheel puts it), its user scripts directory, or PATH; returns its path."""
        binary = self.dirs[where] / ("rewynd" + (sysconfig.get_config_var("EXE") or ""))
        binary.write_bytes(b"")
        binary.chmod(0o755)
        return str(binary)

    @property
    def core_starts(self):
        return [(argv, kwargs) for argv, kwargs in self.processes if argv[1:] == ["serve"]]

    @property
    def apps(self):
        return [(argv, kwargs) for argv, kwargs in self.processes if argv[1:] != ["serve"]]

    # --- the fakes ---

    def create_connection(self, address, timeout=None, *args, **kwargs):
        started = self._core_started_at
        if tuple(address) == CORE and (
            self.core_running
            or (
                started is not None
                and self.core_answers_after is not None
                and self.now >= started + self.core_answers_after
            )
        ):
            return _Connection()
        raise ConnectionRefusedError(111, "Connection refused")

    def popen(self, args, **kwargs):
        args = list(args)
        self.processes.append((args, kwargs))
        if args[1:] == ["serve"]:
            if self.core_start_error is not None:
                raise self.core_start_error
            self._core_started_at = self.now
            return _Process(0, 0)
        if self.real_apps:
            return _real_popen(args, **kwargs)
        return _Process(self.app_exit_code, self.app_interrupts)

    def execvp(self, file, args):
        self.execs.append((file, list(args), dict(os.environ)))

    def which(self, cmd, mode=os.F_OK | os.X_OK, path=None):
        return _real_which(cmd, mode, path=str(self.dirs["path"]))

    def get_path(self, name, *args, **kwargs):
        if name != "scripts":
            return _real_get_path(name, *args, **kwargs)
        user = bool(args[0] if args else kwargs.get("scheme"))  # the user scheme, not the default
        return str(self.dirs["user-scripts" if user else "scripts"])

    def monotonic(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds


class _Connection:
    def close(self):
        pass


class _Process:
    def __init__(self, exit_code, interrupts):
        self.exit_code, self.interrupts = exit_code, interrupts

    def wait(self, timeout=None):
        if self.interrupts:
            self.interrupts -= 1
            raise KeyboardInterrupt
        return self.exit_code


@pytest.fixture
def machine(monkeypatch, tmp_path):
    fake = Machine(tmp_path / "machine")
    monkeypatch.setattr(socket, "create_connection", fake.create_connection)
    monkeypatch.setattr(subprocess, "Popen", fake.popen)
    monkeypatch.setattr(os, "execvp", fake.execvp)
    monkeypatch.setattr(shutil, "which", fake.which)
    monkeypatch.setattr(sysconfig, "get_path", fake.get_path)
    monkeypatch.setattr(time, "monotonic", fake.monotonic)
    monkeypatch.setattr(time, "sleep", fake.sleep)
    return fake


@pytest.fixture
def on_windows(monkeypatch):
    """Takes the path rewynd-run takes on Windows, on any OS: os.name is "nt" only inside the with
    block, so pytest itself never runs with it. The OpenTelemetry package that path reads is
    imported first, as on this OS: an import under the fake os.name would build Windows paths."""
    import opentelemetry.instrumentation.auto_instrumentation  # noqa: F401

    @contextlib.contextmanager
    def on_windows():
        with monkeypatch.context() as patch:
            patch.setattr(os, "name", "nt")
            yield

    return on_windows

"""Tests for `rewynd-run` (rewynd.launcher.main). The machine fixture (conftest.py) fakes the port
check, process creation, exec and the places the rewynd binary is looked for, so nothing real is
started, exec'd or connected to, and os.environ is a per-test copy, so no variable leaks between
tests. One test, at the end, starts a real app, as REQ-134's regression asks."""

import os
import subprocess
import sys

import pytest

from rewynd import launcher

GUARD_VARS = ("REWYND_ENV", "ENV", "REWYND_FORCE")


@pytest.fixture(autouse=True)
def environ(monkeypatch):
    # A copy of the real environment without anything that steers the launcher, so each test
    # starts from a known state and whatever main() writes is gone after the test.
    env = {k: v for k, v in os.environ.items() if not k.startswith("OTEL_") and k not in GUARD_VARS}
    monkeypatch.setattr(os, "environ", env)
    return env


@pytest.fixture
def execs(machine):
    # Each os.execvp: the program, its argv and the environment the new process would inherit.
    return machine.execs


def run(monkeypatch, *argv):
    monkeypatch.setattr("sys.argv", ["rewynd-run", *argv])
    launcher.main()


# --- production guard -----------------------------------------------------------------------


@pytest.mark.parametrize("env_var", ["ENV", "REWYND_ENV"])
def test_production_runs_the_command_without_recording(
    monkeypatch, capsys, environ, execs, env_var
):
    monkeypatch.setenv(env_var, "production")
    before = dict(environ)

    run(monkeypatch, "uvicorn", "app:app", "--port", "8000")

    assert len(execs) == 1, "the launcher must exec exactly once: the user's own command"
    file, args, exec_env = execs[0]
    assert file == "uvicorn"
    assert args == ["uvicorn", "app:app", "--port", "8000"]
    assert not [k for k in exec_env if k.startswith("OTEL_")]
    assert environ == before
    err = capsys.readouterr().err
    assert "[rewynd]" in err and "REWYND_FORCE=1" in err


def test_production_guard_needs_force_to_be_exactly_1(monkeypatch, environ, execs):
    monkeypatch.setenv("ENV", "production")
    monkeypatch.setenv("REWYND_FORCE", "true")

    run(monkeypatch, "uvicorn", "app:app")

    assert [(file, args) for file, args, _ in execs] == [("uvicorn", ["uvicorn", "app:app"])]
    assert not [k for k in environ if k.startswith("OTEL_")]


@pytest.mark.parametrize("env_var", ["ENV", "REWYND_ENV"])
def test_production_with_force_still_records(monkeypatch, capsys, execs, env_var):
    monkeypatch.setenv(env_var, "production")
    monkeypatch.setenv("REWYND_FORCE", "1")

    run(monkeypatch, "uvicorn", "app:app")

    assert len(execs) == 1
    file, args, exec_env = execs[0]
    assert file == "opentelemetry-instrument"
    assert args == ["opentelemetry-instrument", "uvicorn", "app:app"]
    for key, value in launcher._DEFAULTS.items():
        assert exec_env[key] == value
    assert capsys.readouterr().err == ""


# --- non-production (unchanged) -------------------------------------------------------------


@pytest.mark.parametrize(
    "guard",
    [
        {},
        {"ENV": "development"},
        {"REWYND_ENV": "staging"},
        {"REWYND_ENV": "development", "ENV": "production"},
    ],
    ids=["unset", "ENV=development", "REWYND_ENV=staging", "REWYND_ENV-wins-over-ENV"],
)
def test_outside_production_wraps_the_command_in_opentelemetry_instrument(
    monkeypatch, capsys, execs, guard
):
    for key, value in guard.items():
        monkeypatch.setenv(key, value)

    run(monkeypatch, "flask", "--app", "app", "run")

    assert len(execs) == 1
    file, args, exec_env = execs[0]
    assert file == "opentelemetry-instrument"
    assert args == ["opentelemetry-instrument", "flask", "--app", "app", "run"]
    for key, value in launcher._DEFAULTS.items():
        assert exec_env[key] == value
    assert capsys.readouterr().err == ""


def test_a_leading_double_dash_is_stripped(monkeypatch, execs):
    run(monkeypatch, "--", "python", "manage.py", "runserver", "--", "x")

    assert [(file, args) for file, args, _ in execs] == [
        (
            "opentelemetry-instrument",
            ["opentelemetry-instrument", "python", "manage.py", "runserver", "--", "x"],
        )
    ]


def test_a_users_own_otel_settings_win_over_the_defaults(monkeypatch, execs):
    monkeypatch.setenv("OTEL_SERVICE_NAME", "billing")
    monkeypatch.setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector:4318")

    run(monkeypatch, "gunicorn", "app:app")

    _, _, exec_env = execs[0]
    assert exec_env["OTEL_SERVICE_NAME"] == "billing"
    assert exec_env["OTEL_EXPORTER_OTLP_ENDPOINT"] == "http://collector:4318"
    assert exec_env["OTEL_TRACES_EXPORTER"] == launcher._DEFAULTS["OTEL_TRACES_EXPORTER"]


# --- usage errors ---------------------------------------------------------------------------


@pytest.mark.parametrize("guard", [{}, {"ENV": "production"}], ids=["development", "production"])
@pytest.mark.parametrize("argv", [[], ["--"]], ids=["no-args", "only-double-dash"])
def test_a_missing_command_exits_with_the_usage_message(monkeypatch, capsys, execs, guard, argv):
    for key, value in guard.items():
        monkeypatch.setenv(key, value)

    with pytest.raises(SystemExit) as exit_info:
        run(monkeypatch, *argv)

    assert exit_info.value.code == 1
    assert "usage: rewynd-run <command> [args...]" in capsys.readouterr().err
    assert execs == []


# --- the recorder: started when none runs, or a clear failure (REQ-131, REQ-132) -------------

APP = ["uvicorn", "app:app"]
STARTED = "rewynd: recording (core started on 127.0.0.1:4318)\n"
NO_RECORDER = (
    "rewynd: no recorder is running and no rewynd binary was found. Install a build for this "
    "platform (pip install --force-reinstall rewynd), use npm i -D @rewynd/cli, or download one "
    "from https://github.com/SrinjoyDev/rewynd/releases — then run this command again.\n"
)
NOT_STARTED = "rewynd: the recorder did not start within 3s\n"


def test_with_no_core_it_starts_the_installed_one_says_so_once_and_hands_the_launch_to_rewynd_run(
    monkeypatch, capsys, machine
):
    machine.core_running = False
    machine.core_answers_after = 2.5
    binary = machine.install("scripts")

    run(monkeypatch, *APP)

    # `rewynd serve`, detached: in a session of its own and with no terminal streams, so it keeps
    # recording after the app and the launcher exit, as the core rewynd run starts does.
    [(argv, kwargs)] = machine.core_starts
    assert argv == [binary, "serve"]
    assert kwargs["start_new_session"] is True
    for stream in ("stdin", "stdout", "stderr"):
        assert kwargs[stream] == subprocess.DEVNULL
    assert machine.now >= 2.5, "the launch must wait until the core answers"
    assert capsys.readouterr().err == STARTED
    assert [(file, args) for file, args, _ in machine.execs] == [
        (binary, [binary, "run", "--", "opentelemetry-instrument", *APP])
    ]
    assert machine.apps == [], "on macOS and Linux rewynd run replaces rewynd-run"


def test_with_a_core_running_nothing_is_started_or_printed_and_rewynd_run_launches_the_app(
    monkeypatch, capsys, machine
):
    binary = machine.install("scripts")

    run(monkeypatch, *APP)

    assert machine.processes == []
    assert capsys.readouterr().err == ""
    assert [(file, args) for file, args, _ in machine.execs] == [
        (binary, [binary, "run", "--", "opentelemetry-instrument", *APP])
    ]


def test_with_no_core_and_no_binary_it_says_how_to_get_one_and_exits_1_without_the_app(
    monkeypatch, capsys, machine
):
    machine.core_running = False

    with pytest.raises(SystemExit) as exit_info:
        run(monkeypatch, *APP)

    assert exit_info.value.code == 1
    assert capsys.readouterr().err == NO_RECORDER
    assert machine.execs == [] and machine.processes == []


def test_a_core_that_does_not_answer_within_3s_stops_the_launch_with_exit_1(
    monkeypatch, capsys, machine
):
    machine.core_running = False
    machine.core_answers_after = None
    machine.install("scripts")

    with pytest.raises(SystemExit) as exit_info:
        run(monkeypatch, *APP)

    assert exit_info.value.code == 1
    assert capsys.readouterr().err == NOT_STARTED
    assert 3.0 <= machine.now < 3.5
    assert len(machine.core_starts) == 1
    assert machine.execs == [] and machine.apps == []


def test_a_binary_that_cannot_be_started_stops_the_launch_at_once_with_exit_1(
    monkeypatch, capsys, machine
):
    machine.core_running = False
    machine.core_start_error = PermissionError(13, "Permission denied")
    machine.install("scripts")

    with pytest.raises(SystemExit) as exit_info:
        run(monkeypatch, *APP)

    assert exit_info.value.code == 1
    assert capsys.readouterr().err == NOT_STARTED
    assert machine.now == 0, "nothing was started, so there is nothing to wait for"
    assert machine.execs == []


def test_the_launcher_only_package_records_through_a_core_that_is_already_running(
    monkeypatch, capsys, machine
):
    run(monkeypatch, *APP)

    assert machine.processes == []
    assert capsys.readouterr().err == ""
    assert [(file, args) for file, args, _ in machine.execs] == [
        ("opentelemetry-instrument", ["opentelemetry-instrument", *APP])
    ]


@pytest.mark.parametrize(
    "installed, used",
    [
        (["scripts", "user-scripts", "path"], "scripts"),
        (["user-scripts", "path"], "user-scripts"),
        (["path"], "path"),
    ],
    ids=["scripts-directory-first", "then-the-user-scripts-directory", "then-path"],
)
def test_the_binary_is_looked_for_beside_the_interpreter_before_path(
    monkeypatch, machine, installed, used
):
    binaries = {where: machine.install(where) for where in installed}

    run(monkeypatch, *APP)

    [(file, _, _)] = machine.execs
    assert file == binaries[used]


# --- what the app is given (REQ-131 criteria 4 to 6) ----------------------------------------


@pytest.mark.parametrize("binary", [True, False], ids=["through-rewynd-run", "launcher-only"])
def test_the_default_endpoint_is_the_address_the_core_binds(monkeypatch, machine, binary):
    if binary:
        machine.install("scripts")

    run(monkeypatch, *APP)

    [(_, _, exec_env)] = machine.execs
    assert exec_env["OTEL_EXPORTER_OTLP_ENDPOINT"] == "http://127.0.0.1:4318"


def test_the_python_defaults_and_service_name_reach_the_app_and_a_users_own_values_win(
    monkeypatch, machine, tmp_path
):
    (tmp_path / "pyproject.toml").write_text('[project]\nname = "orders-api"\n')
    monkeypatch.chdir(tmp_path)
    monkeypatch.setenv("OTEL_PYTHON_LOG_CORRELATION", "false")
    monkeypatch.setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector:4318")
    monkeypatch.setenv("OTEL_METRICS_EXPORTER", "otlp")
    machine.install("scripts")

    run(monkeypatch, *APP)

    [(_, _, exec_env)] = machine.execs
    assert exec_env["OTEL_PYTHON_LOGGING_AUTO_INSTRUMENTATION_ENABLED"] == "true"
    assert exec_env["OTEL_SERVICE_NAME"] == "orders-api"
    assert exec_env["OTEL_PYTHON_LOG_CORRELATION"] == "false"
    assert exec_env["OTEL_EXPORTER_OTLP_ENDPOINT"] == "http://collector:4318"
    assert exec_env["OTEL_METRICS_EXPORTER"] == "otlp"


def test_metrics_are_not_exported_because_the_core_has_no_metrics_endpoint(monkeypatch, machine):
    run(monkeypatch, *APP)

    [(_, _, exec_env)] = machine.execs
    assert exec_env["OTEL_METRICS_EXPORTER"] == "none"


def test_in_production_the_guard_runs_first_and_no_core_is_started(monkeypatch, capsys, machine):
    monkeypatch.setenv("ENV", "production")
    machine.core_running = False
    machine.install("scripts")

    run(monkeypatch, *APP)

    assert machine.processes == []
    assert [(file, args) for file, args, _ in machine.execs] == [(APP[0], APP)]
    err = capsys.readouterr().err
    assert err.startswith("[rewynd] production detected") and "rewynd: " not in err


# --- Windows: the app runs as a child of rewynd-run (REQ-134) -------------------------------

WINDOWS_APP = ["python", "-c", "import sys; sys.exit(3)"]


def sitecustomize_dir():
    from opentelemetry.instrumentation import auto_instrumentation

    return os.path.dirname(os.path.abspath(auto_instrumentation.__file__))


@pytest.mark.parametrize("binary", [True, False], ids=["through-rewynd-run", "launcher-only"])
def test_regression_on_windows_the_app_is_a_child_whose_exit_code_is_passed_on_with_no_execvp(
    monkeypatch, machine, on_windows, binary
):
    rewynd = machine.install("scripts") if binary else None
    machine.app_exit_code = 3

    with on_windows():
        with pytest.raises(SystemExit) as exit_info:
            run(monkeypatch, *WINDOWS_APP)

    assert exit_info.value.code == 3
    assert machine.execs == [], "os.execvp on Windows returns to the prompt while the app runs"
    [(argv, kwargs)] = machine.apps
    # opentelemetry-instrument would os.execl the app and end at once too, so the launcher puts
    # its sitecustomize directory, then the working directory, first on PYTHONPATH itself.
    assert argv == ([rewynd, "run", "--", *WINDOWS_APP] if binary else WINDOWS_APP)
    app_env = kwargs["env"]
    assert app_env["PYTHONPATH"].split(os.pathsep)[:2] == [sitecustomize_dir(), os.getcwd()]
    for key, value in launcher._DEFAULTS.items():
        assert app_env[key] == value


def test_on_windows_the_production_guard_also_runs_the_app_as_a_child(
    monkeypatch, capsys, machine, on_windows
):
    monkeypatch.setenv("REWYND_ENV", "production")
    machine.app_exit_code = 7

    with on_windows():
        with pytest.raises(SystemExit) as exit_info:
            run(monkeypatch, *APP)

    assert exit_info.value.code == 7
    assert machine.execs == []
    [(argv, kwargs)] = machine.apps
    assert argv == APP
    app_env = kwargs["env"]
    assert "PYTHONPATH" not in app_env and not [k for k in app_env if k.startswith("OTEL_")]
    assert capsys.readouterr().err.startswith("[rewynd] production detected")


def test_on_windows_ctrl_c_waits_for_the_app_and_passes_on_its_exit_code(
    monkeypatch, machine, on_windows
):
    # The console sends Ctrl+C to the app and rewynd-run alike; Python then ends the app with
    # STATUS_CONTROL_C_EXIT, an exit code above a C int.
    machine.app_interrupts = 1
    machine.app_exit_code = 0xC000013A

    with on_windows():
        with pytest.raises(SystemExit) as exit_info:
            run(monkeypatch, *APP)

    assert len(machine.apps) == 1, "the app is waited for, not started again"
    assert exit_info.value.code & 0xFFFFFFFF == 0xC000013A
    assert -(1 << 31) <= exit_info.value.code < (1 << 31)


def test_on_windows_the_core_starts_with_no_console_in_a_process_group_of_its_own(
    monkeypatch, capsys, machine, on_windows
):
    machine.core_running = False
    binary = machine.install("scripts")

    with on_windows():
        with pytest.raises(SystemExit):
            run(monkeypatch, *APP)

    [(argv, kwargs)] = machine.core_starts
    assert argv == [binary, "serve"]
    detached_process, create_new_process_group = 0x00000008, 0x00000200
    assert kwargs["creationflags"] == detached_process | create_new_process_group
    assert not kwargs["start_new_session"]
    assert capsys.readouterr().err == STARTED


@pytest.mark.parametrize(
    "existing, expected",
    [
        (None, ["{site}", "{cwd}"]),
        ("a{sep}b", ["{site}", "{cwd}", "a", "b"]),
        ("a{sep}{cwd}", ["{site}", "a", "{cwd}"]),
        ("{site}{sep}a", ["{site}", "{cwd}", "a"]),
    ],
    ids=["unset", "kept-after", "cwd-already-there", "sitecustomize-moved-first"],
)
def test_on_windows_pythonpath_is_set_as_opentelemetry_instrument_sets_it(
    monkeypatch, machine, on_windows, existing, expected
):
    fill = dict(site=sitecustomize_dir(), cwd=os.getcwd(), sep=os.pathsep)
    if existing is not None:
        monkeypatch.setenv("PYTHONPATH", existing.format(**fill))

    with on_windows():
        with pytest.raises(SystemExit):
            run(monkeypatch, *APP)

    [(_, kwargs)] = machine.apps
    assert kwargs["env"]["PYTHONPATH"] == os.pathsep.join(item.format(**fill) for item in expected)


# A real app for the child-process path: it outlives a launcher that does not wait, reports the
# sitecustomize module it started with, and exits 3.
CHILD = """
import sys, time
time.sleep(0.3)
with open(sys.argv[1], "w") as report:
    report.write(getattr(sys.modules.get("sitecustomize"), "__file__", None) or "")
sys.exit(3)
"""


def test_regression_on_windows_the_launcher_waits_for_a_real_instrumented_app_and_its_exit_code(
    monkeypatch, machine, on_windows, tmp_path
):
    # REQ-134 criterion 1 on Linux, through the path Windows takes: a real Python child, with a
    # core answering and no binary, so that the child is the app itself. Nothing is exported.
    machine.real_apps = True
    monkeypatch.setenv("OTEL_TRACES_EXPORTER", "none")
    monkeypatch.setenv("OTEL_LOGS_EXPORTER", "none")
    report = tmp_path / "sitecustomize"

    with on_windows():
        with pytest.raises(SystemExit) as exit_info:
            run(monkeypatch, sys.executable, "-c", CHILD, str(report))

    assert exit_info.value.code == 3
    assert machine.execs == []
    assert report.read_text() == os.path.join(sitecustomize_dir(), "sitecustomize.py")

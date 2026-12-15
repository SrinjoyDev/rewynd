"""Tests for rewynd's OpenTelemetry distro (rewynd.distro, TD-13) and how rewynd-run selects it
(REQ-043): psycopg2 and psycopg are instrumented with capture_parameters=True unless
REWYND_CAPTURE_PARAMS=0, every other instrumentation is loaded as the standard distro loads it, and
the launcher sets OTEL_PYTHON_DISTRO=rewynd outside production unless the user set it.
os.environ is a per-test copy, the instrumentations are stand-ins that record what they are given,
and the machine fixture (conftest.py) records os.execvp instead of running it."""

import os
import sys

import pytest

from opentelemetry.distro import OpenTelemetryDistro
from opentelemetry.instrumentation.auto_instrumentation._load import _load_distro
from rewynd import distro, launcher

if sys.version_info >= (3, 11):
    import tomllib
else:
    import tomli as tomllib

PYPROJECT = os.path.join(os.path.dirname(__file__), os.pardir, "pyproject.toml")

# The database instrumentations whose resolved versions were read: psycopg2 and psycopg read
# capture_parameters in instrument() at 0.66b1 and 0.62b1; the others do not.
CAPTURING = ["psycopg2", "psycopg"]
NOT_CAPTURING = ["mysql", "pymysql", "mysqlclient", "sqlite3", "aiopg", "asyncpg", "sqlalchemy"]
OTHERS = ["fastapi", "flask", "django", "requests", "httpx", "logging"]


@pytest.fixture(autouse=True)
def environ(monkeypatch):
    # rewynd-run's environment for the app: the distro chosen by name, nothing else rewynd or
    # OpenTelemetry reads.
    env = {
        k: v
        for k, v in os.environ.items()
        if not k.startswith(("OTEL_", "REWYND_")) and k not in ("ENV",)
    }
    env["OTEL_PYTHON_DISTRO"] = "rewynd"
    monkeypatch.setattr(os, "environ", env)
    return env


class EntryPoint:
    """An opentelemetry_instrumentor entry point whose instrumentor records instrument()'s
    keyword arguments, as opentelemetry-instrument's _load_instrumentors hands it to the distro."""

    def __init__(self, name):
        self.name = name
        self.calls = []

    def load(self):
        calls = self.calls

        class Instrumentor:
            def instrument(self, **kwargs):
                calls.append(kwargs)

        return Instrumentor


def load(name):
    """What the instrumentation `name` is given when rewynd's distro loads it."""
    entry_point = EntryPoint(name)
    distro.RewyndDistro().load_instrumentor(entry_point, skip_dep_check=True)
    [kwargs] = entry_point.calls
    return kwargs


# --- the distro (AC-1, AC-2, AC-4) ----------------------------------------------------------


@pytest.mark.parametrize("name", CAPTURING)
def test_psycopg2_and_psycopg_are_instrumented_with_capture_parameters(name):
    assert load(name) == {"skip_dep_check": True, "capture_parameters": True}


@pytest.mark.parametrize("name", NOT_CAPTURING + OTHERS)
def test_every_other_instrumentation_gets_exactly_what_the_standard_distro_passes(name):
    assert load(name) == {"skip_dep_check": True}


def test_only_the_drivers_confirmed_to_read_the_keyword_capture():
    assert distro.CAPTURES_PARAMETERS == set(CAPTURING)


@pytest.mark.parametrize("name", CAPTURING)
def test_rewynd_capture_params_0_turns_capture_off(environ, name):
    environ["REWYND_CAPTURE_PARAMS"] = "0"

    assert load(name) == {"skip_dep_check": True}


@pytest.mark.parametrize("value", ["1", "true", "false", "", "00"])
def test_only_0_turns_capture_off_as_in_the_node_shim(environ, value):
    environ["REWYND_CAPTURE_PARAMS"] = value

    assert load("psycopg2")["capture_parameters"] is True


@pytest.mark.parametrize("chosen", [None, "distro", ""], ids=["unset", "another", "empty"])
def test_a_distro_not_chosen_by_name_captures_nothing(environ, chosen):
    # opentelemetry-instrument with OTEL_PYTHON_DISTRO unset takes the first distro it finds,
    # which can be rewynd's once rewynd is installed: it must then add nothing.
    environ.pop("OTEL_PYTHON_DISTRO")
    if chosen is not None:
        environ["OTEL_PYTHON_DISTRO"] = chosen

    assert load("psycopg2") == {"skip_dep_check": True}


def test_a_callers_own_capture_parameters_is_kept():
    entry_point = EntryPoint("psycopg2")

    distro.RewyndDistro().load_instrumentor(entry_point, capture_parameters=False)

    assert entry_point.calls == [{"capture_parameters": False}]


def test_it_configures_the_app_as_the_standard_distro_does(monkeypatch, environ):
    def configured(chosen):
        monkeypatch.setattr(os, "environ", dict(environ))
        chosen.configure()
        return os.environ

    assert isinstance(distro.RewyndDistro(), OpenTelemetryDistro)
    assert configured(distro.RewyndDistro()) == configured(OpenTelemetryDistro())


# --- selection by name ----------------------------------------------------------------------


def test_pyproject_registers_the_distro_under_the_name_the_launcher_sets():
    with open(PYPROJECT, "rb") as f:
        entry_points = tomllib.load(f)["project"]["entry-points"]["opentelemetry_distro"]

    assert entry_points == {distro.NAME: "rewynd.distro:RewyndDistro"}
    assert launcher._DEFAULTS["OTEL_PYTHON_DISTRO"] == distro.NAME


def test_opentelemetry_instrument_selects_rewynds_distro_by_its_name():
    # The installed entry point, through the loader opentelemetry-instrument itself runs.
    assert type(_load_distro()) is distro.RewyndDistro


# --- the launcher sets OTEL_PYTHON_DISTRO (AC-1, AC-4) --------------------------------------


@pytest.fixture
def launch(monkeypatch, machine, environ):
    """Runs rewynd-run with the given environment; returns the environment its os.execvp would
    give the app."""

    def launch(**env):
        environ.pop("OTEL_PYTHON_DISTRO")
        environ.update(env)
        monkeypatch.setattr("sys.argv", ["rewynd-run", "uvicorn", "app:app"])
        launcher.main()
        [(_, _, exec_env)] = machine.execs
        return exec_env

    return launch


def test_the_launcher_selects_rewynds_distro(launch):
    assert launch()["OTEL_PYTHON_DISTRO"] == "rewynd"


def test_a_users_own_distro_wins(launch):
    assert launch(OTEL_PYTHON_DISTRO="distro")["OTEL_PYTHON_DISTRO"] == "distro"


def test_the_launcher_sets_no_rewynd_capture_params_of_its_own(launch):
    assert "REWYND_CAPTURE_PARAMS" not in launch()


def test_a_users_rewynd_capture_params_0_reaches_the_app(launch):
    assert launch(REWYND_CAPTURE_PARAMS="0")["REWYND_CAPTURE_PARAMS"] == "0"


@pytest.mark.parametrize("guard", ["ENV", "REWYND_ENV"])
def test_in_production_the_guard_runs_first_and_selects_no_distro(launch, capsys, guard):
    exec_env = launch(**{guard: "production"})

    assert "OTEL_PYTHON_DISTRO" not in exec_env
    assert capsys.readouterr().err.startswith("[rewynd] production detected")


def test_in_production_with_force_the_distro_is_selected(launch):
    assert launch(ENV="production", REWYND_FORCE="1")["OTEL_PYTHON_DISTRO"] == "rewynd"


def test_on_windows_the_app_child_gets_the_distro_too(monkeypatch, machine, on_windows, environ):
    environ.pop("OTEL_PYTHON_DISTRO")
    monkeypatch.setattr("sys.argv", ["rewynd-run", "uvicorn", "app:app"])

    with on_windows():
        with pytest.raises(SystemExit):
            launcher.main()

    [(_, kwargs)] = machine.apps
    assert kwargs["env"]["OTEL_PYTHON_DISTRO"] == "rewynd"

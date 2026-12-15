"""Tests for the service name rewynd-run records under (rewynd.service_name.resolve, D-107): one test
per step of the precedence, the edge cases of each step, and the launcher exporting the result."""

import ntpath
import os
import posixpath
import sys

import pytest

from rewynd import launcher, service_name

# Every step set at once, so each step's test also shows it wins over every step below it.
ALL = {
    "REWYND_SERVICE": "from-rewynd",
    "OTEL_SERVICE_NAME": "from-otel",
    "OTEL_RESOURCE_ATTRIBUTES": "deployment.environment=dev,service.name=from-resource",
}


def without(*names):
    return {k: v for k, v in ALL.items() if k not in names}


def tree(root, files):
    """Writes `files` (relative path -> content, or None for a directory) under root."""
    for rel, content in files.items():
        file = root / rel
        if content is None:
            file.mkdir(parents=True, exist_ok=True)
        else:
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_text(content)
    return root


@pytest.fixture
def app_dir(tmp_path):
    # An app running in src/ of a directory named from-dir, whose pyproject.toml is named
    # from-pyproject.
    tree(tmp_path, {"from-dir/pyproject.toml": '[project]\nname = "from-pyproject"\n', "from-dir/src": None})
    return str(tmp_path / "from-dir" / "src")


# --- precedence -----------------------------------------------------------------------------


def test_step_1_rewynd_service_wins_over_every_other_step(app_dir):
    assert service_name.resolve(ALL, app_dir) == "from-rewynd"


def test_step_2_otel_service_name_wins_over_the_project_file_and_the_directory(app_dir):
    assert service_name.resolve(without("REWYND_SERVICE"), app_dir) == "from-otel"


def test_step_3_service_name_in_otel_resource_attributes_comes_next(app_dir):
    env = without("REWYND_SERVICE", "OTEL_SERVICE_NAME")
    assert service_name.resolve(env, app_dir) == "from-resource"


def test_step_4_the_nearest_pyproject_project_name_comes_next(app_dir):
    assert service_name.resolve({}, app_dir) == "from-pyproject"


@pytest.mark.parametrize(
    "cwd, path", [("/work/shop", posixpath), ("C:\\work\\shop", ntpath)], ids=["posix", "windows"]
)
def test_step_5_the_working_directory_name_comes_next(cwd, path):
    assert service_name.resolve({}, cwd, path=path) == "shop"


@pytest.mark.parametrize("cwd, path", [("/", posixpath), ("C:\\", ntpath)], ids=["posix", "windows"])
def test_step_6_app_is_last_for_a_directory_with_no_name(cwd, path):
    assert service_name.resolve({}, cwd, path=path) == "app"


# --- environment variables ------------------------------------------------------------------


def test_an_empty_or_blank_variable_counts_as_unset_and_names_are_trimmed(app_dir):
    blank = {"REWYND_SERVICE": "", "OTEL_SERVICE_NAME": "  ", "OTEL_RESOURCE_ATTRIBUTES": ""}
    assert service_name.resolve(blank, app_dir) == "from-pyproject"
    assert service_name.resolve({**blank, "OTEL_SERVICE_NAME": " billing "}, app_dir) == "billing"


def test_otel_resource_attributes_values_are_trimmed_and_percent_decoded(app_dir):
    env = {"OTEL_RESOURCE_ATTRIBUTES": " team=core , service.name = orders%20api%2Cv2 "}
    assert service_name.resolve(env, app_dir) == "orders api,v2"


# The OpenTelemetry Python SDK skips a pair without "=" and splits at the first "=", so the
# launcher reads the variable the same way.
@pytest.mark.parametrize(
    "raw, expected",
    [
        ("oops,service.name=billing", "billing"),
        ("service.name=a=b", "a=b"),
        ("deployment.environment=dev", "from-pyproject"),
        ("service.name=", "from-pyproject"),
    ],
)
def test_otel_resource_attributes_is_read_as_the_python_sdk_reads_it(app_dir, raw, expected):
    assert service_name.resolve({"OTEL_RESOURCE_ATTRIBUTES": raw}, app_dir) == expected


# --- pyproject.toml lookup ------------------------------------------------------------------


def test_the_nearest_pyproject_wins_over_one_further_up(tmp_path):
    tree(
        tmp_path,
        {
            "pyproject.toml": '[project]\nname = "outer"\n',
            "inner/pyproject.toml": '[project]\nname = "inner"\n',
            "inner/src": None,
        },
    )
    assert service_name.resolve({}, str(tmp_path / "inner" / "src")) == "inner"


def test_a_malformed_or_nameless_pyproject_is_skipped(tmp_path):
    tree(
        tmp_path,
        {
            "pyproject.toml": '[project]\nname = "from-pyproject"\n',
            "a/pyproject.toml": "[project\nname = ",
            "a/b/pyproject.toml": "[tool.black]\nline-length = 100\n",
            "a/b/c/pyproject.toml": "[project]\nversion = \"1.0\"\n",
            "a/b/c/d/pyproject.toml": "[project]\nname = 42\n",
            "a/b/c/d/e/pyproject.toml": 'project = "not a table"\n',
            "a/b/c/d/e/f/pyproject.toml": '[project]\nname = "  "\n',
        },
    )
    (tmp_path / "a/b/c/d/e/f/g").mkdir()
    (tmp_path / "a/b/c/d/e/f/g/pyproject.toml").write_bytes(b'[project]\nname = "\xff"\n')
    assert service_name.resolve({}, str(tmp_path / "a/b/c/d/e/f/g")) == "from-pyproject"


def test_a_pyproject_that_cannot_be_read_is_skipped(tmp_path):
    tree(tmp_path, {"pyproject.toml": '[project]\nname = "from-pyproject"\n', "a/pyproject.toml": None})
    assert service_name.resolve({}, str(tmp_path / "a")) == "from-pyproject"


@pytest.mark.skipif(
    sys.platform == "win32" or getattr(os, "geteuid", lambda: 1)() == 0,
    reason="permissions do not stop this user",
)
def test_a_pyproject_without_read_permission_is_skipped(tmp_path):
    tree(
        tmp_path,
        {"pyproject.toml": '[project]\nname = "from-pyproject"\n', "a/pyproject.toml": '[project]\nname = "secret"\n'},
    )
    (tmp_path / "a" / "pyproject.toml").chmod(0)
    assert service_name.resolve({}, str(tmp_path / "a")) == "from-pyproject"


# --- through the launcher -------------------------------------------------------------------


@pytest.fixture
def launch(monkeypatch, machine):
    """Runs rewynd-run in `cwd` with `env` as its whole environment, os.execvp recorded instead of
    run and a core answering (the machine fixture); returns the environment the app would get."""

    def launch(cwd, env):
        calls = []
        monkeypatch.setattr(os, "environ", dict(env))
        monkeypatch.setattr(os, "execvp", lambda file, args: calls.append(dict(os.environ)))
        monkeypatch.setattr("sys.argv", ["rewynd-run", "uvicorn", "app:app"])
        monkeypatch.chdir(cwd)
        launcher.main()
        assert len(calls) == 1
        return calls[0]

    return launch


@pytest.fixture
def orders_api(tmp_path):
    tree(tmp_path, {"pyproject.toml": '[project]\nname = "orders-api"\n'})
    return tmp_path


def test_regression_the_launcher_exports_the_pyproject_name_with_no_service_variables(launch, orders_api):
    assert launch(orders_api, {})["OTEL_SERVICE_NAME"] == "orders-api"


def test_the_launcher_keeps_a_users_own_otel_service_name_over_the_pyproject_name(launch, orders_api):
    assert launch(orders_api, {"OTEL_SERVICE_NAME": "billing"})["OTEL_SERVICE_NAME"] == "billing"


def test_the_launcher_exports_rewynd_service_over_otel_service_name(launch, orders_api):
    env = {"REWYND_SERVICE": "orders", "OTEL_SERVICE_NAME": "billing"}
    assert launch(orders_api, env)["OTEL_SERVICE_NAME"] == "orders"

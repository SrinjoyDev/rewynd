"""Tests for the export delays rewynd-run gives the app (REQ-106, D-104): span and log batches go out
every 200 ms unless the user set OTEL_BSP_SCHEDULE_DELAY or OTEL_BLRP_SCHEDULE_DELAY, whose values
always win. os.environ is replaced per test, os.execvp is recorded, never run, and the machine
fixture (conftest.py) answers for a core, so nothing real is started."""

import os

import pytest

from rewynd import launcher

BSP, BLRP = "OTEL_BSP_SCHEDULE_DELAY", "OTEL_BLRP_SCHEDULE_DELAY"


@pytest.fixture
def launch(monkeypatch, machine):
    """Runs rewynd-run with `env` as its whole environment and os.execvp recorded instead of run;
    returns the program it would exec and the environment the app would get."""

    def launch(env):
        calls = []
        monkeypatch.setattr(os, "environ", dict(env))
        monkeypatch.setattr(os, "execvp", lambda file, args: calls.append((file, dict(os.environ))))
        monkeypatch.setattr("sys.argv", ["rewynd-run", "uvicorn", "app:app"])
        launcher.main()
        assert len(calls) == 1
        return calls[0]

    return launch


@pytest.mark.parametrize(
    "user, want",
    [
        ({}, {BSP: "200", BLRP: "200"}),
        ({BSP: "5000"}, {BSP: "5000", BLRP: "200"}),
        ({BLRP: "1000"}, {BSP: "200", BLRP: "1000"}),
        ({BSP: "0", BLRP: "30000"}, {BSP: "0", BLRP: "30000"}),
    ],
    ids=["neither-set", "span-delay-set", "log-delay-set", "both-set"],
)
def test_both_delays_are_200_unless_the_user_set_them(launch, user, want):
    program, app_env = launch(user)

    assert program == "opentelemetry-instrument"
    assert {k: app_env.get(k) for k in (BSP, BLRP)} == want

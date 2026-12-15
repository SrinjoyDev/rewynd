"""The OpenTelemetry distro rewynd-run selects with OTEL_PYTHON_DISTRO=rewynd (TD-13): the standard
distro, plus query parameter capture for the database drivers whose instrumentation offers it, so
a query shows its bound values in rewynd with no application code (REQ-043). The core redacts them
at ingest. REWYND_CAPTURE_PARAMS=0 turns capture off, as it does for the Node shim.

opentelemetry-instrument loads every opentelemetry_instrumentor entry point through the selected
distro's load_instrumentor, which BaseDistro documents as the place a distro passes additional
arguments (opentelemetry-instrumentation distro.py)."""

import os

from opentelemetry.distro import OpenTelemetryDistro

# The entry point name in pyproject.toml, which rewynd-run puts in OTEL_PYTHON_DISTRO.
NAME = "rewynd"

# The opentelemetry_instrumentor entry points whose instrument() reads capture_parameters and then
# records db.statement.parameters, as read in their source at 0.66b1 (Python 3.10 and later) and
# 0.62b1 (what Python 3.9 resolves). mysql, pymysql, mysqlclient and sqlite3 do not read it, nor
# does aiopg; asyncpg takes it in its constructor, which load_instrumentor does not call with
# arguments. A driver joins only once its pinned instrumentation reads the keyword.
CAPTURES_PARAMETERS = frozenset({"psycopg2", "psycopg"})


class RewyndDistro(OpenTelemetryDistro):
    def load_instrumentor(self, entry_point, **kwargs):
        if entry_point.name in CAPTURES_PARAMETERS and _captures_parameters():
            kwargs.setdefault("capture_parameters", True)
        super().load_instrumentor(entry_point, **kwargs)


def _captures_parameters() -> bool:
    # Only when chosen by name, as rewynd-run chooses it outside production. With
    # OTEL_PYTHON_DISTRO unset, opentelemetry-instrument takes whichever distro it finds first, and
    # installing rewynd must not change what a plain opentelemetry-instrument run records.
    return (
        os.environ.get("OTEL_PYTHON_DISTRO") == NAME
        and os.environ.get("REWYND_CAPTURE_PARAMS") != "0"
    )

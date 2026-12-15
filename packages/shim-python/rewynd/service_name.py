"""The service name rewynd-run records an app under, so the apps on one machine can be told apart
(D-107). The first of: REWYND_SERVICE, OTEL_SERVICE_NAME, service.name in
OTEL_RESOURCE_ATTRIBUTES, the [project] name in the nearest pyproject.toml from the working
directory upward, the working directory's name, then "app". The Node shim
(packages/shim-node/src/service-name.mjs) follows the same order, with npm_package_name before
the project file. The launcher resolves it once, at startup."""

import os
import sys
from typing import Mapping, Optional
from urllib.parse import unquote

if sys.version_info >= (3, 11):
    import tomllib
else:
    import tomli as tomllib


def resolve(env: Mapping[str, str], cwd: str, *, path=os.path) -> str:
    """`cwd` is an absolute directory. `path` is the os.path module for its platform; tests pass
    ntpath to resolve a Windows directory on any OS."""
    return (
        _non_empty(env.get("REWYND_SERVICE"))
        or _non_empty(env.get("OTEL_SERVICE_NAME"))
        or _resource_service_name(env.get("OTEL_RESOURCE_ATTRIBUTES"))
        or _nearest_project_name(cwd, path)
        or _non_empty(path.basename(cwd))
        or "app"
    )


def _non_empty(value: object) -> Optional[str]:
    # An empty or blank value counts as unset, as OpenTelemetry treats empty variables.
    return value.strip() if isinstance(value, str) and value.strip() else None


def _resource_service_name(raw: Optional[str]) -> Optional[str]:
    # Read the way the OpenTelemetry Python SDK reads it (OTELResourceDetector): comma-separated
    # key=value pairs, split at the first "=", trimmed, the value percent-decoded, and a pair
    # without "=" skipped. So a user's setting means the same with and without rewynd.
    name = None
    for item in (raw or "").split(","):
        key, sep, value = item.partition("=")
        if sep and key.strip() == "service.name":
            name = unquote(value.strip())
    return _non_empty(name)


def _nearest_project_name(cwd: str, path) -> Optional[str]:
    # The [project] name in the nearest pyproject.toml that has one, from cwd up to the
    # filesystem root. A pyproject.toml that is missing, unreadable, malformed or nameless is
    # skipped.
    directory = cwd
    while True:
        name = _project_name(path.join(directory, "pyproject.toml"))
        if name:
            return name
        parent = path.dirname(directory)
        if parent == directory:
            return None
        directory = parent


def _project_name(file: str) -> Optional[str]:
    try:
        with open(file, "rb") as f:
            project = tomllib.load(f).get("project")
    except (OSError, ValueError):  # TOMLDecodeError and UnicodeDecodeError are ValueErrors
        return None
    return _non_empty(project.get("name")) if isinstance(project, dict) else None

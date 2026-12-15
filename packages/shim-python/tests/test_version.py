"""Tests for the one version source (D-116): rewynd.__version__ is whatever the installed
distribution's metadata says, which the release stamps from the tag, and the committed manifests
carry only the development placeholders, never a release number of their own."""

from __future__ import annotations

import importlib
import importlib.metadata
import json
from pathlib import Path

import pytest

import rewynd

PACKAGE = Path(__file__).resolve().parents[1]
PACKAGES = PACKAGE.parent


@pytest.fixture
def reimport(monkeypatch):
    # Re-run rewynd/__init__.py under the test's patches; afterwards undo them and run it again,
    # so later tests see the module as the interpreter first imported it.
    yield lambda: importlib.reload(rewynd)
    monkeypatch.undo()
    importlib.reload(rewynd)


def installed(path: Path, version: str) -> None:
    """Lay out a distribution's metadata as pip installs it, in a directory on sys.path."""
    dist_info = path / f"rewynd-{version}.dist-info"
    dist_info.mkdir()
    (dist_info / "METADATA").write_text(
        f"Metadata-Version: 2.1\nName: rewynd\nVersion: {version}\n", encoding="utf-8"
    )


def test_version_is_read_from_the_installed_metadata(monkeypatch, tmp_path, reimport):
    # The wheel the release builds for tag v9.9.9 carries Version: 9.9.9 in its METADATA.
    installed(tmp_path, "9.9.9")
    monkeypatch.syspath_prepend(str(tmp_path))

    assert importlib.metadata.version("rewynd") == "9.9.9"
    assert reimport().__version__ == "9.9.9"


def test_version_follows_the_metadata_of_any_release(monkeypatch, tmp_path, reimport):
    installed(tmp_path, "1.4.0rc1")
    monkeypatch.syspath_prepend(str(tmp_path))

    assert reimport().__version__ == "1.4.0rc1"


def test_version_without_installed_metadata_is_the_placeholder(monkeypatch, reimport):
    # A source checkout imported without being installed has no metadata to read.
    def not_installed(name):
        raise importlib.metadata.PackageNotFoundError(name)

    monkeypatch.setattr(importlib.metadata, "version", not_installed)

    assert reimport().__version__ == "0.0.0.dev0"


def test_pyproject_carries_the_python_placeholder():
    text = (PACKAGE / "pyproject.toml").read_text(encoding="utf-8")
    versions = [line for line in text.splitlines() if line.startswith("version = ")]

    # The release rewrites exactly this line from the tag (release.yml), so it must stay unique.
    assert versions == ['version = "0.0.0.dev0"']


@pytest.mark.parametrize("package", ["cli", "shim-node"])
def test_published_npm_manifests_carry_the_npm_placeholder(package):
    manifest = json.loads((PACKAGES / package / "package.json").read_text(encoding="utf-8"))

    assert manifest["version"] == "0.0.0-dev"

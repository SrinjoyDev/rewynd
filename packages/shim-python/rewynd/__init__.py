"""rewynd Python capture shim — see rewynd.launcher for the `rewynd-run` entry point."""

from importlib.metadata import PackageNotFoundError, version

try:
    # The release stamps the tag's version into the package metadata; it is the only source.
    __version__ = version("rewynd")
except PackageNotFoundError:  # imported from a source checkout that was never installed
    __version__ = "0.0.0.dev0"

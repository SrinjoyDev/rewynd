#!/usr/bin/env python3
"""Turn goreleaser's release archives into the platform wheels of the PyPI project `rewynd`.

Each platform wheel is the launcher-only `py3-none-any` wheel that `python -m build` made from
packages/shim-python, plus one goreleaser target's `rewynd` binary in
`rewynd-<version>.data/scripts/`, which pip, uv and pipx install onto PATH (the ruff and uv model,
team decision `python-platform-wheels`). Nothing runs at install or first run: the binary is in
the wheel. The binary is read from the release archive whose SHA-256 matches checksums.txt, so a
wheel carries exactly the bytes published on the GitHub Release.

Run after `goreleaser release` (archives and checksums.txt in dist/) and `python -m build`:

    python scripts/release/build-wheels.py --dist dist --wheels packages/shim-python/dist

Standard library only, on Python 3.9 or later, like the package itself.
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import io
import re
import stat
import sys
import tarfile
import time
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]

DateTime = tuple[int, int, int, int, int, int]  # a zip entry's modification time

# The wheel platform tags of each goreleaser target (.goreleaser.yaml, goos x goarch). The Linux
# binaries are built with CGO_ENABLED=0, so they are static and run on glibc and musl alike: one
# wheel carries both tags, as maturin's own wheels do. {macos} is the oldest macOS the core's Go
# release supports (GO_MIN_MACOS).
TARGETS = {
    ("linux", "amd64"): ("manylinux_2_17_x86_64", "musllinux_1_1_x86_64"),
    ("linux", "arm64"): ("manylinux_2_17_aarch64", "musllinux_1_1_aarch64"),
    ("darwin", "amd64"): ("macosx_{macos}_x86_64",),
    ("darwin", "arm64"): ("macosx_{macos}_arm64",),
    ("windows", "amd64"): ("win_amd64",),
    ("windows", "arm64"): ("win_arm64",),
}

# The oldest macOS each Go release supports, from its release notes (Ports, Darwin), keyed by the
# go directive in core/go.mod. Upgrading Go fails this build until its line is added here.
GO_MIN_MACOS = {
    "1.25": "12_0",  # https://go.dev/doc/go1.25#darwin "requires macOS 12 Monterey or later"
    "1.26": "12_0",  # https://go.dev/doc/go1.26#darwin "the last release that will run on macOS 12"
    "1.27": "13_0",  # https://go.dev/doc/go1.27#darwin "requires macOS 13 Ventura or later"
}

# goreleaser's archive name_template, "rewynd_{{ .Os }}_{{ .Arch }}" (.goreleaser.yaml).
ARCHIVE = re.compile(r"rewynd_(?P<goos>[a-z0-9]+)_(?P<goarch>[a-z0-9]+)\.(?:tar\.gz|zip)")
ANY_WHEEL = re.compile(r"rewynd-(?P<version>[^-]+)-py3-none-any\.whl")


class ReleaseError(Exception):
    """The release inputs cannot make a correct wheel set."""


def sha256(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def exe_name(goos: str) -> str:
    return "rewynd.exe" if goos == "windows" else "rewynd"


def read_checksums(path: Path) -> dict[str, str]:
    """checksums.txt as goreleaser writes it: one "<sha256>  <file name>" line per release file."""
    if not path.is_file():
        raise ReleaseError(f"{path} not found: run goreleaser release first")
    sums = {}
    for line in path.read_text(encoding="utf-8").splitlines():
        if line.strip():
            digest, name = line.split(maxsplit=1)
            sums[name.strip().lstrip("*")] = digest.lower()
    return sums


def archive_binary(name: str, data: bytes, exe: str) -> tuple[bytes, DateTime]:
    """The binary inside one release archive, with its modification time."""
    try:
        if name.endswith(".zip"):
            with zipfile.ZipFile(io.BytesIO(data)) as archive:
                info = archive.getinfo(exe)
                return archive.read(info), info.date_time
        with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as archive:
            member = archive.getmember(exe)
            file = archive.extractfile(member) if member.isfile() else None
            if file is None:
                raise KeyError(exe)
            t = time.gmtime(member.mtime)
            return file.read(), (t.tm_year, t.tm_mon, t.tm_mday, t.tm_hour, t.tm_min, t.tm_sec)
    except KeyError:
        raise ReleaseError(f"{name} holds no {exe}") from None
    except (zipfile.BadZipFile, tarfile.TarError) as err:
        raise ReleaseError(f"{name} is not a readable archive: {err}") from None


def release_binaries(dist: Path) -> dict[tuple[str, str], tuple[str, bytes, DateTime]]:
    """Each goreleaser target's binary as (archive name, bytes, modification time), read from its
    release archive once that archive's SHA-256 matches its line in checksums.txt."""
    binaries = {}
    for name, digest in sorted(read_checksums(dist / "checksums.txt").items()):
        match = ARCHIVE.fullmatch(name)
        if not match:
            continue
        target = (match["goos"], match["goarch"])
        if target not in TARGETS:
            raise ReleaseError(f"{name}: goreleaser target {'/'.join(target)} has no wheel tags")
        path = dist / name
        if not path.is_file():
            raise ReleaseError(f"{name} is listed in checksums.txt but missing from {dist}")
        data = path.read_bytes()
        if sha256(data) != digest:
            raise ReleaseError(
                f"{name}: SHA-256 {sha256(data)} does not match checksums.txt ({digest})"
            )
        binaries[target] = (name, *archive_binary(name, data, exe_name(target[0])))
    missing = sorted("/".join(target) for target in set(TARGETS) - set(binaries))
    if missing:
        raise ReleaseError(f"no release archive in checksums.txt for {', '.join(missing)}")
    return binaries


def min_macos(go_mod: Path) -> str:
    """The macOS wheel version tag ("12_0") for the Go release core/go.mod names."""
    match = re.search(r"^go (\d+)\.(\d+)", go_mod.read_text(encoding="utf-8"), re.MULTILINE)
    if not match:
        raise ReleaseError(f"{go_mod} has no go directive")
    go = f"{match[1]}.{match[2]}"
    if go not in GO_MIN_MACOS:
        raise ReleaseError(
            f"{go_mod} says go {go}: add the oldest macOS it supports, from "
            f"https://go.dev/doc/go{go}#darwin, to GO_MIN_MACOS in {Path(__file__).name}"
        )
    return GO_MIN_MACOS[go]


def platform_tags(target: tuple[str, str], macos: str) -> list[str]:
    return [tag.format(macos=macos) for tag in TARGETS[target]]


def find_any_wheel(wheels: Path) -> tuple[Path, str]:
    """The launcher-only wheel python -m build wrote, and its version."""
    found = []
    for path in sorted(wheels.glob("rewynd-*-py3-none-any.whl")):
        match = ANY_WHEEL.fullmatch(path.name)
        if match:
            found.append((path, match["version"]))
    if len(found) != 1:
        raise ReleaseError(
            f"expected one rewynd-<version>-py3-none-any.whl in {wheels}, found {len(found)}: "
            "run python -m build packages/shim-python first"
        )
    return found[0]


def record_line(name: str, data: bytes) -> str:
    digest = base64.urlsafe_b64encode(hashlib.sha256(data).digest()).rstrip(b"=").decode()
    return f"{name},sha256={digest},{len(data)}"


def wheel_metadata(original: bytes, tags: list[str]) -> bytes:
    """The WHEEL file of a platform wheel: the launcher wheel's, with its own tags."""
    keep = [
        line
        for line in original.decode("utf-8").splitlines()
        if line.strip() and not line.startswith(("Generator:", "Root-Is-Purelib:", "Tag:"))
    ]
    lines = [*keep, f"Generator: rewynd {Path(__file__).name}", "Root-Is-Purelib: false"]
    lines += [f"Tag: py3-none-{tag}" for tag in tags]
    return ("\n".join(lines) + "\n").encode("utf-8")


def entry(name: str, date_time: DateTime, mode: int) -> zipfile.ZipInfo:
    info = zipfile.ZipInfo(name, date_time=date_time)
    info.create_system = 3  # Unix, so installers read the mode bits below
    info.external_attr = (stat.S_IFREG | mode) << 16
    info.compress_type = zipfile.ZIP_DEFLATED
    return info


def platform_wheel(
    any_wheel: Path, version: str, tags: list[str], exe: str, binary: bytes, binary_time: DateTime
) -> Path:
    """Write the platform wheel for one target beside the launcher-only wheel, and return it."""
    dist_info = f"rewynd-{version}.dist-info"
    with zipfile.ZipFile(any_wheel) as source:
        members = [(info, source.read(info)) for info in source.infolist()]
    if any(".data/" in info.filename for info, _ in members):
        raise ReleaseError(f"{any_wheel.name} already has a .data directory")

    files = []
    for info, data in members:
        if info.filename == f"{dist_info}/RECORD":
            continue
        if info.filename == f"{dist_info}/WHEEL":
            data = wheel_metadata(data, tags)
        copy = entry(info.filename, info.date_time, (info.external_attr >> 16) & 0o777 or 0o644)
        files.append((copy, data))
    if f"{dist_info}/WHEEL" not in {info.filename for info, _ in files}:
        raise ReleaseError(f"{any_wheel.name} has no {dist_info}/WHEEL")
    # The binary goes before the .dist-info files, which a wheel keeps at its end.
    first_dist_info = next(
        i for i, (info, _) in enumerate(files) if info.filename.startswith(dist_info)
    )
    files.insert(
        first_dist_info, (entry(f"rewynd-{version}.data/scripts/{exe}", binary_time, 0o755), binary)
    )

    record = [record_line(info.filename, data) for info, data in files]
    record.append(f"{dist_info}/RECORD,,")
    wheel_time = next(info.date_time for info, _ in files if info.filename == f"{dist_info}/WHEEL")
    files.append(
        (entry(f"{dist_info}/RECORD", wheel_time, 0o644), ("\n".join(record) + "\n").encode())
    )

    path = any_wheel.with_name(f"rewynd-{version}-py3-none-{'.'.join(tags)}.whl")
    partial = path.with_name(path.name + ".partial")
    with zipfile.ZipFile(partial, "w") as wheel:
        for info, data in files:
            wheel.writestr(info, data, compress_type=zipfile.ZIP_DEFLATED, compresslevel=9)
    partial.replace(path)
    return path


def build(dist: Path, wheels: Path, go_mod: Path) -> list[Path]:
    any_wheel, version = find_any_wheel(wheels)
    macos = min_macos(go_mod)
    built = []
    for target, (archive, binary, binary_time) in sorted(release_binaries(dist).items()):
        tags = platform_tags(target, macos)
        path = platform_wheel(any_wheel, version, tags, exe_name(target[0]), binary, binary_time)
        print(f"{path.name}  {path.stat().st_size} bytes  {archive} sha256 {sha256(binary)}")
        built.append(path)
    return built


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Write one rewynd platform wheel per goreleaser target, beside the "
        "launcher-only wheel."
    )
    parser.add_argument(
        "--dist",
        type=Path,
        default=ROOT / "dist",
        help="goreleaser's dist directory: checksums.txt and the release archives",
    )
    parser.add_argument(
        "--wheels",
        type=Path,
        default=ROOT / "packages" / "shim-python" / "dist",
        help="where python -m build wrote the launcher-only wheel; the platform "
        "wheels are written beside it",
    )
    parser.add_argument(
        "--go-mod",
        type=Path,
        default=ROOT / "core" / "go.mod",
        help="the core's go.mod, whose Go release sets the macOS tag",
    )
    args = parser.parse_args(argv)
    try:
        build(args.dist, args.wheels, args.go_mod)
    except ReleaseError as err:
        print(f"build-wheels: {err}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())

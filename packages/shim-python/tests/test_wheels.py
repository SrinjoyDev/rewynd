"""Tests for the wheel set of `pip install rewynd` (scripts/release/build-wheels.py and
check-wheels.py): one platform wheel per goreleaser target carrying the binary of its
checksum-verified release archive in its .data/scripts directory, the launcher-only wheel and the
sdist, the 15 MB cap, no install hooks, and the wheel pip resolves for each tag.

The release archives hold small stand-ins with real ELF, Mach-O and PE headers, so nothing here
needs Go, goreleaser or the network. The release dry run proves the same on the real binaries."""

from __future__ import annotations

import base64
import csv
import hashlib
import importlib.util
import io
import json
import os
import platform
import struct
import subprocess
import sys
import tarfile
import zipfile
from pathlib import Path

import pytest

PACKAGE = Path(__file__).resolve().parents[1]
RELEASE_SCRIPTS = PACKAGE.parents[1] / "scripts" / "release"
BUILD = RELEASE_SCRIPTS / "build-wheels.py"
CHECK = RELEASE_SCRIPTS / "check-wheels.py"

VERSION = "1.2.3"
DIST_INFO = f"rewynd-{VERSION}.dist-info"
ANY = f"rewynd-{VERSION}-py3-none-any.whl"
SDIST = f"rewynd-{VERSION}.tar.gz"

# The wheel set of the interface contract, for a core on Go 1.25 (macOS 12 or later).
WHEELS = {
    ("linux", "amd64"): f"rewynd-{VERSION}-py3-none-manylinux_2_17_x86_64.musllinux_1_1_x86_64.whl",
    (
        "linux",
        "arm64",
    ): f"rewynd-{VERSION}-py3-none-manylinux_2_17_aarch64.musllinux_1_1_aarch64.whl",
    ("darwin", "amd64"): f"rewynd-{VERSION}-py3-none-macosx_12_0_x86_64.whl",
    ("darwin", "arm64"): f"rewynd-{VERSION}-py3-none-macosx_12_0_arm64.whl",
    ("windows", "amd64"): f"rewynd-{VERSION}-py3-none-win_amd64.whl",
    ("windows", "arm64"): f"rewynd-{VERSION}-py3-none-win_arm64.whl",
}
TAGS = {
    target: name[len(f"rewynd-{VERSION}-py3-none-") : -len(".whl")].split(".")
    for target, name in WHEELS.items()
}
ARCHIVE_TIME = 1_793_000_000  # a fixed commit time, as goreleaser's mod_timestamp sets


# --- stand-in release binaries --------------------------------------------------------------


def elf(machine: int, *, interpreter: bool = False) -> bytes:
    """A 64-bit little-endian ELF executable header; with a PT_INTERP when dynamically linked."""
    headers = [(3, 4, 0x1000)] if interpreter else []
    headers.append((1, 5, 0x1000))  # PT_LOAD
    elf_header = b"\x7fELF" + bytes([2, 1, 1]) + bytes(9)
    elf_header += struct.pack(
        "<HHIQQQIHHHHHH", 2, machine, 1, 0x401000, 64, 0, 0, 64, 56, len(headers), 64, 0, 0
    )
    program = b"".join(
        struct.pack("<IIQQQQQQ", p_type, flags, 0, 0, 0, 0, 0, align)
        for p_type, flags, align in headers
    )
    return elf_header + program


def macho(cpu: int, *, minos: tuple[int, int] = (12, 0)) -> bytes:
    """A 64-bit Mach-O executable header with an LC_BUILD_VERSION naming its minimum macOS."""
    version = minos[0] << 16 | minos[1] << 8
    return struct.pack("<IiiIIIII", 0xFEEDFACF, cpu, 3, 2, 1, 24, 0, 0) + struct.pack(
        "<IIIIII", 0x32, 24, 1, version, version, 0
    )


def pe(machine: int) -> bytes:
    """A PE executable header: MZ stub, PE signature, machine."""
    return (
        b"MZ"
        + bytes(0x3A)
        + struct.pack("<I", 0x40)
        + b"PE\0\0"
        + struct.pack("<H", machine)
        + bytes(18)
    )


def stand_in(goos: str, goarch: str) -> bytes:
    header = {
        ("linux", "amd64"): lambda: elf(0x3E),
        ("linux", "arm64"): lambda: elf(0xB7),
        ("darwin", "amd64"): lambda: macho(0x01000007),
        ("darwin", "arm64"): lambda: macho(0x0100000C),
        ("windows", "amd64"): lambda: pe(0x8664),
        ("windows", "arm64"): lambda: pe(0xAA64),
    }[(goos, goarch)]()
    return header + os.urandom(16_384)  # incompressible, so every wheel is over 16 KB


# --- a goreleaser dist and a python -m build output -----------------------------------------


def record(files: dict[str, bytes], dist_info: str = DIST_INFO) -> bytes:
    rows = []
    for name, data in files.items():
        digest = base64.urlsafe_b64encode(hashlib.sha256(data).digest()).rstrip(b"=").decode()
        rows.append(f"{name},sha256={digest},{len(data)}")
    return ("\n".join([*rows, f"{dist_info}/RECORD,,"]) + "\n").encode()


def write_wheel(path: Path, files: dict[str, bytes]) -> None:
    """A wheel holding files plus a RECORD of them, as setuptools writes it."""
    with zipfile.ZipFile(path, "w", zipfile.ZIP_DEFLATED) as wheel:
        for name, data in [*files.items(), (f"{DIST_INFO}/RECORD", record(files))]:
            info = zipfile.ZipInfo(name, date_time=(2026, 10, 28, 0, 0, 0))
            info.external_attr = 0o644 << 16
            wheel.writestr(info, data)


def wheel_files(path: Path) -> dict[str, bytes]:
    with zipfile.ZipFile(path) as wheel:
        return {
            name: wheel.read(name) for name in wheel.namelist() if name != f"{DIST_INFO}/RECORD"
        }


def launcher_wheel(wheels: Path) -> None:
    write_wheel(
        wheels / ANY,
        {
            "rewynd/__init__.py": (PACKAGE / "rewynd" / "__init__.py").read_bytes(),
            "rewynd/launcher.py": (PACKAGE / "rewynd" / "launcher.py").read_bytes(),
            f"{DIST_INFO}/METADATA": (
                f"Metadata-Version: 2.1\nName: rewynd\nVersion: {VERSION}\nRequires-Python: >=3.9\n"
            ).encode(),
            f"{DIST_INFO}/WHEEL": (
                b"Wheel-Version: 1.0\nGenerator: setuptools (80.9.0)\n"
                b"Root-Is-Purelib: true\nTag: py3-none-any\n\n"
            ),
            f"{DIST_INFO}/entry_points.txt": (
                b"[console_scripts]\nrewynd-run = rewynd.launcher:main\n"
            ),
            f"{DIST_INFO}/top_level.txt": b"rewynd\n",
        },
    )


def sdist(wheels: Path, extra: dict[str, bytes] | None = None) -> None:
    files = {
        "PKG-INFO": f"Metadata-Version: 2.1\nName: rewynd\nVersion: {VERSION}\n".encode(),
        "pyproject.toml": (PACKAGE / "pyproject.toml").read_bytes(),
        "README.md": (PACKAGE / "README.md").read_bytes(),
        "rewynd/__init__.py": (PACKAGE / "rewynd" / "__init__.py").read_bytes(),
        "rewynd/launcher.py": (PACKAGE / "rewynd" / "launcher.py").read_bytes(),
        **(extra or {}),
    }
    with tarfile.open(wheels / SDIST, "w:gz") as archive:
        for name, data in files.items():
            info = tarfile.TarInfo(f"rewynd-{VERSION}/{name}")
            info.size, info.mode = len(data), 0o644
            archive.addfile(info, io.BytesIO(data))


def release_archive(dist: Path, goos: str, goarch: str, binary: bytes) -> str:
    """goreleaser's archive for one target: the binary beside LICENSE and README.md."""
    exe = "rewynd.exe" if goos == "windows" else "rewynd"
    files = [
        ("LICENSE", b"MIT\n", 0o644),
        ("README.md", b"# rewynd\n", 0o644),
        (exe, binary, 0o755),
    ]
    if goos == "windows":
        name = f"rewynd_{goos}_{goarch}.zip"
        with zipfile.ZipFile(dist / name, "w", zipfile.ZIP_DEFLATED) as archive:
            for member, data, mode in files:
                info = zipfile.ZipInfo(member, date_time=(2026, 10, 27, 12, 0, 0))
                info.external_attr = mode << 16
                archive.writestr(info, data)
    else:
        name = f"rewynd_{goos}_{goarch}.tar.gz"
        with tarfile.open(dist / name, "w:gz") as archive:
            for member, data, mode in files:
                info = tarfile.TarInfo(member)
                info.size, info.mode, info.mtime = len(data), mode, ARCHIVE_TIME
                archive.addfile(info, io.BytesIO(data))
    return name


def write_checksums(dist: Path, names: list[str]) -> None:
    lines = [
        f"{hashlib.sha256((dist / name).read_bytes()).hexdigest()}  {name}"
        for name in sorted(names)
    ]
    (dist / "checksums.txt").write_text("\n".join(lines) + "\n")


class Release:
    """A goreleaser dist (archives and checksums.txt), a python -m build output and a go.mod."""

    def __init__(
        self, root: Path, binaries: dict[tuple[str, str], bytes] | None = None, go: str = "1.25.0"
    ):
        self.dist, self.wheels, self.go_mod = root / "dist", root / "python-dist", root / "go.mod"
        self.dist.mkdir()
        self.wheels.mkdir()
        self.go_mod.write_text(f"module github.com/SrinjoyDev/rewynd/core\n\ngo {go}\n")
        self.binaries = {target: stand_in(*target) for target in WHEELS}
        self.binaries.update(binaries or {})
        self.archives = {
            target: release_archive(self.dist, *target, data)
            for target, data in self.binaries.items()
        }
        write_checksums(self.dist, list(self.archives.values()))
        launcher_wheel(self.wheels)
        sdist(self.wheels)

    def build(self) -> subprocess.CompletedProcess:
        return script(BUILD, "--dist", self.dist, "--wheels", self.wheels, "--go-mod", self.go_mod)

    def check(self, *args: object) -> subprocess.CompletedProcess:
        return script(
            CHECK,
            "release",
            "--dist",
            self.dist,
            "--wheels",
            self.wheels,
            "--go-mod",
            self.go_mod,
            *args,
        )


def script(path: Path, *args: object) -> subprocess.CompletedProcess:
    return subprocess.run(
        [sys.executable, str(path), *map(str, args)], capture_output=True, text=True
    )


@pytest.fixture
def release(tmp_path):
    return Release(tmp_path)


@pytest.fixture
def built(release):
    result = release.build()
    assert result.returncode == 0, result.stderr
    return release


def load(path: Path):
    """A release script as a module (its file name has a hyphen, so it cannot be imported)."""
    spec = importlib.util.spec_from_file_location(path.stem.replace("-", "_"), path)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def pip_resolves(wheels: Path, tmp_path: Path, *platform_args: str) -> str:
    """The file pip install --only-binary=:all: [--platform <tag>] resolves from the wheel set."""
    report = tmp_path / "report.json"
    result = subprocess.run(
        [
            sys.executable,
            "-m",
            "pip",
            "install",
            "--isolated",
            "--disable-pip-version-check",
            "--no-cache-dir",
            "--quiet",
            "--dry-run",
            "--ignore-installed",
            "--report",
            str(report),
            "--target",
            str(tmp_path / "target"),
            "--no-deps",
            "--no-index",
            "--find-links",
            str(wheels),
            "--only-binary=:all:",
            *platform_args,
            f"rewynd=={VERSION}",
        ],
        capture_output=True,
        text=True,
    )
    assert result.returncode == 0, result.stderr
    return json.loads(report.read_text())["install"][0]["download_info"]["url"].rsplit("/", 1)[-1]


# --- build-wheels.py ------------------------------------------------------------------------


def test_builds_one_platform_wheel_per_goreleaser_target_named_as_the_contract(release):
    result = release.build()

    assert result.returncode == 0, result.stderr
    assert sorted(p.name for p in release.wheels.iterdir()) == sorted(
        [*WHEELS.values(), ANY, SDIST]
    )
    for target, name in WHEELS.items():
        assert name in result.stdout and release.archives[target] in result.stdout


@pytest.mark.parametrize("target", list(WHEELS), ids="/".join)
def test_each_platform_wheel_carries_its_targets_release_binary_in_data_scripts(built, target):
    exe = "rewynd.exe" if target[0] == "windows" else "rewynd"
    launcher = wheel_files(built.wheels / ANY)

    with zipfile.ZipFile(built.wheels / WHEELS[target]) as wheel:
        binary = wheel.getinfo(f"rewynd-{VERSION}.data/scripts/{exe}")
        assert wheel.read(binary) == built.binaries[target]
        assert binary.external_attr >> 16 & 0o777 == 0o755
        files = {name: wheel.read(name) for name in wheel.namelist()}

    wheel_file = files.pop(f"{DIST_INFO}/WHEEL").decode().splitlines()
    assert [line for line in wheel_file if line.startswith("Tag:")] == [
        f"Tag: py3-none-{tag}" for tag in TAGS[target]
    ]
    assert "Root-Is-Purelib: false" in wheel_file
    # Everything else is the launcher wheel's, unchanged, and RECORD lists every file's hash.
    assert {
        name: data
        for name, data in files.items()
        if not name.startswith((f"{DIST_INFO}/RECORD", "rewynd-1.2.3.data/"))
    } == {name: data for name, data in launcher.items() if name != f"{DIST_INFO}/WHEEL"}
    rows = list(csv.reader(io.StringIO(files.pop(f"{DIST_INFO}/RECORD").decode())))
    with zipfile.ZipFile(built.wheels / WHEELS[target]) as wheel:
        assert record(
            {name: wheel.read(name) for name, *_ in rows if name != f"{DIST_INFO}/RECORD"}
        ).decode().splitlines() == [",".join(row) for row in rows]
        assert sorted(name for name, *_ in rows) == sorted(wheel.namelist())


@pytest.mark.parametrize("target", list(WHEELS), ids="/".join)
def test_pip_installs_the_binary_as_rewynd_beside_rewynd_run(built, tmp_path, target):
    exe = "rewynd.exe" if target[0] == "windows" else "rewynd"
    result = subprocess.run(
        [
            sys.executable,
            "-m",
            "pip",
            "install",
            "--isolated",
            "--disable-pip-version-check",
            "--no-cache-dir",
            "--quiet",
            "--target",
            str(tmp_path / "env"),
            "--no-deps",
            "--no-index",
            "--find-links",
            str(built.wheels),
            "--only-binary=:all:",
            "--platform",
            TAGS[target][0],
            f"rewynd=={VERSION}",
        ],
        capture_output=True,
        text=True,
    )

    assert result.returncode == 0, result.stderr
    installed = tmp_path / "env" / "bin" / exe
    assert installed.read_bytes() == built.binaries[target]
    assert os.access(installed, os.X_OK)
    assert (tmp_path / "env" / "bin" / "rewynd-run").is_file()


def test_the_launcher_only_wheel_and_the_sdist_are_left_as_built(release):
    before = {name: (release.wheels / name).read_bytes() for name in (ANY, SDIST)}

    assert release.build().returncode == 0

    assert {name: (release.wheels / name).read_bytes() for name in (ANY, SDIST)} == before


def test_the_build_is_reproducible(built):
    first = {name: (built.wheels / name).read_bytes() for name in WHEELS.values()}

    assert built.build().returncode == 0

    assert {name: (built.wheels / name).read_bytes() for name in WHEELS.values()} == first


def test_refuses_an_archive_whose_sha256_differs_from_checksums_txt(release):
    archive = release.dist / release.archives[("linux", "amd64")]
    archive.write_bytes(archive.read_bytes() + b"\0")

    result = release.build()

    assert result.returncode == 1
    assert (
        "rewynd_linux_amd64.tar.gz: SHA-256" in result.stderr
        and "does not match checksums.txt" in result.stderr
    )
    assert sorted(p.name for p in release.wheels.iterdir()) == [ANY, SDIST]


def test_refuses_a_goreleaser_target_that_has_no_wheel_tags(release):
    extra = release_archive(release.dist, "linux", "386", elf(0x03))
    write_checksums(release.dist, [*release.archives.values(), extra])

    result = release.build()

    assert result.returncode == 1
    assert "goreleaser target linux/386 has no wheel tags" in result.stderr


def test_refuses_a_release_that_lacks_a_target(release):
    write_checksums(
        release.dist,
        [name for target, name in release.archives.items() if target != ("windows", "arm64")],
    )

    result = release.build()

    assert result.returncode == 1
    assert "no release archive in checksums.txt for windows/arm64" in result.stderr


@pytest.mark.parametrize("go, macos", [("1.25.0", "12_0"), ("1.26.4", "12_0"), ("1.27.0", "13_0")])
def test_macos_wheels_are_tagged_with_the_oldest_macos_of_the_cores_go_release(tmp_path, go, macos):
    release = Release(tmp_path, go=go)

    assert release.build().returncode == 0

    names = {p.name for p in release.wheels.iterdir()}
    assert f"rewynd-{VERSION}-py3-none-macosx_{macos}_x86_64.whl" in names
    assert f"rewynd-{VERSION}-py3-none-macosx_{macos}_arm64.whl" in names


def test_refuses_a_go_release_whose_oldest_macos_is_not_known(tmp_path):
    result = Release(tmp_path, go="1.99.0").build()

    assert result.returncode == 1
    assert "go 1.99" in result.stderr and "https://go.dev/doc/go1.99#darwin" in result.stderr


# --- check-wheels.py release ----------------------------------------------------------------


def test_check_passes_and_prints_every_files_size_and_each_binarys_sha256(built):
    result = built.check()

    assert result.returncode == 0, result.stdout
    for path in built.wheels.iterdir():
        assert f"{path.name:<72} {path.stat().st_size:>9}" in result.stdout
    for target, binary in built.binaries.items():
        archive_sha = hashlib.sha256((built.dist / built.archives[target]).read_bytes()).hexdigest()
        assert (
            f"binary sha256 {hashlib.sha256(binary).hexdigest()} == its release binary, from "
            f"{built.archives[target]} (sha256 {archive_sha}, as in checksums.txt)"
        ) in result.stdout
    assert result.stdout.rstrip().endswith("ok")


def test_the_size_cap_is_15_mb():
    assert load(CHECK).MAX_WHEEL_BYTES == 15_000_000


def test_check_fails_every_wheel_over_the_size_cap(built):
    cap = (built.wheels / ANY).stat().st_size + 1

    result = built.check("--max-bytes", cap)

    assert result.returncode == 1
    for name in WHEELS.values():
        assert (
            f"FAIL {name}: {(built.wheels / name).stat().st_size} bytes is over the {cap}-byte cap"
            in result.stdout
        )
    assert f"FAIL {ANY}" not in result.stdout


def test_check_fails_a_wheel_whose_binary_is_not_the_release_binary(built):
    load(BUILD).platform_wheel(
        built.wheels / ANY,
        VERSION,
        TAGS[("linux", "amd64")],
        "rewynd",
        elf(0x3E) + b"other",
        (2026, 10, 27, 12, 0, 0),
    )

    result = built.check()

    assert result.returncode == 1
    name = WHEELS[("linux", "amd64")]
    assert (
        f"FAIL {name}: its binary differs from the one in rewynd_linux_amd64.tar.gz"
        in result.stdout
    )


@pytest.mark.parametrize(
    "extra, reason",
    [
        (
            "rewynd-1.2.3.data/purelib/rewynd_hook.pth",
            "a .pth file runs code at every interpreter start",
        ),
        ("rewynd_hook.pth", "a .pth file runs code at every interpreter start"),
        ("sitecustomize.py", "not part of the rewynd package"),
    ],
)
def test_check_fails_a_wheel_that_could_run_code_at_install_or_start_up(built, extra, reason):
    path = built.wheels / WHEELS[("linux", "amd64")]
    files = wheel_files(path)
    files[extra] = b"import urllib.request\n"
    write_wheel(path, files)

    result = built.check()

    assert result.returncode == 1
    assert f"FAIL {path.name}: {extra}: {reason}" in result.stdout


@pytest.mark.parametrize(
    "target, binary, reason",
    [
        (
            ("linux", "amd64"),
            elf(0x3E, interpreter=True),
            "dynamically linked (has a program interpreter), so not manylinux and musllinux",
        ),
        (("linux", "arm64"), elf(0x3E), "ELF machine 0x3e, not arm64"),
        (
            ("darwin", "arm64"),
            macho(0x0100000C, minos=(13, 0)),
            "needs macOS 13.0 but is tagged macOS 12.0",
        ),
        (("darwin", "amd64"), pe(0x8664), "not a 64-bit Mach-O executable"),
        (("windows", "arm64"), pe(0x8664), "PE machine 0x8664, not arm64"),
    ],
    ids=["dynamic-linux", "wrong-arch-elf", "newer-macos", "not-mach-o", "wrong-arch-pe"],
)
def test_check_fails_a_binary_that_would_not_run_where_its_tags_say(
    tmp_path, target, binary, reason
):
    release = Release(tmp_path, binaries={target: binary + os.urandom(64)})
    assert release.build().returncode == 0

    result = release.check()

    assert result.returncode == 1
    assert f"FAIL {WHEELS[target]}: {reason}" in result.stdout


def test_check_fails_a_missing_wheel_and_a_stray_file(built):
    (built.wheels / WHEELS[("windows", "arm64")]).unlink()
    stray = built.wheels / "rewynd-1.2.2-py3-none-win_arm64.whl"
    stray.write_bytes(b"")

    result = built.check()

    assert result.returncode == 1
    assert f"FAIL {WHEELS[('windows', 'arm64')]}: missing" in result.stdout
    assert f"FAIL {stray.name}: not part of the rewynd {VERSION} wheel set" in result.stdout


def test_check_fails_an_sdist_that_carries_build_code(built):
    sdist(built.wheels, {"setup.py": b"import urllib.request\n"})

    result = built.check()

    assert result.returncode == 1
    assert (
        f"FAIL {SDIST}: rewynd-{VERSION}/setup.py: build code beyond the setuptools backend"
        in result.stdout
    )


# --- which wheel pip resolves ---------------------------------------------------------------


@pytest.mark.parametrize(
    "tag, target",
    [(tag, target) for target, tags in TAGS.items() for tag in tags],
    ids=[tag for tags in TAGS.values() for tag in tags],
)
def test_pip_resolves_the_platform_wheel_for_each_tag(built, tmp_path, tag, target):
    assert pip_resolves(built.wheels, tmp_path, "--platform", tag) == WHEELS[target]


@pytest.mark.parametrize(
    "tag",
    [
        "linux_i686",
        "manylinux_2_17_i686",
        "manylinux_2_17_ppc64le",
        "musllinux_1_1_armv7l",
        "macosx_11_0_x86_64",
        "macosx_11_0_arm64",
        "win32",
    ],
)
def test_pip_resolves_the_launcher_only_wheel_elsewhere(built, tmp_path, tag):
    assert pip_resolves(built.wheels, tmp_path, "--platform", tag) == ANY


@pytest.mark.parametrize(
    "tag, target",
    [("macosx_14_0_arm64", ("darwin", "arm64")), ("macosx_15_0_x86_64", ("darwin", "amd64"))],
)
def test_pip_on_a_newer_macos_resolves_the_platform_wheel(built, tmp_path, tag, target):
    assert pip_resolves(built.wheels, tmp_path, "--platform", tag) == WHEELS[target]


def test_pip_on_this_machine_resolves_its_platform_wheel(built, tmp_path):
    goarch = {"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(
        platform.machine().lower(), ""
    )
    goos = {"linux": "linux", "darwin": "darwin", "win32": "windows"}.get(sys.platform, "")
    if (goos, goarch) not in WHEELS:
        pytest.skip(f"no rewynd wheel targets {sys.platform}/{platform.machine()}")

    assert pip_resolves(built.wheels, tmp_path) == WHEELS[(goos, goarch)]

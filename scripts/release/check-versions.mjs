#!/usr/bin/env node
// Check, before anything is published, that every release artifact reports the one version the
// tag names (D-116): each binary goreleaser built and each binary inside an npm platform package or
// a platform wheel, every published package.json with the @rewynd versions it pins, every wheel's
// and the sdist's metadata, and rewynd.__version__ imported in a fresh virtual environment.
// A binary built for this machine is run; the others are read with `go version -m`.
// Usage: node scripts/release/check-versions.mjs --expect X.Y.Z --dist dist --npm packages \
//          --wheels packages/shim-python/dist
// Exits 1 listing every artifact that reports another version or is missing.

import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { parseArgs } from "node:util";

const USAGE =
  "usage: check-versions.mjs --expect X.Y.Z --dist <goreleaser dist> --npm <packages dir> " +
  "--wheels <wheel dir>";
const SEMVER = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$/;
const WINDOWS = process.platform === "win32";
const PYTHON = WINDOWS ? "python" : "python3";
const HOST = {
  goos: { linux: "linux", darwin: "darwin", win32: "windows" }[process.platform],
  goarch: { x64: "amd64", arm64: "arm64" }[process.arch],
};

// Python's own zipfile and tarfile read each wheel's METADATA and the sdist's PKG-INFO, and write
// out the binary each platform wheel carries in .data/scripts, so that binary is checked too.
const READ_PYTHON_ARTIFACTS = String.raw`
import json, sys, tarfile, zipfile
from email.parser import HeaderParser
from pathlib import Path


def versions(text):
    return HeaderParser().parsestr(text).get_all("Version", [])


wheels, out = Path(sys.argv[1]), Path(sys.argv[2])
found = []
for path in sorted(wheels.iterdir()):
    if path.name.endswith(".whl"):
        meta, binaries = [], []
        with zipfile.ZipFile(path) as whl:
            for name in whl.namelist():
                parts = name.split("/")
                if len(parts) == 2 and parts[0].endswith(".dist-info") and parts[1] == "METADATA":
                    meta += versions(whl.read(name).decode())
                elif len(parts) == 3 and parts[0].endswith(".data") and parts[1] == "scripts":
                    if parts[2] in ("rewynd", "rewynd.exe"):
                        target = out / path.name / parts[2]
                        target.parent.mkdir(parents=True)
                        target.write_bytes(whl.read(name))
                        target.chmod(0o755)
                        binaries.append(str(target))
        found.append({"file": path.name, "kind": "wheel", "versions": meta, "binaries": binaries})
    elif path.name.endswith(".tar.gz"):
        meta = []
        with tarfile.open(path) as sdist:
            for member in sdist.getmembers():
                parts = member.name.split("/")
                if member.isfile() and len(parts) == 2 and parts[1] == "PKG-INFO":
                    meta += versions(sdist.extractfile(member).read().decode())
        found.append({"file": path.name, "kind": "sdist", "versions": meta, "binaries": []})
print(json.dumps(found))
`;

let args;
try {
  args = parseArgs({
    options: {
      expect: { type: "string" },
      dist: { type: "string" },
      npm: { type: "string" },
      wheels: { type: "string" },
    },
  }).values;
} catch (err) {
  fail(err.message);
}
if (!args.expect || !args.dist || !args.npm || !args.wheels) fail("missing an argument");

const expected = args.expect.replace(/^v/, "");
if (!SEMVER.test(expected)) fail(`--expect ${args.expect} is not a version X.Y.Z[-pre-release]`);
// PEP 440 spells a pre-release its own way (1.4.0-rc.1 is 1.4.0rc1), and setuptools writes that
// normalised form into the wheels, so the Python artifacts are held to it.
const expectedPython = pep440(expected);
if (!expectedPython) fail(`--expect ${expected} has no PEP 440 form, so no wheel can carry it`);

const results = [];
const problems = [];
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "rewynd-versions-"));
try {
  checkDist(path.resolve(args.dist));
  checkNpm(path.resolve(args.npm));
  checkWheels(path.resolve(args.wheels));
} finally {
  fs.rmSync(tmp, { recursive: true, force: true });
}

for (const r of results) {
  const how = r.how ? ` (${r.how})` : "";
  console.log(`${r.ok ? "ok      " : "MISMATCH"}  ${r.reported.padEnd(12)}  ${r.what}${how}`);
}
const mismatches = results.filter((r) => !r.ok);
if (mismatches.length || problems.length) {
  console.error(`\nnot every artifact reports ${expected}, so nothing may be published:`);
  for (const r of mismatches) console.error(`  ${r.what}: ${r.reported}, want ${r.want}`);
  for (const p of problems) console.error(`  ${p}`);
  process.exit(1);
}
console.log(`\nevery artifact reports ${expected} (${results.length} checks)`);

function fail(message) {
  console.error(`check-versions: ${message}\n${USAGE}`);
  process.exit(2);
}

function report(what, reported, want, how) {
  results.push({ what, reported, want, how, ok: reported === want });
}

function pep440(version) {
  const m = /^(\d+\.\d+\.\d+)(?:-(alpha|a|beta|b|rc|c|pre|preview)[.-]?(\d*))?$/i.exec(version);
  if (!m) return null;
  if (!m[2]) return m[1];
  const kind = { alpha: "a", a: "a", beta: "b", b: "b" }[m[2].toLowerCase()] ?? "rc";
  return `${m[1]}${kind}${Number(m[3] || 0)}`;
}

function run(command, argv, timeout = 120_000) {
  const res = spawnSync(command, argv, { encoding: "utf8", timeout });
  if (res.error) return { ok: false, out: "", err: res.error.message };
  return { ok: res.status === 0, out: res.stdout.trim(), err: res.stderr.trim() };
}

function relative(file) {
  return path.relative(process.cwd(), file);
}

// The version `rewynd version` prints, as a "rewynd <version>" line.
function printedVersion(file) {
  const res = run(file, ["version"], 30_000);
  const printed = /^rewynd (\S+)$/.exec(res.out);
  return printed ? printed[1] : `printed ${JSON.stringify(res.out || res.err)}`;
}

// The version a rewynd binary reports: what `rewynd version` prints when it runs on this machine,
// otherwise the -X main.version value goreleaser stamped, as its build information records it.
function checkBinary(file, label = relative(file)) {
  const what = `binary ${label}`;
  const info = run("go", ["version", "-m", file]);
  if (!info.ok) {
    problems.push(`${what}: go version -m failed: ${info.err || info.out}`);
    return;
  }
  const settings = {};
  for (const line of info.out.split("\n")) {
    const [, kind, setting] = line.split("\t");
    if (kind !== "build" || !setting) continue;
    const at = setting.indexOf("=");
    settings[setting.slice(0, at)] = setting.slice(at + 1);
  }
  const target = `${settings.GOOS}/${settings.GOARCH}`;
  if (settings.GOOS === HOST.goos && settings.GOARCH === HOST.goarch) {
    report(what, printedVersion(file), expected, `ran rewynd version, ${target}`);
    return;
  }
  let ldflags = settings["-ldflags"] ?? "";
  try {
    if (ldflags.startsWith('"')) ldflags = JSON.parse(ldflags); // quoted when it holds spaces
  } catch {
    // keep it as printed; the stamp below is still found in it
  }
  const stamp = [...ldflags.matchAll(/(?:^|\s)-X(?:=|\s+)main\.version=(\S+)/g)].at(-1);
  report(what, stamp ? stamp[1] : "no -X main.version", expected, `go version -m, ${target}`);
}

function checkDist(dist) {
  const manifest = path.join(dist, "artifacts.json");
  if (!fs.existsSync(manifest)) {
    problems.push(`${relative(manifest)} is missing: run goreleaser first`);
    return;
  }
  // goreleaser records each path relative to the directory it ran in, the parent of its dist.
  const all = JSON.parse(fs.readFileSync(manifest, "utf8"));
  const binaries = all.filter((a) => a.type === "Binary");
  if (!binaries.length) problems.push(`${relative(manifest)} lists no binaries`);
  for (const a of binaries) checkBinary(path.resolve(path.dirname(dist), a.path));
}

function* packageJsons(dir) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, entry.name);
    if (entry.isDirectory() && entry.name !== "node_modules") yield* packageJsons(p);
    else if (entry.isFile() && entry.name === "package.json") yield p;
  }
}

function checkNpm(dir) {
  if (!fs.existsSync(dir)) {
    problems.push(`${relative(dir)} is missing: run build-npm.mjs first`);
    return;
  }
  const published = new Map();
  for (const file of packageJsons(dir)) {
    const pkg = JSON.parse(fs.readFileSync(file, "utf8"));
    if (pkg.private) continue; // never published: examples and test fixtures
    const what = `npm ${relative(file)}`;
    published.set(pkg.name, pkg);
    report(`${what} version`, pkg.version ?? "no version", expected);
    for (const field of ["dependencies", "optionalDependencies", "peerDependencies"]) {
      for (const [name, spec] of Object.entries(pkg[field] ?? {})) {
        if (name.startsWith("@rewynd/")) report(`${what} ${field} ${name}`, spec, expected);
      }
    }
    for (const exe of ["rewynd", "rewynd.exe"]) {
      const bin = path.join(path.dirname(file), "bin", exe);
      if (fs.existsSync(bin)) checkBinary(bin);
    }
  }
  for (const name of ["@rewynd/cli", "@rewynd/shim"]) {
    if (!published.has(name)) problems.push(`no npm package ${name} under ${relative(dir)}`);
  }
  for (const name of Object.keys(published.get("@rewynd/cli")?.optionalDependencies ?? {})) {
    if (!published.has(name)) {
      problems.push(`@rewynd/cli installs ${name}, which is not under ${relative(dir)}`);
    }
  }
}

function checkWheels(dir) {
  if (!fs.existsSync(dir)) {
    problems.push(`${relative(dir)} is missing: build the wheels first`);
    return;
  }
  const read = run(PYTHON, ["-I", "-c", READ_PYTHON_ARTIFACTS, dir, tmp]);
  if (!read.ok) {
    problems.push(`reading the Python artifacts in ${relative(dir)} failed: ${read.err}`);
    return;
  }
  const artifacts = JSON.parse(read.out);
  if (!artifacts.some((a) => a.kind === "sdist")) problems.push(`no sdist in ${relative(dir)}`);
  for (const a of artifacts) {
    const what = `${a.kind} ${relative(path.join(dir, a.file))}`;
    const named =
      a.kind === "wheel" ? a.file.split("-")[1] : a.file.slice("rewynd-".length, -".tar.gz".length);
    report(`${what} file name`, named, expectedPython);
    if (a.versions.length !== 1) {
      problems.push(`${what}: ${a.versions.length} Version fields in its metadata, want 1`);
    }
    for (const v of a.versions) report(`${what} metadata`, v, expectedPython);
    for (const bin of a.binaries) checkBinary(bin, `${path.basename(bin)} in ${a.file}`);
  }
  const any = artifacts.find((a) => a.file.endsWith("-py3-none-any.whl"));
  if (any) checkImport(dir, path.join(dir, any.file));
  else problems.push(`no launcher-only py3-none-any wheel in ${relative(dir)}`);
}

// rewynd.__version__ in a fresh virtual environment: from the launcher-only wheel, then from the
// wheel pip itself picks for this machine, whose rewynd command must print the version as well.
function checkImport(dir, anyWheel) {
  const venv = path.join(tmp, "venv");
  const created = run(PYTHON, ["-m", "venv", venv]);
  if (!created.ok) {
    problems.push(`python -m venv failed: ${created.err || created.out}`);
    return;
  }
  const scripts = path.join(venv, WINDOWS ? "Scripts" : "bin");
  const python = path.join(scripts, WINDOWS ? "python.exe" : "python");
  const install = (...what) =>
    run(python, [
      ...["-I", "-m", "pip", "--isolated", "--disable-pip-version-check", "install", "--quiet"],
      ...["--no-cache-dir", "--no-deps", "--no-index", ...what],
    ]);
  const imported = (how) => {
    const res = run(python, ["-I", "-c", "import rewynd; print(rewynd.__version__)"]);
    const reported = res.ok ? res.out : `import failed: ${res.err.split("\n").at(-1)}`;
    report(`import rewynd; rewynd.__version__, ${how}`, reported, expectedPython);
  };

  let res = install(anyWheel);
  if (!res.ok) {
    problems.push(`pip install ${relative(anyWheel)} failed: ${res.err || res.out}`);
    return;
  }
  imported(`installed from ${path.basename(anyWheel)}`);

  const spec = `rewynd==${expectedPython}`;
  res = install("--force-reinstall", "--only-binary=:all:", "--find-links", dir, spec);
  if (!res.ok) {
    problems.push(`pip install ${spec} from ${relative(dir)} failed: ${res.err || res.out}`);
    return;
  }
  const tags = run(python, [
    "-I",
    "-c",
    "import importlib.metadata as m; " +
      "print(' '.join(l[5:] for l in m.distribution('rewynd').read_text('WHEEL').splitlines() " +
      "if l.startswith('Tag: ')))",
  ]).out;
  imported(`installed from the wheel pip picks here, ${tags || "tags unknown"}`);
  const exe = path.join(scripts, WINDOWS ? "rewynd.exe" : "rewynd");
  if (fs.existsSync(exe)) {
    report("rewynd version of the installed wheel's rewynd command", printedVersion(exe), expected);
  }
}

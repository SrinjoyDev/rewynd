#!/usr/bin/env python3
"""List every change to the CLI and MCP golden testdata between two commits and check that each
one only adds something (release check, REWYND-056 AC-4).

    python3 scripts/release-check/goldens.py <base> [<head>]

<base> is REWYND-004's merge commit, which pinned the JSON contract; <head> defaults to HEAD. It
prints `git diff --stat` and the full diff of core/internal/cli/testdata/golden and
core/internal/mcp/testdata/golden, then one line per change:
- a removed golden file, a removed key, or a value whose JSON type changed is a break;
- a new golden file is additive when it pins a new output: for cli/<command>.json, <command> had
  no --json flag in <base>'s cli/flags.json;
- a new key is additive;
- a changed string is additive only when the new text keeps the old text whole, as a prefix
  (text added after it); any other changed value is a break.
Exit code 0 when every change is additive. Standard library only, Python 3.10+, git on PATH.
"""

from __future__ import annotations

import json
import subprocess
import sys
from typing import Any

DIRS = ("core/internal/cli/testdata/golden", "core/internal/mcp/testdata/golden")


def git(*args: str) -> str:
    return subprocess.run(["git", *args], check=True, capture_output=True, text=True).stdout


def files(rev: str) -> set[str]:
    return set(git("ls-tree", "-r", "--name-only", rev, "--", *DIRS).split())


def load(rev: str, path: str) -> Any:
    return json.loads(git("show", f"{rev}:{path}"))


def kind(v: Any) -> str:
    return {dict: "object", list: "array", str: "string", bool: "boolean", type(None): "null"}.get(
        type(v), "number" if isinstance(v, (int, float)) else type(v).__name__)


def compare(old: Any, new: Any, path: str, out: list[tuple[bool, str]]) -> None:
    """Append (additive, description) for every difference between old and new under path."""
    where = path or "(root)"
    if kind(old) != kind(new):
        out.append((False, f"{where}: type changed from {kind(old)} to {kind(new)}"))
    elif isinstance(old, dict):
        for k in old:
            if k not in new:
                out.append((False, f"{path}.{k}".lstrip(".") + ": key removed"))
            else:
                compare(old[k], new[k], f"{path}.{k}".lstrip("."), out)
        for k in new:
            if k not in old:
                out.append((True, f"{path}.{k}".lstrip(".") + f": key added ({kind(new[k])})"))
    elif isinstance(old, list):
        if len(old) != len(new):
            out.append((False, f"{where}: array length changed from {len(old)} to {len(new)}"))
        for i, (o, n) in enumerate(zip(old, new)):
            compare(o, n, f"{path}[{i}]", out)
    elif old != new:
        if isinstance(old, str) and new.startswith(old):
            out.append((True, f"{where}: text added after the old value, which stays whole: "
                              f"{json.dumps(old)} -> {json.dumps(new)}"))
        else:
            out.append((False, f"{where}: value changed: {json.dumps(old)} -> {json.dumps(new)}"))


def main(argv: list[str]) -> int:
    if not 1 <= len(argv) <= 2:
        print(__doc__, file=sys.stderr)
        return 2
    base, head = git("rev-parse", argv[0]).strip(), git("rev-parse", argv[1] if len(argv) > 1 else "HEAD").strip()
    print(f"# goldens from {base} to {head}")
    print("$ git diff --stat " + f"{base[:7]} {head[:7]} -- " + " ".join(DIRS))
    print(git("diff", "--stat", base, head, "--", *DIRS).rstrip())
    print("$ git diff " + f"{base[:7]} {head[:7]} -- " + " ".join(DIRS))
    print(git("diff", base, head, "--", *DIRS).rstrip())

    before, after = files(base), files(head)
    changes: list[tuple[str, bool, str]] = []
    for path in sorted(before - after):
        changes.append((path, False, "golden file removed"))
    for path in sorted(after - before):
        name = path.rsplit("/", 1)[1].removesuffix(".json")
        if path.startswith(DIRS[0] + "/") and "." not in name:
            flags = load(base, f"{DIRS[0]}/flags.json")
            new_output = name in flags and "json" not in flags[name]
            changes.append((path, new_output, f"new golden file: `rewynd {name} --json`, an output "
                            + ("that did not exist at the base (no --json flag on " + name + " there)"
                               if new_output else "that already existed at the base")))
        else:
            changes.append((path, False, "new golden file of an output that is not known to be new"))
    for path in sorted(before & after):
        found: list[tuple[bool, str]] = []
        compare(load(base, path), load(head, path), "", found)
        changes += [(path, ok, text) for ok, text in found]

    print(f"\n# {len(changes)} change(s)")
    print("TAP version 13")
    print(f"1..{max(len(changes), 1)}")
    if not changes:
        print("ok 1 - no golden file changed")
    for i, (path, ok, text) in enumerate(changes, 1):
        print(f"{'ok' if ok else 'not ok'} {i} - {path}: {'additive' if ok else 'BREAKS the contract'}: {text}")
    return 0 if all(ok for _, ok, _ in changes) else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

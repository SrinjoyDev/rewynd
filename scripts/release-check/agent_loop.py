#!/usr/bin/env python3
"""Drive the agent loop through the CLI and a live `rewynd mcp` session on a two-service
recording, and check each answer (release check, REWYND-056 AC-2).

    python3 scripts/release-check/agent_loop.py --out <dir>

It runs examples/distributed as its README says, `REWYND_SERVICE=billing rewynd run -- node
billing.mjs` and `REWYND_SERVICE=gateway rewynd run -- node gateway.mjs`, under a REWYND_HOME of
its own, and records three kinds of request: POST /api/checkout (gateway, which calls billing, so
the trace ran in both services), POST /charge sent straight to billing (billing only) and
GET /missing on the gateway (gateway only, 404). Then, through the CLI and again through
`rewynd mcp` over stdio:
- with an older matching request recorded: clear, trigger, wait; the wait returns the new request;
- a cursor from `status --json` / get_stats passed as since: a request recorded before it is never
  returned, even while the default window would return it, and a later one is;
- service scope: --service and the MCP service input narrow results to the requests that ran in
  those services, "*" returns everything, scoped MCP output carries scope, and `rewynd mcp
  --service` / REWYND_SERVICE set a default that the output names.

`rewynd` on PATH must be the core built from this checkout, node on PATH, `pnpm install` done, and
nothing may answer on 127.0.0.1:4318. Prints the transcript and TAP; writes the transcript as JSON
to <dir>/agent-loop.json. Exit code 0 when every check passes. Standard library only, Python 3.10+,
POSIX.
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parents[2]
EXAMPLE = ROOT / "examples" / "distributed"
GATEWAY, BILLING = "http://127.0.0.1:3000", "http://127.0.0.1:3001"
CHECKOUT = "/api/checkout"

transcript: list[dict] = []
results: list[tuple[str, bool, Any]] = []


def check(name: str, ok: bool, details: Any = None) -> bool:
    results.append((name, bool(ok), details))
    return bool(ok)


def say(text: str) -> None:
    print(f"# {text}", flush=True)


def brief(value: Any) -> Any:
    """What the transcript shows of a request or a list of them."""
    if isinstance(value, list):
        return [brief(v) for v in value]
    if isinstance(value, dict) and "id" in value and "method" in value:
        return {k: value.get(k) for k in ("id", "method", "path", "status_code", "service")}
    if isinstance(value, dict):
        return {k: brief(v) for k, v in value.items()}
    return value


# --- the apps and the requests ---------------------------------------------------------------

def send(method: str, url: str) -> int:
    req = urllib.request.Request(url, method=method, data=b"{}" if method == "POST" else None,
                                 headers={"Content-Type": "application/json"} if method == "POST" else {})
    try:
        with urllib.request.urlopen(req, timeout=30) as res:
            res.read()
            return res.status
    except urllib.error.HTTPError as err:
        return err.code


def trigger(kind: str) -> None:
    method, url, want = {
        "checkout": ("POST", GATEWAY + CHECKOUT, 200),
        "billing": ("POST", BILLING + "/charge", 200),
        "gateway-only": ("GET", GATEWAY + "/missing", 404),
    }[kind]
    got = send(method, url)
    say(f"trigger {kind}: {method} {url} -> {got}")
    if got != want:
        raise SystemExit(f"Bail out! {method} {url} answered {got}, not {want}")


def ids() -> set[str]:
    return {r["id"] for r in cli_json("ls", "--json", quiet=True) or []}


def new_request(known: set[str], path: str, timeout: float = 20) -> dict:
    """The one request on path listed beyond known, once it is listed."""
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        fresh = [r for r in cli_json("ls", "--json", quiet=True) or [] if r["id"] not in known and r["path"] == path]
        if fresh:
            time.sleep(1)  # let its other spans arrive
            return fresh[0]
        time.sleep(0.25)
    raise SystemExit(f"Bail out! no new request on {path} was listed within {timeout:.0f}s")


# --- the CLI ---------------------------------------------------------------------------------

def cli(*args: str, quiet: bool = False) -> tuple[int, str, str]:
    res = subprocess.run(["rewynd", *args], capture_output=True, text=True, timeout=120)
    if not quiet:
        out = res.stdout.strip()
        try:
            shown = json.dumps(brief(json.loads(out)))
        except ValueError:
            shown = out
        say(f"$ rewynd {' '.join(args)}   -> exit {res.returncode}")
        for line in (shown[:1200] + (res.stderr.strip() and f"\n[stderr] {res.stderr.strip()[:600]}")).splitlines():
            say(f"    {line}")
        transcript.append({"cli": list(args), "exit": res.returncode, "stdout": res.stdout, "stderr": res.stderr})
    return res.returncode, res.stdout, res.stderr


def cli_json(*args: str, quiet: bool = False) -> Any:
    code, out, err = cli(*args, quiet=quiet)
    if code != 0:
        raise SystemExit(f"Bail out! rewynd {' '.join(args)} exited {code}: {err.strip()}")
    return json.loads(out) if out.strip() else None


# --- MCP over stdio --------------------------------------------------------------------------

class Mcp:
    """A live `rewynd mcp` session, spoken to as an agent's client does: JSON-RPC over stdio."""

    def __init__(self, args: list[str], env: dict[str, str], label: str):
        self.label = label
        self.proc = subprocess.Popen(["rewynd", "mcp", *args], env=env, stdin=subprocess.PIPE,
                                     stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.timer = threading.Timer(300, self.proc.kill)
        self.timer.start()
        self.next_id = 0
        say(f"$ {' '.join(f'{k}={v}' for k, v in env.items() if k == 'REWYND_SERVICE')} rewynd mcp {' '.join(args)}"
            f"   ({label}: initialize, then tools/call)".replace("$  ", "$ "))
        init = self.rpc("initialize", {"protocolVersion": "2025-06-18", "capabilities": {},
                                       "clientInfo": {"name": "rewynd-release-check", "version": "1"}})
        self.notify("notifications/initialized")
        self.server = init.get("serverInfo")
        self.instructions = init.get("instructions", "")

    def notify(self, method: str) -> None:
        assert self.proc.stdin
        self.proc.stdin.write(json.dumps({"jsonrpc": "2.0", "method": method, "params": {}}) + "\n")
        self.proc.stdin.flush()

    def rpc(self, method: str, params: dict) -> dict:
        assert self.proc.stdin and self.proc.stdout
        self.next_id += 1
        self.proc.stdin.write(json.dumps({"jsonrpc": "2.0", "id": self.next_id, "method": method, "params": params}) + "\n")
        self.proc.stdin.flush()
        while True:
            line = self.proc.stdout.readline()
            if not line:
                raise SystemExit(f"Bail out! rewynd mcp closed its output before answering {method}")
            reply = json.loads(line)
            if reply.get("id") == self.next_id:
                if "error" in reply:
                    raise SystemExit(f"Bail out! rewynd mcp answered {method} with {reply['error']}")
                return reply["result"]

    def call(self, tool: str, arguments: dict) -> tuple[bool, Any, str]:
        """(is_error, structured output, text) of one tool call."""
        result = self.rpc("tools/call", {"name": tool, "arguments": arguments})
        text = "".join(c.get("text", "") for c in result.get("content", []) if c.get("type") == "text")
        is_error = bool(result.get("isError"))
        out = result.get("structuredContent")
        say(f"  {self.label} -> {tool} {json.dumps(arguments)}")
        say(f"    {'ERROR ' + text[:400] if is_error else json.dumps(brief(out))[:1200]}")
        transcript.append({"mcp": self.label, "tool": tool, "arguments": arguments, "isError": is_error,
                           "structuredContent": out, "text": text})
        return is_error, out, text

    def close(self) -> int:
        assert self.proc.stdin
        self.proc.stdin.close()
        code = self.proc.wait(timeout=30)
        self.timer.cancel()
        return code


# --- the run ---------------------------------------------------------------------------------

def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description="Drive the agent loop through the CLI and rewynd mcp.")
    parser.add_argument("--out", type=Path, required=True)
    out = parser.parse_args(argv).out.resolve()
    out.mkdir(parents=True, exist_ok=True)

    print("TAP version 13")
    rewynd = os.path.realpath(shutil.which("rewynd") or "rewynd")
    say(f"rewynd {rewynd} ({subprocess.run(['rewynd', 'version'], capture_output=True, text=True).stdout.strip()})")
    try:
        socket.create_connection(("127.0.0.1", 4318), timeout=0.5).close()
        print("Bail out! a core already answers on 127.0.0.1:4318; run where none does")
        return 1
    except OSError:
        pass
    home = tempfile.mkdtemp(prefix="rewynd-home-agent-loop-")
    env = {k: v for k, v in os.environ.items() if not k.startswith(("REWYND_", "OTEL_")) and k != "NODE_OPTIONS"}
    env["REWYND_HOME"] = home
    os.environ.clear()
    os.environ.update(env)
    say(f"REWYND_HOME {home}")

    apps = []
    try:
        for service, script, port in (("billing", "billing.mjs", 3001), ("gateway", "gateway.mjs", 3000)):
            say(f"$ REWYND_SERVICE={service} rewynd run -- node {script}   (in examples/distributed)")
            log = open(out / f"{service}.log", "w")
            apps.append(subprocess.Popen(["rewynd", "run", "--", "node", script], cwd=EXAMPLE,
                                         env={**env, "REWYND_SERVICE": service}, stdout=log,
                                         stderr=subprocess.STDOUT, start_new_session=True))
            wait_port(port)
        check(f"the only core recording this run is {rewynd}", cores() == [rewynd], cores())
        cli_loop()
        cli_scope()
        mcp_loop(env)
        mcp_scope(env)
    finally:
        for app in apps:
            if app.poll() is None:
                os.killpg(app.pid, signal.SIGTERM)
                app.wait(timeout=20)
        for pid, _ in serving():
            os.kill(pid, signal.SIGTERM)
        (out / "agent-loop.json").write_text(json.dumps(transcript, indent=2))

    print(f"1..{len(results)}")
    failed = 0
    for i, (name, ok, details) in enumerate(results, 1):
        print(f"{'ok' if ok else 'not ok'} {i} - {name}")
        if details is not None:
            print(f"  # {json.dumps(details)[:1000]}")
        failed += not ok
    say(f"transcript in {out / 'agent-loop.json'}")
    return 1 if failed else 0


def cli_loop() -> None:
    say("== CLI: clear, trigger, watch with an older matching request recorded")
    trigger("checkout")
    old = new_request(set(), CHECKOUT)
    listed = cli_json("ls", "--path", CHECKOUT, "--json")
    check("CLI: an older POST /api/checkout is recorded before the clear", [r["id"] for r in listed] == [old["id"]],
          brief(listed))
    cleared = cli_json("clear", "--json")
    check("CLI: clear --json answers cleared and a cursor rc1.…",
          cleared.get("cleared") is True and str(cleared.get("cursor", "")).startswith("rc1."), cleared)
    known = ids() | {old["id"]}
    trigger("checkout")
    got = cli_json("watch", "--path", CHECKOUT, "--timeout", "20s", "--json")
    fresh = new_request(known, CHECKOUT)
    check("CLI: watch after clear and trigger returns the triggered request, never the old one",
          got["id"] == fresh["id"] != old["id"], {"returned": got["id"], "triggered": fresh["id"], "old": old["id"]})

    say("== CLI: a cursor from status --json, passed to watch --since")
    status = cli_json("status", "--json")
    cursor = status.get("cursor", "")
    check("CLI: status --json carries a cursor rc1.…", cursor.startswith("rc1."), status)
    default = cli_json("watch", "--path", CHECKOUT, "--timeout", "3s", "--json")
    check("CLI: without --since, watch's default window still returns that request", default["id"] == fresh["id"],
          default["id"])
    code, _, err = cli("watch", "--path", CHECKOUT, "--since", cursor, "--timeout", "3s", "--json")
    check("CLI: watch --since <cursor> never returns the request recorded before the cursor: it times out",
          code != 0 and "timed out after 3s" in err, {"exit": code, "stderr": err.strip()})
    known = ids()
    trigger("checkout")
    later = cli_json("watch", "--path", CHECKOUT, "--since", cursor, "--timeout", "20s", "--json")
    check("CLI: watch --since <cursor> returns the request triggered after the cursor",
          later["id"] == new_request(known, CHECKOUT)["id"] and later["id"] != fresh["id"], later["id"])


def cli_scope() -> None:
    say("== CLI: --service on a two-service recording")
    known = ids()
    trigger("billing")
    billing_only = new_request(known, "/charge")["id"]
    known.add(billing_only)
    trigger("gateway-only")
    gateway_only = new_request(known, "/missing")["id"]
    every = {r["id"]: r for r in cli_json("ls", "--json")}
    checkouts = {i for i, r in every.items() if r["path"] == CHECKOUT}
    check("CLI: the recording holds checkouts (gateway -> billing), a billing-only and a gateway-only request",
          len(checkouts) == 2 and {billing_only, gateway_only} <= set(every), brief(list(every.values())))
    gw = {r["id"] for r in cli_json("ls", "--service", "gateway", "--json")}
    check("CLI: ls --service gateway lists the checkouts and the gateway-only request, not the billing-only one",
          gw == checkouts | {gateway_only}, sorted(gw))
    bi = {r["id"] for r in cli_json("ls", "--service", "billing", "--json")}
    check("CLI: ls --service billing lists the checkouts and the billing-only request, not the gateway-only one",
          bi == checkouts | {billing_only}, sorted(bi))
    both = {r["id"] for r in cli_json("ls", "--service", "gateway,billing", "--json")}
    check("CLI: ls --service gateway,billing lists every request", both == set(every), sorted(both))
    stats = cli_json("stats", "--service", "billing", "--json")
    check("CLI: stats --service billing carries a scope field and counts only billing's own flows",
          stats.get("scope") is not None and stats.get("total") == 1, {"scope": stats.get("scope"), "total": stats.get("total")})
    cursor = cli_json("status", "--json")["cursor"]
    known = ids()
    trigger("billing")
    got = cli_json("watch", "--service", "billing", "--since", cursor, "--timeout", "20s", "--json")
    check("CLI: watch --service billing --since <cursor> returns the new billing request",
          got["id"] == new_request(known, "/charge")["id"] and got.get("service") == "billing", got["id"])
    code, _, err = cli("watch", "--service", "gateway", "--since", cursor, "--timeout", "3s", "--json")
    check("CLI: watch --service gateway --since <cursor> does not return it: it times out",
          code != 0 and "timed out after 3s" in err, {"exit": code, "stderr": err.strip()})


def mcp_loop(env: dict[str, str]) -> None:
    say("== MCP: a live rewynd mcp session, no default scope")
    mcp = Mcp([], env, "mcp")
    tools = sorted(t["name"] for t in mcp.rpc("tools/list", {})["tools"])
    check("MCP: the server lists its eight tools", tools == ["clear", "diagnose", "get_last_error", "get_load_stats",
                                                             "get_request", "get_stats", "list_requests",
                                                             "wait_for_request"], tools)
    _, stats, _ = mcp.call("get_stats", {})
    names = [s.get("name") for s in stats.get("services", [])]
    check("MCP: get_stats lists both services recorded and carries a cursor rc1.…",
          sorted(names) == ["billing", "gateway"] and stats.get("cursor", "").startswith("rc1."),
          {"services": stats.get("services"), "cursor": stats.get("cursor")})
    old = {r["id"] for r in mcp.call("list_requests", {"path": CHECKOUT})[1]["requests"]}
    check("MCP: older POST /api/checkout requests are recorded before the clear", bool(old), sorted(old))
    _, cleared, _ = mcp.call("clear", {})
    check("MCP: clear answers cleared and a cursor rc1.…",
          cleared.get("cleared") is True and cleared.get("cursor", "").startswith("rc1."), cleared)
    trigger("checkout")
    err, got, text = mcp.call("wait_for_request", {"path": CHECKOUT, "timeout_seconds": 20})
    fresh = new_request(old, CHECKOUT)
    check("MCP: wait_for_request after clear and trigger returns the triggered request, never an old one",
          not err and got["request"]["id"] == fresh["id"] and fresh["id"] not in old,
          {"returned": (got or {}).get("request", {}).get("id"), "triggered": fresh["id"]})
    check("MCP: wait_for_request returns a cursor", not err and got.get("cursor", "").startswith("rc1."),
          (got or {}).get("cursor"))

    _, stats, _ = mcp.call("get_stats", {})
    cursor = stats["cursor"]
    err, got, _ = mcp.call("wait_for_request", {"path": CHECKOUT, "timeout_seconds": 3})
    check("MCP: without since, the default window still returns that request",
          not err and got["request"]["id"] == fresh["id"], (got or {}).get("request", {}).get("id"))
    err, got, text = mcp.call("wait_for_request", {"path": CHECKOUT, "since": cursor, "timeout_seconds": 3})
    check("MCP: wait_for_request with since=<get_stats cursor> never returns the request recorded before it: it times out",
          err and "timed out after 3s" in text, text)
    known = ids()
    trigger("checkout")
    err, got, _ = mcp.call("wait_for_request", {"path": CHECKOUT, "since": cursor, "timeout_seconds": 20})
    check("MCP: wait_for_request with since=<cursor> returns the request triggered after it",
          not err and got["request"]["id"] == new_request(known, CHECKOUT)["id"] != fresh["id"],
          (got or {}).get("request", {}).get("id"))
    code = mcp.close()
    check("MCP: the session ends with exit code 0", code == 0, code)


def mcp_scope(env: dict[str, str]) -> None:
    say("== MCP: the service input, \"*\", scope, and a server default")
    known = ids()
    trigger("billing")
    billing_only = new_request(known, "/charge")["id"]
    known.add(billing_only)
    trigger("gateway-only")
    gateway_only = new_request(known, "/missing")["id"]
    every = {r["id"]: r for r in cli_json("ls", "--json", quiet=True)}
    checkouts = {i for i, r in every.items() if r["path"] == CHECKOUT}

    mcp = Mcp([], env, "mcp")
    _, out, _ = mcp.call("list_requests", {"service": "gateway"})
    check("MCP: list_requests service=gateway returns the checkouts and the gateway-only request, with scope",
          {r["id"] for r in out["requests"]} == checkouts | {gateway_only}
          and out.get("scope") == {"services": ["gateway"], "from": "input"},
          {"ids": sorted(r["id"] for r in out["requests"]), "scope": out.get("scope")})
    _, out, _ = mcp.call("list_requests", {"service": "billing"})
    check("MCP: list_requests service=billing returns the checkouts and the billing-only request, with scope",
          {r["id"] for r in out["requests"]} == checkouts | {billing_only}
          and out.get("scope") == {"services": ["billing"], "from": "input"},
          {"ids": sorted(r["id"] for r in out["requests"]), "scope": out.get("scope")})
    _, out, _ = mcp.call("list_requests", {"service": "*"})
    check("MCP: list_requests service=\"*\" returns every request, with no scope",
          {r["id"] for r in out["requests"]} == set(every) and "scope" not in out,
          {"ids": sorted(r["id"] for r in out["requests"]), "scope": out.get("scope")})
    _, out, _ = mcp.call("get_stats", {"service": "billing"})
    check("MCP: get_stats service=billing carries scope and still lists both services",
          out.get("scope") == {"services": ["billing"], "from": "input"}
          and sorted(s["name"] for s in out.get("services", [])) == ["billing", "gateway"],
          {"scope": out.get("scope"), "services": out.get("services"), "total": out.get("total")})
    cursor = out["cursor"]
    known = ids()
    trigger("billing")
    err, got, _ = mcp.call("wait_for_request", {"service": "billing", "since": cursor, "timeout_seconds": 20})
    check("MCP: wait_for_request service=billing since=<cursor> returns the new billing request, with scope",
          not err and got["request"]["id"] == new_request(known, "/charge")["id"]
          and got.get("scope") == {"services": ["billing"], "from": "input"},
          {"returned": (got or {}).get("request", {}).get("id"), "scope": (got or {}).get("scope")})
    mcp.close()
    every = {r["id"] for r in cli_json("ls", "--json", quiet=True)}

    for args, extra, label in ((["--service", "billing"], {}, "rewynd mcp --service billing"),
                               ([], {"REWYND_SERVICE": "billing"}, "REWYND_SERVICE=billing rewynd mcp")):
        mcp = Mcp(args, {**env, **extra}, "mcp-default")
        _, out, _ = mcp.call("list_requests", {})
        got = {r["id"] for r in out["requests"]}
        check(f"MCP ({label}): list_requests with no service is scoped to billing and names the server default",
              gateway_only not in got and billing_only in got
              and out.get("scope") == {"services": ["billing"], "from": "server-default"},
              {"ids": sorted(got), "scope": out.get("scope")})
        _, out, _ = mcp.call("list_requests", {"service": "*"})
        check(f"MCP ({label}): service=\"*\" overrides the default and returns every request",
              {r["id"] for r in out["requests"]} == every and "scope" not in out, out.get("scope"))
        mcp.close()


def wait_port(port: int, timeout: float = 60) -> None:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            socket.create_connection(("127.0.0.1", port), timeout=0.5).close()
            return
        except OSError:
            time.sleep(0.25)
    raise SystemExit(f"Bail out! nothing listened on 127.0.0.1:{port}")


def serving() -> list[tuple[int, str]]:
    """Each `rewynd serve` process and its executable: the cores `rewynd run` started."""
    found = []
    for proc in Path("/proc").glob("[0-9]*"):
        try:
            argv = (proc / "cmdline").read_bytes().split(b"\0")
        except OSError:
            continue
        if len(argv) > 1 and argv[1] == b"serve" and os.path.basename(argv[0]) == b"rewynd":
            found.append((int(proc.name), argv[0].decode()))
    return found


def cores() -> list[str]:
    return sorted({exe for _, exe in serving()})


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

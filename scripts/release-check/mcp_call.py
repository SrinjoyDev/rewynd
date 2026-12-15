#!/usr/bin/env python3
"""Call one tool in a live `rewynd mcp` session and print the whole exchange (release check,
REWYND-059 AC-2: the id copied for an agent from the dashboard, handed to diagnose).

    python3 scripts/release-check/mcp_call.py <tool> '<arguments as JSON>' [--out <file>]

It starts `rewynd mcp` as an agent's client does, over stdio on the recording REWYND_HOME names,
sends initialize, then tools/call, and prints the server's name and version, the request, and the
tool's text and structured answers in full; --out also writes them as JSON. `rewynd` on PATH must
be the core built from this checkout. Exit code 0 when the tool answers without an error.
Standard library only, Python 3.10+.
"""

from __future__ import annotations

import argparse
import json
import os
import sys
from pathlib import Path

from agent_loop import Mcp


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(description="Call one tool in a live rewynd mcp session.")
    parser.add_argument("tool")
    parser.add_argument("arguments", type=json.loads)
    parser.add_argument("--out", type=Path)
    args = parser.parse_args(argv)
    print(f"# REWYND_HOME {os.environ.get('REWYND_HOME', '(unset: the default data directory)')}")
    session = Mcp([], dict(os.environ), "live session")
    print(f"# server {json.dumps(session.server)}")
    request = {"name": args.tool, "arguments": args.arguments}
    print(f"# tools/call {json.dumps(request)}")
    is_error, structured, text = session.call(args.tool, args.arguments)
    code = session.close()
    answer = {"server": session.server, "request": request, "isError": is_error, "text": text,
              "structuredContent": structured}
    print(json.dumps(answer, indent=2))
    if args.out:
        args.out.write_text(json.dumps(answer, indent=2) + "\n")
    print(f"# rewynd mcp exited {code} when its input closed")
    return 1 if is_error or code != 0 else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

# rewynd for coding agents

rewynd is a backend flight recorder your coding agent can **drive**. Instead of guessing why
an endpoint failed — or writing `console.log` and re-running blind — the agent reads the real
recorded trace: the failing SQL with its params where the driver reports them, the exception and
stack, outbound calls, correlated logs, and deterministic N+1 / slow / duplicate-call detections.

This directory wires rewynd into the agent you use. Every integration teaches the same
**`clear → trigger → wait → read → fix`** loop, including how to wait without clearing (a
cursor) and how to read only your own app's requests (a service scope); pick yours below.

## The canonical protocol

[`AGENTS.md`](./AGENTS.md) is the one agent-facing guide — when to use rewynd, the loop, the
tools and their inputs, and the rules. Most agents read an `AGENTS.md` in the project root, so
for them copying it there is all the rules setup there is. Only two tools get a file of their own:
Claude Code, which reads skills rather than `AGENTS.md`, and Cursor, whose agent-requested rule
loads only when the task is about the backend. Both say the same as `AGENTS.md`.

## Two integration surfaces

1. **MCP** — rewynd ships an MCP server (`rewynd mcp`) exposing `get_stats`, `get_load_stats`,
   `list_requests`, `get_request`, `wait_for_request`, `diagnose`, `get_last_error` and `clear`.
   It also sends the rules as instructions on connect. This is the richest surface and the
   preferred one.
2. **A rules / knowledge file** — `AGENTS.md`, the skill or the rule tells the agent rewynd
   exists, when to reach for it, and how to use its CLI. Use it alongside MCP, or alone for an
   agent without MCP.

Each tool below starts the same server, `rewynd` with the argument `mcp`, in its own
configuration format.

### Scoping the server to one app

One rewynd records every app on the machine. If you run several and work on one, add
`--service <your-service>` after `mcp` in the block for your tool (a comma list names several).
Each block below shows that form. Every tool call then reads only that service unless it passes
its own `service`, `service: "*"` sees everything, and each scoped response carries a `scope`
field that says so. Without the flag, the server reads `REWYND_SERVICE` from its own
environment; the flag wins, and the CLI never reads that variable. The name is your app's
OpenTelemetry service name ([how each language sets it](../docs/languages.md#service-names--telling-your-apps-apart)).

## Per-agent setup

### Claude Code

```bash
# MCP (run once in your project):
claude mcp add rewynd -- rewynd mcp
# …or scoped to one app:
claude mcp add rewynd -- rewynd mcp --service <your-service>

# Skill — copy into the project so Claude loads it when debugging the backend:
cp -r integrations/claude-code/skills/rewynd .claude/skills/rewynd
```

`claude mcp add` keeps the server to you in this project. To share it with your team, add
`--scope project` before `rewynd`: Claude Code then writes it to `.mcp.json` in the project
root, as in [`claude-code/.mcp.json`](./claude-code/.mcp.json).

The skill ([`claude-code/skills/rewynd/SKILL.md`](./claude-code/skills/rewynd/SKILL.md)) has a
trigger-rich description, so Claude pulls it in on its own when you hit a backend bug.

### Cursor

```bash
# Rule — agent-requested, loads when relevant:
mkdir -p .cursor/rules && cp integrations/cursor/rewynd.mdc .cursor/rules/rewynd.mdc
```

MCP — add to `.cursor/mcp.json` in the project (or `~/.cursor/mcp.json` for every project), as
in [`cursor/mcp.json`](./cursor/mcp.json):

```json
{
  "mcpServers": {
    "rewynd": { "type": "stdio", "command": "rewynd", "args": ["mcp"] }
  }
}
```

Scoped to one app: `"args": ["mcp", "--service", "<your-service>"]`.

### Windsurf (now Devin Desktop)

Windsurf is now Devin Desktop. It reads `AGENTS.md` from the project root as an always-on rule:

```bash
cp integrations/AGENTS.md AGENTS.md
```

MCP for the default agent, Devin Local — run once in the project, which writes
`.devin/mcp_config.json`:

```bash
devin mcp add -s project rewynd -- rewynd mcp
# …or scoped to one app:
devin mcp add -s project rewynd -- rewynd mcp --service <your-service>
```

The legacy Cascade agent reads `~/.config/devin/mcp_config.json` (`%APPDATA%\devin\mcp_config.json`
on Windows) instead; add the same server there:

```json
{
  "mcpServers": {
    "rewynd": { "command": "rewynd", "args": ["mcp"] }
  }
}
```

Scoped to one app: `"args": ["mcp", "--service", "<your-service>"]`.

### Cline

Cline reads `AGENTS.md` from the project root:

```bash
cp integrations/AGENTS.md AGENTS.md
```

MCP — in the Cline panel, click **MCP Servers**, open the **Configure** tab, click **Configure MCP
Servers**, and add the server under `mcpServers`:

```json
{
  "mcpServers": {
    "rewynd": { "command": "rewynd", "args": ["mcp"], "disabled": false }
  }
}
```

Scoped to one app: `"args": ["mcp", "--service", "<your-service>"]`. With the Cline CLI,
`cline mcp add rewynd --yes -- rewynd mcp` adds the same server (`… -- rewynd mcp --service
<your-service>` to scope it).

### OpenCode

OpenCode reads `AGENTS.md` from the project root:

```bash
cp integrations/AGENTS.md AGENTS.md
```

MCP — add to `opencode.json` in the project root (or `~/.config/opencode/opencode.json`):

```json
{
  "$schema": "https://opencode.ai/config.json",
  "mcp": {
    "rewynd": { "type": "local", "command": ["rewynd", "mcp"], "enabled": true }
  }
}
```

Scoped to one app: `"command": ["rewynd", "mcp", "--service", "<your-service>"]`.

### Codex

Codex reads `AGENTS.md` from the project root:

```bash
cp integrations/AGENTS.md AGENTS.md
```

MCP — run once:

```bash
codex mcp add rewynd -- rewynd mcp
# …or scoped to one app:
codex mcp add rewynd -- rewynd mcp --service <your-service>
```

or add it to `~/.codex/config.toml` (or a trusted project's `.codex/config.toml`):

```toml
[mcp_servers.rewynd]
command = "rewynd"
args = ["mcp"]
```

Scoped to one app: `args = ["mcp", "--service", "<your-service>"]`.

### Gemini CLI

Gemini CLI reads `GEMINI.md`, not `AGENTS.md`, unless its settings name another context file.
Copy the guide, then point Gemini CLI at it with `{"context": {"fileName": "AGENTS.md"}}` in
`.gemini/settings.json` in the project root, next to the MCP server:

```bash
cp integrations/AGENTS.md AGENTS.md
```

```json
{
  "context": { "fileName": "AGENTS.md" },
  "mcpServers": {
    "rewynd": { "command": "rewynd", "args": ["mcp"] }
  }
}
```

Scoped to one app: `"args": ["mcp", "--service", "<your-service>"]`. To keep a `GEMINI.md` as
well, use `"fileName": ["AGENTS.md", "GEMINI.md"]`. Gemini CLI connects a stdio server only in a
folder you trust (`gemini trust`).

### Devin and other hosted agents

Paste the contents of [`AGENTS.md`](./AGENTS.md) into the agent's Knowledge / Playbook so it
learns the loop. Where the agent can run shell commands, the `rewynd` CLI works as-is.

### Any other agent

If it can run a shell command, it can use rewynd: give it [`AGENTS.md`](./AGENTS.md) as
context and let it use the CLI. If it speaks MCP, start `rewynd` with the argument `mcp` (and
`--service <your-service>` to scope it). That is the whole point of the OTLP-and-MCP design —
one recorder, every agent.

## Prerequisite: record some traffic

None of this shows anything until the app runs under rewynd and serves a request:

```bash
rewynd run <your dev command>     # Node (Express, Fastify, Nest, ...) and any OpenTelemetry language
rewynd-run <your command>         # Python (FastAPI, Flask, Django)
```

See the [project README](../README.md) for install and language details.

## Where each setup comes from

Each block above follows the tool's own documentation, checked on 2026-10-28:

| Tool | Documentation |
|---|---|
| Claude Code | https://code.claude.com/docs/en/mcp |
| Cursor | https://cursor.com/docs/mcp and https://cursor.com/docs/rules |
| Windsurf (Devin Desktop) | https://docs.devin.ai/desktop/cascade/mcp, https://docs.devin.ai/cli/extensibility/mcp/configuration and https://docs.devin.ai/desktop/cascade/agents-md |
| Cline | https://docs.cline.bot/mcp/mcp-overview and https://docs.cline.bot/customization/cline-rules |
| OpenCode | https://opencode.ai/docs/mcp-servers/ and https://opencode.ai/docs/rules/ |
| Codex | https://learn.chatgpt.com/docs/extend/mcp and https://learn.chatgpt.com/docs/agent-configuration/agents-md |
| Gemini CLI | https://geminicli.com/docs/tools/mcp-server/, https://geminicli.com/docs/reference/configuration/ and https://geminicli.com/docs/cli/gemini-md/ |

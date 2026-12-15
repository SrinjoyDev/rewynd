// A real rewynd core for each browser test: the checkout's own binary (REWYND_BIN, else built once
// with `go build` from core/), serving on free loopback ports with its own REWYND_HOME, and the
// CLI and MCP server run against the same database and this core's dashboard. evalSeed records
// core/cmd/eval-seed's agent-benchmark scenarios, or since REWYND-030 its dashboard fixtures
// (fixtures.ts), or since REWYND-031 one of NFR-010's buffers of D-14's request (perf), into a core
// (EVAL_SEED_BIN, else built once the same way).
//
// Since REWYND-020 a core can be killed and started again on the same ports and database, also as
// another build (buildVersion: this checkout stamped with another version, so another build id),
// and can start with its gRPC port already taken, so it runs with gRPC disabled.

import { spawn, spawnSync, type ChildProcess } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const repo = resolve(fileURLToPath(import.meta.url), "../../../../..");

const built = new Map<string, string>();

// goBuild builds one of core's commands once into a fresh temp folder, stamped with version when given.
function goBuild(cmd: "rewynd" | "eval-seed", version?: string): string {
  const key = version === undefined ? cmd : `${cmd}@${version}`;
  const done = built.get(key);
  if (done) return done;
  const out = join(mkdtempSync(join(tmpdir(), "rewynd-e2e-bin-")), process.platform === "win32" ? `${cmd}.exe` : cmd);
  const stamp = version === undefined ? [] : ["-ldflags", `-X main.version=${version}`];
  const go = spawnSync(process.env.GO ?? "go", ["build", "-buildvcs=false", ...stamp, "-o", out, `./cmd/${cmd}`], { cwd: join(repo, "core"), stdio: "inherit" });
  if (go.status !== 0) throw new Error(`go build ./cmd/${cmd} failed (${go.status ?? go.error})`);
  built.set(key, out);
  return out;
}

/**
 * buildVersion is this checkout's core stamped with version, as a release stamps it: another
 * version, so another build id, for a page that watches its core change build (REQ-072).
 */
export function buildVersion(version: string): string {
  return goBuild("rewynd", version);
}

/** binary is the rewynd binary under test: REWYND_BIN, or this checkout's core built once into a fresh temp folder. */
export function binary(): string {
  return process.env.REWYND_BIN || goBuild("rewynd");
}

/**
 * evalSeed records core/cmd/eval-seed's five benchmark scenarios into a core over OTLP/gRPC, or
 * with fixtures "dashboard" its dashboard fixtures (fixtures.ts names them), or with "perf" and
 * requests (1,000 or 50,000) D-14's requests. It returns what eval-seed printed: for perf, its
 * rate and the size of the core's database, which it finds through the core's REWYND_HOME.
 */
export function evalSeed(core: Core, fixtures?: "dashboard" | "perf", requests?: number): string {
  const args = ["-addr", core.grpc, ...(fixtures ? ["-fixtures", fixtures] : []), ...(requests ? ["-requests", String(requests)] : [])];
  const env: NodeJS.ProcessEnv = { ...process.env, REWYND_HOME: core.home };
  delete env.REWYND_DB;
  const run = spawnSync(process.env.EVAL_SEED_BIN || goBuild("eval-seed"), args, { encoding: "utf8", env, timeout: fixtures === "perf" ? 600_000 : 30_000 });
  if (run.status !== 0) throw new Error(`eval-seed failed (${run.status ?? run.error}): ${run.stdout}${run.stderr}`);
  return `${run.stdout}${run.stderr}`;
}

function freePort(): Promise<number> {
  return new Promise((ok, fail) => {
    const srv = createServer();
    srv.once("error", fail);
    srv.listen(0, "127.0.0.1", () => {
      const port = (srv.address() as { port: number }).port;
      srv.close(() => ok(port));
    });
  });
}

export type Core = {
  /** The dashboard, e.g. http://127.0.0.1:41002/ */
  url: string;
  /** OTLP/HTTP, e.g. http://127.0.0.1:41000/ */
  otlp: string;
  /** OTLP/gRPC, e.g. 127.0.0.1:41001 */
  grpc: string;
  home: string;
  /** The database file the core records into. */
  db: string;
  /** pid is the running core's process id (for its CPU time in /proc/<pid>/stat), if it runs. */
  pid(): number | undefined;
  /** kill stops the core at once (SIGKILL), keeping its database: the page sees it stop. */
  kill(): Promise<void>;
  /** start runs a core again on the same ports and database: this one's binary, or bin. */
  start(bin?: string): Promise<void>;
  /** cli runs `rewynd <args>` on this core's database: out is stdout then stderr, also given apart. */
  cli(args: string[], input?: string): { code: number; out: string; stdout: string; stderr: string };
  /** mcp sends JSON-RPC messages to a `rewynd mcp` session on this database and resolves with the answer to id. */
  mcp(messages: object[], id: number): Promise<unknown>;
  stop(): Promise<void>;
};

/**
 * startCore runs a core on free ports with its own REWYND_HOME. With grpcBusy, another listener
 * holds its gRPC port while it starts, so it runs with gRPC disabled (meta's otlp.grpc is null).
 */
export async function startCore(opts: { maxRequests?: number; bin?: string; grpcBusy?: boolean } = {}): Promise<Core> {
  const bin = opts.bin ?? binary();
  const home = mkdtempSync(join(tmpdir(), "rewynd-e2e-home-"));
  // Three distinct ports: a port freePort has just closed can be handed out again by the next one.
  const ports = new Set<number>();
  while (ports.size < 3) ports.add(await freePort());
  const [http, grpc, ui] = [...ports] as [number, number, number];
  // REWYND_UI_ADDR is this core's dashboard, so the CLI and MCP link to it (dashboard_url, open:)
  // and never to whatever answers on 4319; serve's own --ui-addr overrides it.
  const env: NodeJS.ProcessEnv = { ...process.env, REWYND_HOME: home, REWYND_MAX_REQUESTS: String(opts.maxRequests ?? 1000), REWYND_UI_ADDR: `127.0.0.1:${ui}` };
  delete env.REWYND_DB;
  const url = `http://127.0.0.1:${ui}/`;
  let proc: ChildProcess | null = null;

  async function launch(serveBin: string): Promise<void> {
    const p = spawn(serveBin, ["serve", "--addr", `127.0.0.1:${http}`, "--grpc-addr", `127.0.0.1:${grpc}`, "--ui-addr", `127.0.0.1:${ui}`], {
      env,
      stdio: ["ignore", "ignore", "pipe"],
    });
    proc = p;
    let stderr = "";
    p.stderr?.on("data", (b: Buffer) => (stderr += b.toString()));
    const deadline = Date.now() + 15_000;
    for (;;) {
      try {
        const res = await fetch(`${url}api/v1/meta`);
        if (res.ok) return;
      } catch {
        // not listening yet
      }
      if (p.exitCode !== null || Date.now() > deadline) throw new Error(`rewynd serve did not come up: ${stderr}`);
      await new Promise((r) => setTimeout(r, 50));
    }
  }

  async function halt(signal: NodeJS.Signals): Promise<void> {
    const p = proc;
    if (p === null || p.exitCode !== null || p.signalCode !== null) return;
    const exited = new Promise((r) => p.once("exit", r));
    p.kill(signal);
    await exited;
  }

  const holder = opts.grpcBusy ? createServer() : null;
  if (holder) await new Promise<void>((ok) => holder.listen(grpc, "127.0.0.1", ok));
  try {
    await launch(bin);
  } finally {
    if (holder) await new Promise((r) => holder.close(r));
  }
  return {
    url,
    otlp: `http://127.0.0.1:${http}/`,
    grpc: `127.0.0.1:${grpc}`,
    home,
    db: join(home, "rewynd.sqlite"),
    pid: () => (proc as ChildProcess | null)?.pid,
    kill: () => halt("SIGKILL"),
    start: (other) => launch(other ?? bin),
    cli(args, input) {
      const run = spawnSync(bin, args, { env, input, encoding: "utf8", timeout: 30_000 });
      return { code: run.status ?? -1, out: `${run.stdout}${run.stderr}`, stdout: run.stdout, stderr: run.stderr };
    },
    mcp(messages, id) {
      const child = spawn(bin, ["mcp"], { env, stdio: ["pipe", "pipe", "inherit"] });
      return new Promise((ok, fail) => {
        let out = "";
        const timer = setTimeout(() => fail(new Error(`rewynd mcp gave no answer to ${id}: ${out}`)), 15_000);
        child.stdout!.on("data", (b: Buffer) => {
          out += b.toString();
          for (const line of out.split("\n")) {
            try {
              const msg = JSON.parse(line) as { id?: number };
              if (msg.id === id) {
                clearTimeout(timer);
                child.stdin!.end();
                ok(msg);
                return;
              }
            } catch {
              // a partial line
            }
          }
        });
        for (const m of messages) child.stdin!.write(`${JSON.stringify(m)}\n`);
      });
    },
    async stop() {
      await halt("SIGTERM");
      rmSync(home, { recursive: true, force: true });
    },
  };
}

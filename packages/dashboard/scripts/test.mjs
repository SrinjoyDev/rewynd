// The dashboard's unit tests: node --test over test/unit/*.test.ts, with the TypeScript loader of
// ts-hooks.mjs. The file list is built here rather than by a shell glob, and the loader is passed as
// a file: URL, so the same command works under every shell, on Windows, and on Node 20, 22 and 24.
// Arguments are passed on to node before the files, e.g. --test-reporter=junit.

import { spawnSync } from "node:child_process";
import { readdirSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const pkgDir = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const unit = join(pkgDir, "test", "unit");
const files = readdirSync(unit)
  .filter((f) => f.endsWith(".test.ts"))
  .sort()
  .map((f) => join(unit, f));

const args = ["--import", pathToFileURL(join(pkgDir, "scripts", "ts-register.mjs")).href, "--test", ...process.argv.slice(2), ...files];
const run = spawnSync(process.execPath, args, { cwd: pkgDir, stdio: "inherit" });
if (run.error) throw run.error;
process.exit(run.status ?? 1);

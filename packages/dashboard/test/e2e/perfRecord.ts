// What every browser performance spec records with its figures (NFR-010, RELEASING.md
// "Performance"): the machine it ran on and the browser's version, so a figure is never taken for
// another machine's. PERF_MACHINE labels the machine ("reference laptop: <model>", or
// "builder: i7-10610U under WSL2 — not the reference laptop"); without it the figures say
// "unlabelled". Each spec writes one JSON file into PERF_OUT (else E2E_OUT, else a folder in the
// temp directory); perf-table.mjs turns a folder of them into the release notes' table.

import type { Browser } from "@playwright/test";
import { mkdirSync, writeFileSync } from "node:fs";
import { cpus, platform, release, tmpdir, totalmem } from "node:os";
import { join } from "node:path";

export const perfDir = (): string => process.env.PERF_OUT ?? process.env.E2E_OUT ?? join(tmpdir(), "rewynd-dashboard-e2e");

export function machine() {
  return {
    label: process.env.PERF_MACHINE || `unlabelled: ${cpus()[0]?.model ?? "unknown CPU"}`,
    cpu: cpus()[0]?.model ?? "unknown",
    threads: cpus().length,
    memory_gb: Math.round(totalmem() / 2 ** 30),
    os: `${platform()} ${release()}`,
  };
}

/** recordPerf writes result as PERF_OUT/<name>.json, with the machine and the browser, and returns the path. */
export function recordPerf(name: string, browser: Browser, result: Record<string, unknown>): string {
  const dir = perfDir();
  mkdirSync(dir, { recursive: true });
  const path = join(dir, `${name}.json`);
  const doc = { name, measured_at: new Date().toISOString(), machine: machine(), browser: `${browser.browserType().name()} ${browser.version()}`, ...result };
  writeFileSync(path, `${JSON.stringify(doc, null, 2)}\n`);
  return path;
}

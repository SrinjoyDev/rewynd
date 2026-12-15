// The dashboard's browser tests: Playwright with Chromium against real cores fed through OTLP
// (Technical Design §12, TD-16: Linux; founder's rule: Chromium on Linux/WSL). Results and
// screenshots go outside the checkout: E2E_OUT (default: a folder in the temp directory), with a
// JUnit report at E2E_JUNIT when set. In CI (the ci.yml e2e job) an HTML report goes to
// E2E_OUT/report, with a screenshot of each failure, for the job to upload when it fails.
//
//   pnpm --filter @rewynd/dashboard e2e                      behaviour and axe (test/e2e/list.spec.ts)
//   SCREENS_DIR=<dir> pnpm --filter @rewynd/dashboard e2e    also the prototype states, as PNGs in <dir>
//   PERF=1 [PERF_BUFFER=50000] pnpm --filter @rewynd/dashboard e2e e2e/perf.spec.ts
//                                                            the 10-minute 50 req/s run (NFR-010)
//   PERF_CHANNEL=chrome ...                                  drive the installed stable Chrome instead of
//                                                            Playwright's Chromium (RELEASING.md, Performance)

import { defineConfig } from "@playwright/test";
import { tmpdir } from "node:os";
import { join } from "node:path";

const out = process.env.E2E_OUT ?? join(tmpdir(), "rewynd-dashboard-e2e");

export default defineConfig({
  testDir: ".",
  testMatch: /.*\.spec\.ts$/,
  outputDir: join(out, "results"),
  timeout: 90_000,
  workers: 1,
  fullyParallel: false,
  forbidOnly: !!process.env.CI,
  reporter: [
    ["list"],
    ...(process.env.E2E_JUNIT ? [["junit", { outputFile: process.env.E2E_JUNIT }] as const] : []),
    ...(process.env.CI ? [["html", { outputFolder: join(out, "report"), open: "never" }] as const] : []),
  ],
  use: {
    browserName: "chromium",
    ...(process.env.PERF_CHANNEL ? { channel: process.env.PERF_CHANNEL } : {}),
    headless: true,
    viewport: { width: 1280, height: 800 },
    trace: "off",
    screenshot: process.env.CI ? "only-on-failure" : "off",
  },
});

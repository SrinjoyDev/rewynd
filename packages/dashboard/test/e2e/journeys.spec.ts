// Journeys A to D and the flows upstream-502, failed-job, distributed-trace, clear-buffer,
// core-lost and endpoint-drilldown (flows.ts), each in Chromium against a real core in Mocha and
// Latte at 1280 px (REWYND-030 AC-2, NFR-019). Every prototype state a flow reaches is an annotation
// on its test, with the action and what was observed; with SCREENS_DIR set each is also a
// screenshot, <flow>-<nn>-<state>-<mocha|latte>-1280.png, captioned in SCREENS_DIR/captions.jsonl.

import { test } from "@playwright/test";
import { appendFileSync } from "node:fs";
import { join } from "node:path";
import type { Core } from "./core.ts";
import { FLOWS, startFlowCore } from "./flows.ts";

const dir = process.env.SCREENS_DIR;

let core: Core | undefined;
test.afterEach(async () => {
  await core?.stop();
  core = undefined;
});

const themes = [
  ["mocha", "dark"],
  ["latte", "light"],
] as const;

for (const flow of FLOWS) {
  for (const [flavour, theme] of themes) {
    test(`AC-2: ${flow.title} (${flavour}, 1280px)`, async ({ page, context }) => {
      test.setTimeout(120_000);
      core = await startFlowCore(flow);
      await page.setViewportSize({ width: 1280, height: 800 });
      await page.addInitScript((t) => localStorage.setItem("rewynd.theme", t), theme);
      let n = 0;
      await flow.run({
        page,
        context,
        core,
        async reach(state, action, observed) {
          n++;
          test.info().annotations.push({ type: state, description: `${action} — ${observed}` });
          if (!dir) return;
          const file = `${flow.id}-${String(n).padStart(2, "0")}-${state}-${flavour}-1280.png`;
          await page.screenshot({ path: join(dir, file) });
          appendFileSync(join(dir, "captions.jsonl"), `${JSON.stringify({ file, flow: flow.id, state, theme: flavour, width: 1280, action, observed })}\n`);
        },
      });
    });
  }
}

// Module hooks that let Node run the dashboard's TypeScript tests in place: a .ts or .tsx file is
// transpiled by the pinned esbuild (types stripped, JSX for Preact) as it loads. Node 20 cannot
// strip types itself and Node 22 only can from 22.18, so the tests run the same way on every Node
// the root `pnpm run test` meets in CI (20, 22 and 24, on Linux, macOS and Windows).

import { readFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { transform } from "esbuild";

export async function load(url, context, nextLoad) {
  const { protocol, pathname } = new URL(url);
  if (protocol !== "file:" || !/\.tsx?$/.test(pathname)) return nextLoad(url, context);
  const file = fileURLToPath(url);
  const { code } = await transform(await readFile(file, "utf8"), {
    loader: pathname.endsWith(".tsx") ? "tsx" : "ts",
    format: "esm",
    target: "node20",
    jsx: "automatic",
    jsxImportSource: "preact",
    sourcefile: file,
    sourcemap: "inline",
  });
  return { format: "module", source: code, shortCircuit: true };
}

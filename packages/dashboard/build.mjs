// Builds the dashboard into core/internal/ui/static/, which the rewynd binary embeds (Technical
// Design §5.12, TD-07). The folder is deleted and written again from scratch:
//
//   index.html                  the shell: no inline script or style, so CSP script-src and
//                               style-src 'self' hold (NFR-005)
//   assets/app-<hash>.js        the bundled, minified application
//   assets/app-<hash>.css       its stylesheet
//   assets/<font>-<hash>.woff2  the self-hosted IBM Plex latin subsets (NFR-007)
//   manifest.json               every file with its size and SHA-256; the core's BuildID digests it
//
// The output is a pure function of the source, the lockfile and the pinned esbuild: no timestamps,
// no absolute paths, no licence comments (they are in THIRD_PARTY.md), and nothing derived from
// gzip, whose bytes differ between zlib builds. File names carry the first 8 base32 characters of
// the SHA-256 of their own bytes, not esbuild's [hash], which also mixes in each input's path and
// so would change with where a package manager put node_modules. So the same source gives
// byte-identical output on any machine, and CI fails when the committed folder differs from a
// rebuild (threat T16).
//
// Before it writes anything, the build sums the gzip sizes of the first load (HTML, JS, CSS and
// fonts) and fails above 350 KB (NFR-013, team decision dashboard-font-budget-decision), leaving
// the folder as it was.
//
// Usage: node build.mjs [--out <dir>]   (--out writes elsewhere, for checks; default: the core's static/)

import { createHash } from "node:crypto";
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import { basename, dirname, join, relative, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";
import { gzipSync } from "node:zlib";
import * as esbuild from "esbuild";

const pkgDir = dirname(fileURLToPath(import.meta.url));
const repoDir = resolve(pkgDir, "../..");
export const BUDGET_BYTES = 350_000; // 350 KB, decimal: the stricter reading

function parseArgs(argv) {
  const at = argv.indexOf("--out");
  if (at === -1) return { outDir: join(repoDir, "core", "internal", "ui", "static") };
  const value = argv[at + 1];
  if (!value) throw new Error("--out needs a directory");
  return { outDir: resolve(value) };
}

const page = (js, css) => `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>rewynd</title>
<link rel="stylesheet" href="/${css}">
<script type="module" src="/${js}"></script>
</head>
<body>
<div id="app"></div>
<noscript>The rewynd dashboard needs JavaScript. Read your recordings with rewynd tui, rewynd ls or rewynd show &lt;id&gt;.</noscript>
</body>
</html>
`;

/** build bundles the source and returns every file of the output folder, by path, in memory. */
async function build() {
  const result = await esbuild.build({
    absWorkingDir: pkgDir,
    entryPoints: [
      { in: "src/main.tsx", out: "app" },
      { in: "src/styles/app.css", out: "app" },
    ],
    outdir: "assets", // nothing is written: the files are named and written below
    write: false,
    entryNames: "[name]",
    assetNames: "[name]",
    loader: { ".woff2": "file" },
    bundle: true,
    minify: true,
    format: "esm",
    target: "es2022",
    jsx: "automatic",
    jsxImportSource: "preact",
    sourcemap: false,
    legalComments: "none",
    logLevel: "warning",
  });

  const built = new Map(result.outputFiles.map((f) => [basename(f.path), Buffer.from(f.contents)]));
  const appJS = built.get("app.js");
  const appCSS = built.get("app.css");
  if (!appJS || !appCSS) throw new Error(`esbuild wrote no app.js and app.css: ${[...built.keys()].join(", ")}`);

  // The fonts first, then the stylesheet that names them, then the script, which names no asset.
  const named = new Map();
  let css = appCSS.toString("utf8");
  for (const [name, bytes] of built) {
    if (name === "app.js" || name === "app.css") continue;
    const hashed = contentName(name, bytes);
    if (!css.includes(`url("./${name}")`)) throw new Error(`app.css does not reach ${name} as url("./${name}")`);
    css = css.replaceAll(`url("./${name}")`, `url("./${hashed}")`);
    named.set(`assets/${hashed}`, bytes);
  }
  const cssBytes = Buffer.from(css, "utf8");
  const js = `assets/${contentName("app.js", appJS)}`;
  const cssPath = `assets/${contentName("app.css", cssBytes)}`;
  named.set(js, appJS);
  named.set(cssPath, cssBytes);

  named.set("index.html", Buffer.from(page(js, cssPath), "utf8"));

  const files = new Map([...named].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)));
  const listed = [...files].map(([path, bytes]) => ({ path, bytes: bytes.length, sha256: createHash("sha256").update(bytes).digest("hex") }));
  const manifest = { entry: { html: "index.html", js, css: cssPath }, files: listed };
  files.set("manifest.json", Buffer.from(JSON.stringify(manifest, null, 2) + "\n", "utf8"));
  return files;
}

/** write replaces outDir with files. */
function write(outDir, files) {
  // Never delete a folder that holds the source or the repository.
  if (pkgDir === outDir || pkgDir.startsWith(outDir + sep) || repoDir === outDir) {
    throw new Error(`refusing to delete ${outDir}: it holds the dashboard's source`);
  }
  rmSync(outDir, { recursive: true, force: true });
  mkdirSync(join(outDir, "assets"), { recursive: true });
  for (const [path, bytes] of files) writeFileSync(join(outDir, path), bytes);
}

const BASE32 = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";

/** contentName names a file by its bytes: "app.js" becomes "app-<8 base32 characters of its SHA-256>.js". */
export function contentName(name, bytes) {
  const digest = createHash("sha256").update(bytes).digest();
  let bits = 0n;
  for (const b of digest.subarray(0, 5)) bits = (bits << 8n) | BigInt(b);
  let hash = "";
  for (let i = 7; i >= 0; i--) hash += BASE32[Number((bits >> BigInt(i * 5)) & 31n)];
  const dot = name.indexOf(".");
  return `${name.slice(0, dot)}-${hash}${name.slice(dot)}`;
}

/** firstLoad sums the gzip size of what the browser fetches for the shell (HTML, JS, CSS and fonts), from files by path. */
export function firstLoad(files) {
  const rows = [...files]
    .filter(([path]) => /\.(html|js|css|woff2)$/.test(path))
    .map(([path, bytes]) => ({ path, bytes: bytes.length, gzip: gzipSync(bytes).length }));
  const sum = (match) => rows.filter((r) => match.test(r.path)).reduce((n, r) => n + r.gzip, 0);
  return {
    rows,
    total: sum(/./),
    plexSans: sum(/ibm-plex-sans-/),
    plexMono: sum(/ibm-plex-mono-/),
  };
}

const kb = (n) => `${(n / 1000).toFixed(1)} KB`;

async function main() {
  const { outDir } = parseArgs(process.argv.slice(2));
  const files = await build();
  const load = firstLoad(files);
  for (const r of load.rows) console.log(`  ${r.path.padEnd(52)} ${String(r.bytes).padStart(7)} B  gzip ${String(r.gzip).padStart(7)} B`);
  console.log(
    `first load, gzip (HTML + JS + CSS + fonts): ${load.total} bytes (${kb(load.total)}) of ${BUDGET_BYTES} (${kb(BUDGET_BYTES)}); ` +
      `IBM Plex Sans ${kb(load.plexSans)}, IBM Plex Mono ${kb(load.plexMono)}`,
  );
  if (load.total > BUDGET_BYTES) {
    const withoutSans = load.total - load.plexSans;
    console.error(
      `rewynd dashboard: the first load is over its ${kb(BUDGET_BYTES)} budget (NFR-013).` +
        (withoutSans <= BUDGET_BYTES
          ? ` IBM Plex Sans pushes it over: per the team's font-budget decision, remove its @font-face rules and files and fall back to the system sans stack, keeping IBM Plex Mono (${kb(withoutSans)} without it).`
          : ` It is over even without IBM Plex Sans (${kb(withoutSans)}).`) +
        " Nothing was written.",
    );
    process.exit(1);
  }
  write(outDir, files);
  console.log(`rewynd dashboard: wrote ${files.size} files to ${relative(repoDir, outDir).split(sep).join("/") || outDir}/`);
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main().catch((err) => {
    console.error(`rewynd dashboard: build failed: ${err.message}`);
    process.exit(1);
  });
}

// Fails when the code embedded in the rewynd binary changes without THIRD_PARTY.md changing with it
// (NFR-018). The embedded code is every runtime dependency in package.json and everything those
// depend on, as installed from the frozen lockfile; the embedded fonts are the woff2 files in
// src/fonts/. THIRD_PARTY.md must list exactly those packages, each with its installed version and
// licence, and name every font file.
//
// Usage: node scripts/check-third-party.mjs   (after pnpm install)

import { existsSync, readdirSync, readFileSync, realpathSync } from "node:fs";
import { basename, dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

// manifestOf finds the package.json of name as Node resolves it from dir, reading node_modules
// directly because a package's exports need not expose its package.json.
function manifestOf(name, dir) {
  for (let d = dir; ; d = dirname(d)) {
    if (basename(d) !== "node_modules") {
      const candidate = join(d, "node_modules", name, "package.json");
      if (existsSync(candidate)) return realpathSync(candidate);
    }
    if (dirname(d) === d) throw new Error(`${name} is not installed under ${dir}`);
  }
}

/** embeddedPackages walks the runtime dependencies from pkgDir: [{name, version, license}], sorted. */
export function embeddedPackages(pkgDir) {
  const found = new Map();
  const visit = (fromDir, deps) => {
    for (const name of Object.keys(deps ?? {})) {
      const manifestPath = manifestOf(name, fromDir);
      const manifest = JSON.parse(readFileSync(manifestPath, "utf8"));
      const key = `${manifest.name}@${manifest.version}`;
      if (found.has(key)) continue;
      found.set(key, { name: manifest.name, version: manifest.version, license: manifest.license ?? "UNKNOWN" });
      visit(dirname(manifestPath), manifest.dependencies);
    }
  };
  visit(pkgDir, JSON.parse(readFileSync(join(pkgDir, "package.json"), "utf8")).dependencies);
  return [...found.values()].sort((a, b) => a.name.localeCompare(b.name));
}

/** listedPackages reads the inventory table's rows: | name | version | licence | … |. */
export function listedPackages(markdown) {
  const rows = [];
  for (const line of markdown.split(/\r?\n/)) {
    const m = /^\|\s*`?([@a-z0-9][\w.\/-]*)`?\s*\|\s*([0-9][\w.+-]*)\s*\|\s*([\w.+-]+)\s*\|/i.exec(line);
    if (m) rows.push({ name: m[1], version: m[2], license: m[3] });
  }
  return rows.sort((a, b) => a.name.localeCompare(b.name));
}

/** compareInventory names every difference between what is embedded and what THIRD_PARTY.md lists. */
export function compareInventory(embedded, listed, fonts, markdown) {
  const problems = [];
  const key = (p) => `${p.name}@${p.version} (${p.license})`;
  const listedKeys = new Set(listed.map(key));
  const embeddedKeys = new Set(embedded.map(key));
  for (const p of embedded) if (!listedKeys.has(key(p))) problems.push(`embedded but not listed: ${key(p)}`);
  for (const p of listed) if (!embeddedKeys.has(key(p))) problems.push(`listed but not embedded: ${key(p)}`);
  for (const f of fonts) if (!markdown.includes(f)) problems.push(`font file not listed: ${f}`);
  return problems;
}

function main() {
  const pkgDir = resolve(dirname(fileURLToPath(import.meta.url)), "..");
  const markdown = readFileSync(join(pkgDir, "THIRD_PARTY.md"), "utf8");
  let embedded;
  try {
    embedded = embeddedPackages(pkgDir);
  } catch (err) {
    console.error(`rewynd dashboard: cannot read the installed dependencies (run pnpm install first): ${err.message}`);
    process.exit(1);
  }
  const fonts = readdirSync(join(pkgDir, "src", "fonts")).filter((f) => f.endsWith(".woff2")).sort();
  const problems = compareInventory(embedded, listedPackages(markdown), fonts, markdown);
  if (problems.length > 0) {
    for (const p of problems) console.error(`THIRD_PARTY.md: ${p}`);
    console.error("rewynd dashboard: the embedded dependencies changed without THIRD_PARTY.md; update it with each package's version and licence (NFR-018).");
    process.exit(1);
  }
  console.log(`rewynd dashboard: THIRD_PARTY.md lists the ${embedded.length} embedded packages (${embedded.map((p) => `${p.name}@${p.version}`).join(", ")}) and ${fonts.length} fonts.`);
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main();

// Fails when the dashboard's source holds a way to turn text into markup, code, styles or a
// navigation (NFR-005, threat T5). Recorded data is attacker-controlled, so it may reach the DOM only
// as JSX text children or as title and aria-* values, which Preact escapes. Every sink below is
// refused anywhere under src/, comments included, whatever its argument:
//
//   dangerouslySetInnerHTML, innerHTML, outerHTML, insertAdjacentHTML, document.write, eval,
//   new Function, string style attributes (positioning goes through the CSSOM: el.style.width),
//   and href or src built from an expression, which is how a recorded URL would become a link
//   (recorded URLs render as text; the app's own routes navigate with route(), not links).
//
// One assignment is allowed, once: in the file that saves downloads (BLOB_HELPER), an anchor may
// point at a blob: URL the page minted from bytes the core sent, written exactly as BLOB_HREF matches
// (REQ-051's Download HTML). The same line in any other file, a second one there, or any other
// assignment there is still refused.
//
// Usage: node scripts/check-sinks.mjs [dir]   (default: src/)

import { readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join, relative, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";

export const SINKS = [
  { name: "dangerouslySetInnerHTML", re: /dangerouslySetInnerHTML/ },
  { name: "innerHTML", re: /\binnerHTML\b/ },
  { name: "outerHTML", re: /\bouterHTML\b/ },
  { name: "insertAdjacentHTML", re: /\binsertAdjacentHTML\b/ },
  { name: "document.write", re: /\bdocument\s*\.\s*write(?:ln)?\b/ },
  { name: "eval", re: /\beval\s*\(/ },
  { name: "new Function", re: /\bFunction\s*\(/ },
  { name: "string timer code", re: /\bset(?:Timeout|Interval)\s*\(\s*["'`]/ },
  { name: "HTML parser", re: /\b(?:DOMParser|createContextualFragment)\b/ },
  { name: "string style attribute", re: /\bstyle\s*=\s*(?:["'`]|\{\s*(?!\{))/ },
  { name: "string style attribute", re: /\bsetAttribute\s*\(\s*["'`]style["'`]|\bcssText\b|\.style\s*=(?!=)/ },
  { name: "recorded href or src", re: /\b(?:href|src|srcset|srcdoc|formAction|xlinkHref)\s*=\s*\{/ },
  { name: "recorded href or src", re: /\bsetAttribute\s*\(\s*["'`](?:href|src|srcset|srcdoc|xlink:href)["'`]/ },
  { name: "recorded href or src", re: /\.(?:href|src|srcset|srcdoc)\s*=(?!=)/ },
];

/** The file, relative to src/ with "/" separators, that may point one anchor at a blob: URL. */
export const BLOB_HELPER = "logic/download.ts";
/** The one allowed assignment: an anchor's href set straight from URL.createObjectURL. */
const BLOB_HREF = /^\s*\w+\.href\s*=\s*URL\.createObjectURL\(\s*\w+\s*\);\s*$/;

const CODE = /\.(?:[cm]?js|jsx|ts|tsx)$/;

/** findSinks returns every forbidden sink in text, by line; file is its path relative to src/. */
export function findSinks(text, file = "") {
  const found = [];
  let blobAllowed = file === BLOB_HELPER;
  text.split(/\r?\n/).forEach((line, i) => {
    const allowed = blobAllowed && BLOB_HREF.test(line);
    if (allowed) blobAllowed = false;
    for (const { name, re } of SINKS) {
      if (re.test(line) && !(allowed && name === "recorded href or src")) found.push({ line: i + 1, name, text: line.trim() });
    }
  });
  return found;
}

function codeFiles(dir) {
  return readdirSync(dir)
    .sort()
    .flatMap((name) => {
      const path = join(dir, name);
      return statSync(path).isDirectory() ? codeFiles(path) : CODE.test(name) ? [path] : [];
    });
}

function main() {
  const pkgDir = resolve(dirname(fileURLToPath(import.meta.url)), "..");
  const dir = resolve(process.argv[2] ?? join(pkgDir, "src"));
  const files = codeFiles(dir);
  let count = 0;
  for (const file of files) {
    for (const s of findSinks(readFileSync(file, "utf8"), relative(dir, file).split(sep).join("/"))) {
      count++;
      console.error(`${relative(process.cwd(), file)}:${s.line}: forbidden sink (${s.name}): ${s.text}`);
    }
  }
  if (count > 0) {
    console.error(`rewynd dashboard: ${count} forbidden sink(s) in ${relative(process.cwd(), dir) || "."}; render recorded data as text (NFR-005).`);
    process.exit(1);
  }
  console.log(`rewynd dashboard: no forbidden sinks in ${files.length} source files.`);
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main();

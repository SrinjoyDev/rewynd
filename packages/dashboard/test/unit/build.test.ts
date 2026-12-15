// The build (AC-1, AC-5): the same source gives the same bytes, the committed
// core/internal/ui/static/ is exactly that build, the shell holds no inline script or style, and the
// first load stays within its 350 KB gzip budget. Run on every OS and Node version of the CI's test
// cells, the drift check doubles as proof that the output does not depend on the machine.

import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdtempSync, readdirSync, readFileSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, describe, test } from "node:test";
import { fileURLToPath } from "node:url";
import { BUDGET_BYTES, contentName, firstLoad } from "../../build.mjs";

const pkgDir = resolve(fileURLToPath(import.meta.url), "../../..");
const committed = resolve(pkgDir, "../../core/internal/ui/static");

function tree(dir: string, prefix = ""): Map<string, Buffer> {
  const files = new Map<string, Buffer>();
  for (const name of readdirSync(join(dir, prefix)).sort()) {
    const path = prefix ? `${prefix}/${name}` : name;
    if (statSync(join(dir, path)).isDirectory()) for (const [p, b] of tree(dir, path)) files.set(p, b);
    else files.set(path, readFileSync(join(dir, path)));
  }
  return files;
}

const sha = (b: Buffer) => createHash("sha256").update(b).digest("hex");

let scratch: string;
let first: string;
let second: string;
let log: string;

before(() => {
  scratch = mkdtempSync(join(tmpdir(), "rewynd dashboard build "));
  first = join(scratch, "one");
  second = join(scratch, "two", "static");
  log = execFileSync(process.execPath, ["build.mjs", "--out", first], { cwd: pkgDir, encoding: "utf8" });
  execFileSync(process.execPath, ["build.mjs", "--out", second], { cwd: pkgDir, encoding: "utf8" });
});

after(() => rmSync(scratch, { recursive: true, force: true }));

describe("the dashboard build", () => {
  test("two builds of the same source are byte-identical", () => {
    const a = tree(first);
    const b = tree(second);
    assert.deepEqual([...a.keys()], [...b.keys()]);
    for (const [path, bytes] of a) assert.equal(sha(bytes), sha(b.get(path)!), path);
  });

  test("the committed core/internal/ui/static is exactly this build (else: pnpm --filter @rewynd/dashboard build)", () => {
    const built = tree(first);
    const inRepo = tree(committed);
    assert.deepEqual([...inRepo.keys()], [...built.keys()], "the same files");
    for (const [path, bytes] of built) assert.equal(sha(inRepo.get(path)!), sha(bytes), `${path} differs from its build`);
  });

  test("it writes index.html, hashed app-*.js and app-*.css, the four fonts and a manifest", () => {
    const files = [...tree(first).keys()];
    assert.ok(files.includes("index.html"));
    assert.ok(files.includes("manifest.json"));
    assert.equal(files.filter((f) => /^assets\/app-[A-Z2-7]{8}\.js$/.test(f)).length, 1, files.join(" "));
    assert.equal(files.filter((f) => /^assets\/app-[A-Z2-7]{8}\.css$/.test(f)).length, 1, files.join(" "));
    for (const face of ["sans-latin-400", "sans-latin-600", "mono-latin-400", "mono-latin-500"]) {
      assert.equal(files.filter((f) => new RegExp(`^assets/ibm-plex-${face}-normal-[A-Z2-7]{8}\\.woff2$`).test(f)).length, 1, face);
    }
  });

  test("each asset is named by its own bytes: the first 8 base32 characters of its SHA-256", () => {
    const assets = [...tree(first)].filter(([p]) => p.startsWith("assets/"));
    assert.equal(assets.length, 6);
    for (const [path, bytes] of assets) {
      const plain = path.slice("assets/".length).replace(/-[A-Z2-7]{8}\./, ".");
      assert.equal(`assets/${contentName(plain, bytes)}`, path);
    }
    assert.equal(contentName("app.js", Buffer.from("")), "app-4OYMIQUY.js", "SHA-256 of nothing is e3b0c442…");
  });

  test("index.html loads the hashed files from /assets/ and holds no inline script, style or handler", () => {
    const files = tree(first);
    const html = files.get("index.html")!.toString("utf8");
    assert.ok(!/<script(?:\s[^>]*)?>[^<]|<style|\sstyle=|\son[a-z]+=/i.test(html), html);
    const js = /<script type="module" src="\/(assets\/app-[A-Z2-7]{8}\.js)"><\/script>/.exec(html)?.[1];
    const css = /<link rel="stylesheet" href="\/(assets\/app-[A-Z2-7]{8}\.css)">/.exec(html)?.[1];
    assert.ok(js && files.has(js), "the script it names exists");
    assert.ok(css && files.has(css), "the stylesheet it names exists");
    assert.ok(!/(?:https?:)?\/\/[a-z]/i.test(html.replace("<!doctype html>", "")), "nothing from another origin");
  });

  test("the manifest names every file with its size and SHA-256", () => {
    const files = tree(first);
    const manifest = JSON.parse(files.get("manifest.json")!.toString("utf8")) as { files: { path: string; bytes: number; sha256: string }[] };
    assert.deepEqual(
      manifest.files.map((f) => f.path),
      [...files.keys()].filter((p) => p !== "manifest.json"),
    );
    for (const f of manifest.files) {
      assert.equal(f.bytes, files.get(f.path)!.length, f.path);
      assert.equal(f.sha256, sha(files.get(f.path)!), f.path);
    }
  });

  test("the stylesheet reaches its fonts beside it, never on another origin", () => {
    const files = tree(first);
    const css = [...files].find(([p]) => p.endsWith(".css"))![1].toString("utf8");
    const urls = [...css.matchAll(/url\(([^)]*)\)/g)].map((m) => m[1]!.replace(/["']/g, ""));
    assert.equal(urls.length, 4);
    for (const u of urls) assert.ok(files.has(`assets/${u.replace(/^\.\//, "")}`), u);
  });

  test("the first load is within its 350 KB gzip budget, and the build prints the figure", (t) => {
    const load = firstLoad(tree(first));
    t.diagnostic(`first load gzip: ${load.total} bytes (Plex Sans ${load.plexSans}, Plex Mono ${load.plexMono}); budget ${BUDGET_BYTES}`);
    assert.equal(BUDGET_BYTES, 350_000);
    assert.ok(load.total <= BUDGET_BYTES, `${load.total} > ${BUDGET_BYTES}`);
    assert.ok(load.plexSans > 0 && load.plexMono > 0, "both Plex faces are counted");
    assert.match(log, new RegExp(`first load, gzip \\(HTML \\+ JS \\+ CSS \\+ fonts\\): ${load.total} bytes`));
  });
});

// The CI checks of AC-4: the forbidden-sink scan refuses every way recorded data could become
// markup, code, a style or a link, and the THIRD_PARTY.md inventory check refuses a change to the
// embedded packages that the inventory does not record.

import assert from "node:assert/strict";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative, resolve, sep } from "node:path";
import { describe, test } from "node:test";
import { fileURLToPath } from "node:url";
import { BLOB_HELPER, findSinks } from "../../scripts/check-sinks.mjs";
import { compareInventory, embeddedPackages, listedPackages } from "../../scripts/check-third-party.mjs";

const pkgDir = resolve(fileURLToPath(import.meta.url), "../../..");

function sources(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    return statSync(path).isDirectory() ? sources(path) : /\.(tsx?|m?js)$/.test(name) ? [path] : [];
  });
}

describe("the forbidden-sink scan", () => {
  const forbidden: [string, string][] = [
    ["dangerouslySetInnerHTML", "<div dangerouslySetInnerHTML={{ __html: body }} />"],
    ["innerHTML", "el.innerHTML = log.message;"],
    ["outerHTML", "node.outerHTML = html;"],
    ["insertAdjacentHTML", 'el.insertAdjacentHTML("beforeend", row);'],
    ["document.write", "document.write(path);"],
    ["document.write", "document . writeln(x)"],
    ["eval", "eval(code)"],
    ["eval", "window.eval(code)"],
    ["new Function", 'const f = new Function("return " + expr);'],
    ["new Function", "Function(body)()"],
    ["string timer code", 'setTimeout("refresh()", 10)'],
    ["HTML parser", "new DOMParser().parseFromString(body, 'text/html')"],
    ["HTML parser", "range.createContextualFragment(body)"],
    ["string style attribute", '<i style="width: 50%" />'],
    ["string style attribute", "<i style={`width: ${pct}%`} />"],
    ["string style attribute", "<i style={css} />"],
    ["string style attribute", "el.setAttribute('style', css)"],
    ["string style attribute", "el.style.cssText = css"],
    ["string style attribute", "el.style = css"],
    ["recorded href or src", "<a href={outbound.url}>{outbound.url}</a>"],
    ["recorded href or src", "<img src={attrs.avatar} />"],
    ["recorded href or src", 'a.setAttribute("href", url)'],
    ["recorded href or src", "link.href = url"],
    ["recorded href or src", "img.src = url"],
  ];
  for (const [name, line] of forbidden) {
    test(`refuses ${name}: ${line}`, () => {
      assert.ok(
        findSinks(`const ok = 1;\n${line}\n`).some((s: { name: string; line: number }) => s.name === name && s.line === 2),
        `${JSON.stringify(line)} was not reported as ${name}`,
      );
    });
  }

  test("allows text, CSSOM properties and the app's own literal routes", () => {
    for (const line of [
      "<span class=\"v\">{meta.db_path}</span>",
      "<span title={meta.db_path}>db</span>",
      "<span aria-label={`Connection: ${text}`} />",
      "fill.current.style.width = `${pct}%`;",
      "<i style={{ width: '10%' }} />",
      '<a href="/load">Load</a>',
      'root.setAttribute("data-theme", p)',
      "if (a == b && x.src === y) {}",
      "const retrieval = evaluate(x);",
      "isFunction(x)",
    ]) {
      assert.deepEqual(findSinks(line), [], line);
    }
  });

  // REWYND-023 (Theo's ruling of 29 Oct): Download HTML saves the core's bytes through one helper,
  // whose anchor may point at a blob: URL the page minted itself, once, and nowhere else.
  describe("the one blob: URL anchor of the download helper", () => {
    const allowed = "  a.href = URL.createObjectURL(blob);";
    const reported = (text: string, file: string) => findSinks(text, file).filter((s: { name: string }) => s.name === "recorded href or src");

    test("is allowed in the helper", () => {
      assert.equal(BLOB_HELPER, "logic/download.ts");
      assert.deepEqual(findSinks(`const a = document.createElement("a");\n${allowed}\n`, BLOB_HELPER), []);
    });

    test("the same line in any other file is refused", () => {
      for (const file of ["", "views/Detail/Actions.tsx", "components/download.ts", "logic/download.tsx"]) {
        assert.equal(reported(`${allowed}\n`, file).length, 1, file);
      }
    });

    test("any other href in the helper is refused, a second blob: anchor included", () => {
      assert.equal(reported("a.href = x;\n", BLOB_HELPER).length, 1);
      assert.equal(reported(`a.href = url;\n${allowed}\n`, BLOB_HELPER).length, 1);
      assert.deepEqual(
        reported(`${allowed}\n${allowed}\n`, BLOB_HELPER).map((s: { line: number }) => s.line),
        [2],
      );
      assert.equal(reported("a.href = URL.createObjectURL(blob) + location.hash;\n", BLOB_HELPER).length, 1);
      assert.equal(reported('a.setAttribute("href", URL.createObjectURL(blob));\n', BLOB_HELPER).length, 1);
    });
  });

  test("the dashboard's source holds none", () => {
    const src = join(pkgDir, "src");
    const files = sources(src);
    assert.ok(files.length >= 8);
    for (const file of files) assert.deepEqual(findSinks(readFileSync(file, "utf8"), relative(src, file).split(sep).join("/")), [], file);
  });
});

describe("the THIRD_PARTY.md inventory", () => {
  const embedded = [
    { name: "preact", version: "10.29.8", license: "MIT" },
    { name: "preact-iso", version: "2.12.2", license: "MIT" },
  ];
  const md = "| Package | Version | Licence |\n| --- | --- | --- |\n| preact | 10.29.8 | MIT |\n| preact-iso | 2.12.2 | MIT |\n\nfont.woff2\n";

  test("passes when it lists exactly what is embedded", () => {
    assert.deepEqual(compareInventory(embedded, listedPackages(md), ["font.woff2"], md), []);
  });

  test("fails when a runtime package is added, bumped or removed without it", () => {
    const added = [...embedded, { name: "left-pad", version: "1.3.0", license: "WTFPL" }];
    assert.deepEqual(compareInventory(added, listedPackages(md), [], md), ["embedded but not listed: left-pad@1.3.0 (WTFPL)"]);
    const bumped = [{ ...embedded[0]!, version: "10.30.0" }, embedded[1]!];
    assert.deepEqual(compareInventory(bumped, listedPackages(md), [], md), [
      "embedded but not listed: preact@10.30.0 (MIT)",
      "listed but not embedded: preact@10.29.8 (MIT)",
    ]);
    assert.deepEqual(compareInventory([embedded[0]!], listedPackages(md), [], md), ["listed but not embedded: preact-iso@2.12.2 (MIT)"]);
  });

  test("fails when an embedded font is not named", () => {
    assert.deepEqual(compareInventory(embedded, listedPackages(md), ["other.woff2"], md), ["font file not listed: other.woff2"]);
  });

  test("the dashboard's THIRD_PARTY.md matches its installed runtime dependencies", () => {
    const markdown = readFileSync(join(pkgDir, "THIRD_PARTY.md"), "utf8");
    const fonts = readdirSync(join(pkgDir, "src", "fonts")).filter((f) => f.endsWith(".woff2"));
    const installed = embeddedPackages(pkgDir);
    assert.deepEqual(
      installed.map((p: { name: string }) => p.name),
      ["@preact/signals", "@preact/signals-core", "preact", "preact-iso"],
    );
    assert.deepEqual(compareInventory(installed, listedPackages(markdown), fonts, markdown), []);
  });
});

// The design language's tokens, measured (AC-3, AC-8, NFR-014, NFR-015): both themes hold exactly
// the values the design language tables, every text token reads at 4.5:1 or better on every surface
// in both, overlay0 (#6c7086) is never text, every control has the 2 px peach focus ring, and motion
// stops under prefers-reduced-motion.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, test } from "node:test";
import { fileURLToPath } from "node:url";

const styles = resolve(fileURLToPath(import.meta.url), "../../../src/styles");
const tokensCSS = readFileSync(resolve(styles, "tokens.css"), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
const appCSS = readFileSync(resolve(styles, "app.css"), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");

type Theme = "latte" | "mocha";

// Every light-dark(<Latte>, <Mocha>) colour token, by theme.
const colours: Record<Theme, Map<string, string>> = { latte: new Map(), mocha: new Map() };
for (const m of tokensCSS.matchAll(/(--[\w-]+)\s*:\s*light-dark\(\s*(#[0-9a-f]{6}|rgba\([^)]*\))\s*,\s*(#[0-9a-f]{6}|rgba\([^)]*\))\s*\)/gi)) {
  colours.latte.set(m[1]!, m[2]!.toLowerCase());
  colours.mocha.set(m[1]!, m[3]!.toLowerCase());
}

// The design language v1 tables (Catppuccin Mocha; AA-adjusted Latte), plus the prototype's extras.
const table: Record<Theme, Record<string, string>> = {
  mocha: {
    "--bg": "#11111b", "--panel": "#181825", "--raised": "#1e1e2e", "--hover": "#232336", "--sel": "#2a2b40",
    "--line": "#313244", "--line-strong": "#6c7086", "--text": "#cdd6f4", "--text-2": "#bac2de", "--muted": "#a6adc8",
    "--faint": "#9399b2", "--ok": "#a6e3a1", "--warn": "#f9e2af", "--err": "#f38ba8", "--info": "#89b4fa",
    "--mauve": "#cba6f7", "--link": "#74c7ec", "--accent": "#fab387", "--accent-ink": "#11111b", "--accent-hover": "#fcc6a2",
    "--focus": "#fab387", "--bar-a": "#89b4fa", "--bar-b": "#74c7ec",
  },
  latte: {
    "--bg": "#e6e9ef", "--panel": "#eff1f5", "--raised": "#f6f7fa", "--hover": "#e3e6ee", "--sel": "#dce0ea",
    "--line": "#ccd0da", "--line-strong": "#7c7f93", "--text": "#4c4f69", "--text-2": "#4c4f69", "--muted": "#5c5f77",
    "--faint": "#5f6279", "--ok": "#2a6f1b", "--warn": "#8a5600", "--err": "#b00d30", "--info": "#1a55cc",
    "--mauve": "#7027d1", "--link": "#0f6b80", "--accent": "#b5440a", "--accent-ink": "#f6f7fa", "--accent-hover": "#9c3a08",
    "--focus": "#b5440a", "--bar-a": "#1a55cc", "--bar-b": "#0f6b80",
  },
};

const surfaces = ["--bg", "--panel", "--raised", "--hover", "--sel"];
const textTokens = ["--text", "--text-2", "--muted", "--faint", "--ok", "--warn", "--err", "--info", "--mauve", "--link"];

function luminance(hex: string): number {
  const [r, g, b] = [1, 3, 5].map((i) => {
    const c = parseInt(hex.slice(i, i + 2), 16) / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  }) as [number, number, number];
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

/** contrast is the WCAG 2.2 contrast ratio of two colours. */
function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x) as [number, number];
  return (hi + 0.05) / (lo + 0.05);
}

const colour = (theme: Theme, token: string) => {
  const v = colours[theme].get(token);
  assert.ok(v, `${token} has no ${theme} value`);
  return v;
};

describe("design tokens", () => {
  for (const theme of ["mocha", "latte"] as const) {
    test(`${theme}: every colour is exactly as the design language tables it`, () => {
      for (const [token, hex] of Object.entries(table[theme])) assert.equal(colour(theme, token), hex, `${theme} ${token}`);
    });

    test(`${theme}: every text token reads at 4.5:1 or better on every surface`, (t) => {
      const lowest: string[] = [];
      for (const fg of textTokens) {
        const ratios = surfaces.map((bg) => contrast(colour(theme, fg), colour(theme, bg)));
        for (const [i, r] of ratios.entries()) assert.ok(r >= 4.5, `${theme} ${fg} on ${surfaces[i]}: ${r.toFixed(2)}:1`);
        lowest.push(`${fg} ${Math.min(...ratios).toFixed(2)}`);
      }
      t.diagnostic(`${theme} lowest ratios: ${lowest.join(", ")}`);
    });

    test(`${theme}: the primary action's text, the focus ring and control borders stand out`, () => {
      assert.ok(contrast(colour(theme, "--accent-ink"), colour(theme, "--accent")) >= 4.5, "text on the primary action");
      for (const bg of ["--bg", "--panel", "--raised"]) {
        assert.ok(contrast(colour(theme, "--focus"), colour(theme, bg)) >= 3, `focus ring on ${bg}`);
        assert.ok(contrast(colour(theme, "--line-strong"), colour(theme, bg)) >= 3, `control border on ${bg}`);
      }
    });
  }

  test("overlay0 (#6c7086) is never a text colour", () => {
    for (const token of textTokens) assert.notEqual(colour("mocha", token), "#6c7086", token);
    assert.ok(!/#6c7086/i.test(appCSS), "app.css names no colour itself");
    const textColours = [...appCSS.matchAll(/(?:^|[;{\s])color\s*:\s*([^;}]+)/g)].map((m) => m[1]!.trim());
    assert.ok(textColours.length > 10);
    for (const value of textColours) {
      const ok = /^(currentColor|inherit|transparent)$/.test(value) || [...textTokens, "--accent", "--accent-ink"].some((t) => value === `var(${t})`);
      assert.ok(ok, `color: ${value} is not a text token`);
    }
  });

  test("the system's colour scheme applies until data-theme pins one", () => {
    assert.match(tokensCSS, /:root\s*\{[^}]*color-scheme:\s*light dark/);
    assert.match(tokensCSS, /:root\[data-theme="dark"\]\s*\{\s*color-scheme:\s*dark;?\s*\}/);
    assert.match(tokensCSS, /:root\[data-theme="light"\]\s*\{\s*color-scheme:\s*light;?\s*\}/);
  });

  test("spacing is on a 4 px grid, and the radii are 10, 6 and 3", () => {
    const spaces = [...tokensCSS.matchAll(/--s\d+\s*:\s*(\d+)px/g)].map((m) => Number(m[1]));
    assert.deepEqual(spaces, [4, 8, 12, 16, 20, 24, 32, 48]);
    for (const [name, px] of [["--r-panel", 10], ["--r-ctl", 6], ["--r-bar", 3]] as const) assert.match(tokensCSS, new RegExp(`${name}\\s*:\\s*${px}px`));
  });

  test("the fonts are IBM Plex Sans 400/600 and Plex Mono 400/500, served by the core, with system fallbacks", () => {
    const faces = [...tokensCSS.matchAll(/@font-face\s*\{([^}]*)\}/g)].map((m) => m[1]!);
    const described = faces.map((f) => `${/font-family:\s*"([^"]+)"/.exec(f)?.[1]} ${/font-weight:\s*(\d+)/.exec(f)?.[1]} ${/src:\s*url\("([^"]+)"\)/.exec(f)?.[1]}`);
    assert.deepEqual(described, [
      "IBM Plex Sans 400 ../fonts/ibm-plex-sans-latin-400-normal.woff2",
      "IBM Plex Sans 600 ../fonts/ibm-plex-sans-latin-600-normal.woff2",
      "IBM Plex Mono 400 ../fonts/ibm-plex-mono-latin-400-normal.woff2",
      "IBM Plex Mono 500 ../fonts/ibm-plex-mono-latin-500-normal.woff2",
    ]);
    assert.ok(!/url\(\s*["']?(?:https?:)?\/\//i.test(tokensCSS + appCSS), "no font or image is loaded from another origin");
    assert.match(tokensCSS, /--font-sans:\s*"IBM Plex Sans",\s*ui-sans-serif,\s*system-ui/);
    assert.match(tokensCSS, /--font-mono:\s*"IBM Plex Mono",\s*ui-monospace/);
    assert.match(appCSS, /\.num\s*\{\s*font-variant-numeric:\s*tabular-nums/);
  });
});

describe("controls and motion", () => {
  test("every focused control shows a 2 px peach ring 2 px outside it, and nothing removes it", () => {
    assert.match(appCSS, /:focus-visible\s*\{\s*outline:\s*2px solid var\(--focus\);\s*outline-offset:\s*2px;?\s*\}/);
    assert.ok(!/outline\s*:\s*(none|0)\b/.test(appCSS), "no rule removes the focus outline");
  });

  test("transitions last 150 ms, touch only colour, opacity and transform, and stop under reduced motion", () => {
    assert.match(tokensCSS, /--ease:\s*150ms/);
    const transitions = [...appCSS.matchAll(/transition\s*:\s*([^;]+);/g)].map((m) => m[1]!.trim()).filter((v) => v !== "none !important");
    assert.ok(transitions.length > 0);
    for (const value of transitions) {
      for (const part of value.split(",")) {
        assert.match(part.trim(), /^(background-color|color|opacity|transform) var\(--ease\)$/, `transition: ${value}`);
      }
    }
    const reduced = /@media \(prefers-reduced-motion: reduce\)\s*\{([\s\S]*)\}\s*$/.exec(appCSS.trim());
    assert.ok(reduced, "a prefers-reduced-motion block ends app.css");
    assert.match(reduced[1]!, /transition:\s*none !important/);
    assert.match(reduced[1]!, /animation:\s*none !important/);
  });

  test("the layout is designed down to 1024 px", () => {
    assert.match(appCSS, /\.frame\s*\{[^}]*min-width:\s*1024px/);
    assert.match(appCSS, /@media \(max-width: 1279px\)/);
  });
});

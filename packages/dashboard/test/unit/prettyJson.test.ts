// Pretty-printing a recorded JSON body (REWYND-022 AC-5; REQ-029 criterion 2, Technical Design §5.9):
// format() re-indents the body's own tokens with two spaces, laid out as JSON.stringify(value, null,
// 2) lays a value out, but never parses a number or a string: integers beyond 2^53, exponents, a
// number's own spelling, escapes and unicode, duplicate keys and key order stay exactly as recorded.
// Empty containers stay on one line, any JSON whitespace reads the same, deep nesting cannot
// overflow the stack, and anything that is not one JSON value (a body the shim cut at 16 KB
// included) is null, so the page shows it raw.

import assert from "node:assert/strict";
import { describe, test } from "node:test";
import { format } from "../../src/logic/prettyJson.ts";

/** What JSON.stringify lays out, for text that round-trips through JSON.parse unchanged. */
const stringify = (raw: string) => JSON.stringify(JSON.parse(raw), null, 2);

describe("REWYND-022 AC-5: prettyJson.format", () => {
  test("lays a value out as JSON.stringify(value, null, 2) does: nested objects and arrays, every scalar", () => {
    for (const raw of [
      '{"user_id":7,"items":[{"sku":"A-1","qty":2},{"sku":"B-2","qty":1}],"ok":true,"none":null,"price":19.99,"note":"x"}',
      '[1,[2,[3,[4,{"a":[5]}]]],"s",false]',
      '{"a":{"b":{"c":{"d":"e"}}}}',
      '[{"id":1},{"id":2}]',
    ]) {
      assert.equal(format(raw), stringify(raw), raw);
    }
    assert.equal(format('{"a":1,"b":[true,null]}'), '{\n  "a": 1,\n  "b": [\n    true,\n    null\n  ]\n}');
  });

  test("integers beyond 2^53 keep every digit (JSON.parse would round them)", () => {
    const raw = '{"id":12345678901234567890,"n":-9007199254740993,"big":[18446744073709551615]}';
    assert.equal(format(raw), '{\n  "id": 12345678901234567890,\n  "n": -9007199254740993,\n  "big": [\n    18446744073709551615\n  ]\n}');
    assert.notEqual(stringify(raw), format(raw), "JSON.stringify would have changed the numbers");
  });

  test("exponents, fractions and a number's own spelling stay as recorded", () => {
    assert.equal(format("[1e400,-0.0,1E-7,6.02e+23,1.50,0,-0,2E2]"), "[\n  1e400,\n  -0.0,\n  1E-7,\n  6.02e+23,\n  1.50,\n  0,\n  -0,\n  2E2\n]");
  });

  test("escapes and unicode stay as recorded: \\\" \\\\ \\/ \\b \\f \\n \\r \\t \\uXXXX, surrogate pairs, raw non-ASCII", () => {
    const raw = String.raw`{"s":"a\"b\\c\/d\b\f\n\r\t\u00e9\ud83d\ude00","é":"ü 漢字","lone":"\udc00"}`;
    assert.equal(format(raw), String.raw`{
  "s": "a\"b\\c\/d\b\f\n\r\t\u00e9\ud83d\ude00",
  "é": "ü 漢字",
  "lone": "\udc00"
}`);
  });

  test("key order and duplicate keys stay as recorded (JSON.parse keeps only the last duplicate)", () => {
    assert.equal(format('{"b":1,"a":2,"b":3}'), '{\n  "b": 1,\n  "a": 2,\n  "b": 3\n}');
    assert.equal(format('{"z":0,"y":{"b":1,"a":2}}'), '{\n  "z": 0,\n  "y": {\n    "b": 1,\n    "a": 2\n  }\n}');
  });

  test("empty containers stay on one line, wherever they are", () => {
    assert.equal(format("{}"), "{}");
    assert.equal(format("[]"), "[]");
    assert.equal(format("{ }"), "{}");
    assert.equal(format("[\n]"), "[]");
    assert.equal(format('{"a":{},"b":[],"c":[[],{}]}'), '{\n  "a": {},\n  "b": [],\n  "c": [\n    [],\n    {}\n  ]\n}');
    assert.equal(format('{"a":{},"b":[],"c":[[],{}]}'), stringify('{"a":{},"b":[],"c":[[],{}]}'));
  });

  test("a top-level scalar is itself", () => {
    assert.equal(format("42"), "42");
    assert.equal(format('"x"'), '"x"');
    assert.equal(format("null"), "null");
    assert.equal(format(" true "), "true");
    assert.equal(format("false"), "false");
  });

  test("spaces, tabs, CR and LF around and between tokens read the same; the text inside strings does not change", () => {
    const want = format('{"a":[1,2],"b":"x y"}');
    for (const raw of ['  {"a":[1,2],"b":"x y"}  ', '{\n\t"a" : [ 1 , 2 ] ,\r\n "b":"x y"\n}\n', '\r\n{"a":\t[1,\n2],"b"\n:\n"x y"}']) {
      assert.equal(format(raw), want, JSON.stringify(raw));
    }
  });

  test("a redaction marker stays a string in its place", () => {
    assert.equal(format('{"password":"[redacted]","token":"t=[redacted:jwt]"}'), '{\n  "password": "[redacted]",\n  "token": "t=[redacted:jwt]"\n}');
  });

  test("anything that is not one JSON value is null, so the body shows raw", () => {
    const tab = String.fromCharCode(9);
    const bom = String.fromCharCode(0xfeff);
    const nbsp = String.fromCharCode(0xa0);
    for (const raw of [
      "",
      "   ",
      "{",
      "}",
      "[1,]",
      '{"a":1,}',
      "{a:1}",
      "'x'",
      "01",
      "1.",
      ".5",
      "+1",
      "--1",
      "1e",
      "1e+",
      "-",
      "tru",
      "nul",
      "truex",
      "NaN",
      "Infinity",
      "[1 2]",
      '{"a" 1}',
      '{"a":1 "b":2}',
      '{"a":}',
      '{"a"}',
      '{1:2}',
      "[,1]",
      '"unterminated',
      String.raw`"bad \x escape"`,
      String.raw`"bad \u12G4"`,
      String.raw`"short \u12"`,
      `"raw${tab}tab"`,
      '"line\nbreak"',
      "{} {}",
      '{"a":1}\n{"b":2}',
      '{"user":"ada","notes":"xxxxxxxx...[truncated]',
      `${bom}{}`,
      `${nbsp}{}`,
      "[1]]",
      "]",
    ]) {
      assert.equal(format(raw), null, JSON.stringify(raw));
    }
  });

  test("deep nesting is laid out without recursion: 2,000 levels format, 100,000 unclosed levels are null", () => {
    const deep = `${"[".repeat(2000)}1${"]".repeat(2000)}`;
    assert.equal(format(deep), stringify(deep));
    assert.equal(format("[".repeat(100_000)), null);
    assert.equal(format(`${'{"a":'.repeat(100_000)}1`), null);
  });

  test("a 16 KB body formats in one pass", () => {
    const items = Array.from({ length: 300 }, (_, i) => `{"sku":"A-${i}","qty":${i},"price":${i}.99,"id":${2n ** 60n + BigInt(i)}}`);
    const raw = `{"items":[${items.join(",")}]}`;
    assert.ok(raw.length > 16 * 1024);
    const out = format(raw);
    assert.ok(out !== null);
    assert.ok(out.includes(`"id": ${2n ** 60n + 299n}`));
    assert.equal(out.replace(/\s+/g, ""), raw.replace(/\s+/g, ""));
  });
});

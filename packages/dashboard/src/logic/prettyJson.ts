// Pretty-printing a recorded JSON body (REQ-029 criterion 2, Technical Design §5.9): the body's own
// tokens, re-indented with two spaces, as JSON.stringify(value, null, 2) lays a value out. Nothing is
// parsed into JavaScript values, so a number beyond 2^53 (an id, an amount), an exponent, a string's
// escapes, a duplicate key and the order of keys read exactly as they were recorded; JSON.parse and
// JSON.stringify would round the number, unescape the string and keep only the last duplicate.
//
// The text must be one JSON value (RFC 8259) with only JSON whitespace around and between its
// tokens; anything else, a body the capture shim cut at 16 KB included, is not JSON, and format
// returns null so the page shows the body raw. One pass, no recursion: a deeply nested body cannot
// overflow the stack. Pure: prettyJson.test.ts.

const OBJECT = 0;
const ARRAY = 1;

// What the scanner expects next.
const VALUE = 0;
const KEY = 1;
const AFTER = 2;

const isSpace = (c: number): boolean => c === 0x20 || c === 0x0a || c === 0x0d || c === 0x09;
const isDigit = (c: number): boolean => c >= 0x30 && c <= 0x39;
const isHex = (c: number): boolean => isDigit(c) || (c >= 0x41 && c <= 0x46) || (c >= 0x61 && c <= 0x66);

/** format is raw re-indented with two spaces, its tokens unchanged; null when raw is not one JSON value. */
export function format(raw: string): string | null {
  const n = raw.length;
  const out: string[] = [];
  const stack: number[] = [];
  const pads: string[] = ["\n"];
  const pad = (depth: number): string => (pads[depth] ??= `\n${"  ".repeat(depth)}`);
  let i = 0;
  let want = VALUE;

  const skipSpace = () => {
    while (i < n && isSpace(raw.charCodeAt(i))) i++;
  };

  // stringEnd is the index just past the string token at i (a quote), or -1 when it is not one.
  const stringEnd = (): number => {
    let j = i + 1;
    while (j < n) {
      const c = raw.charCodeAt(j);
      if (c === 0x22) return j + 1;
      if (c < 0x20) return -1;
      if (c === 0x5c) {
        const e = raw.charCodeAt(j + 1);
        if (e === 0x75) {
          for (let k = 2; k < 6; k++) if (!isHex(raw.charCodeAt(j + k))) return -1;
          j += 6;
          continue;
        }
        // " \ / b f n r t
        if (e !== 0x22 && e !== 0x5c && e !== 0x2f && e !== 0x62 && e !== 0x66 && e !== 0x6e && e !== 0x72 && e !== 0x74) return -1;
        j += 2;
        continue;
      }
      j++;
    }
    return -1;
  };

  // numberEnd is the index just past the number token at i, or -1: -?(0|[1-9]\d*)(\.\d+)?([eE][+-]?\d+)?
  const numberEnd = (): number => {
    let j = i;
    if (raw.charCodeAt(j) === 0x2d) j++;
    if (raw.charCodeAt(j) === 0x30) j++;
    else if (isDigit(raw.charCodeAt(j))) while (isDigit(raw.charCodeAt(j))) j++;
    else return -1;
    if (raw.charCodeAt(j) === 0x2e) {
      j++;
      if (!isDigit(raw.charCodeAt(j))) return -1;
      while (isDigit(raw.charCodeAt(j))) j++;
    }
    const e = raw.charCodeAt(j);
    if (e === 0x65 || e === 0x45) {
      j++;
      const s = raw.charCodeAt(j);
      if (s === 0x2b || s === 0x2d) j++;
      if (!isDigit(raw.charCodeAt(j))) return -1;
      while (isDigit(raw.charCodeAt(j))) j++;
    }
    return j;
  };

  for (;;) {
    skipSpace();
    if (want === AFTER) {
      if (stack.length === 0) return i === n ? out.join("") : null;
      const c = raw.charCodeAt(i);
      const top = stack[stack.length - 1]!;
      if (c === 0x2c) {
        i++;
        out.push(",", pad(stack.length));
        want = top === OBJECT ? KEY : VALUE;
      } else if (c === (top === OBJECT ? 0x7d : 0x5d)) {
        i++;
        stack.pop();
        out.push(pad(stack.length), top === OBJECT ? "}" : "]");
      } else return null;
      continue;
    }
    if (i >= n) return null;
    const c = raw.charCodeAt(i);
    if (want === KEY) {
      if (c !== 0x22) return null;
      const end = stringEnd();
      if (end < 0) return null;
      out.push(raw.slice(i, end), ": ");
      i = end;
      skipSpace();
      if (raw.charCodeAt(i) !== 0x3a) return null;
      i++;
      want = VALUE;
      continue;
    }
    // A value.
    if (c === 0x7b || c === 0x5b) {
      const object = c === 0x7b;
      i++;
      skipSpace();
      if (raw.charCodeAt(i) === (object ? 0x7d : 0x5d)) {
        i++;
        out.push(object ? "{}" : "[]");
        want = AFTER;
        continue;
      }
      stack.push(object ? OBJECT : ARRAY);
      out.push(object ? "{" : "[", pad(stack.length));
      want = object ? KEY : VALUE;
      continue;
    }
    let end = -1;
    if (c === 0x22) end = stringEnd();
    else if (c === 0x2d || isDigit(c)) end = numberEnd();
    else if (raw.startsWith("true", i)) end = i + 4;
    else if (raw.startsWith("false", i)) end = i + 5;
    else if (raw.startsWith("null", i)) end = i + 4;
    if (end < 0) return null;
    out.push(raw.slice(i, end));
    i = end;
    want = AFTER;
  }
}

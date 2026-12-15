// An in-process OTLP/HTTP receiver for the shim's tests. It listens on a free loopback port,
// answers every export with 200, and decodes the protobuf the shim sends into plain spans and
// log records, so a test can assert what reached "the core" without running one.

import { createServer } from 'node:http';
import { gunzipSync } from 'node:zlib';

export const SpanKind = { INTERNAL: 1, SERVER: 2, CLIENT: 3, PRODUCER: 4, CONSUMER: 5 };

export async function startReceiver() {
  const exports = []; // every POST, in arrival order: { path, bytes }
  const spans = [];
  const logs = [];
  const waiters = new Set();

  const server = createServer((req, res) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => {
      let body = Buffer.concat(chunks);
      if (req.headers['content-encoding'] === 'gzip') body = gunzipSync(body);
      exports.push({ path: req.url, bytes: body.length });
      if (req.url === '/v1/traces') spans.push(...decodeTraces(body));
      if (req.url === '/v1/logs') logs.push(...decodeLogs(body));
      // An empty protobuf body is a valid Export*ServiceResponse.
      res.writeHead(200, { 'content-type': 'application/x-protobuf' }).end();
      for (const w of waiters) w();
    });
  });
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));

  // Resolves with the first span or log matching `match`, or rejects after `timeoutMs`.
  const waitFor = (list, what, match, timeoutMs) =>
    new Promise((resolve, reject) => {
      const check = () => {
        const found = list.find(match);
        if (!found) return false;
        done();
        resolve(found);
        return true;
      };
      const timer = setTimeout(() => {
        done();
        reject(new Error(`no matching ${what} within ${timeoutMs} ms; received ${JSON.stringify(list.map(summary))}`));
      }, timeoutMs);
      const done = () => {
        clearTimeout(timer);
        waiters.delete(check);
      };
      if (!check()) waiters.add(check);
    });

  return {
    url: `http://127.0.0.1:${server.address().port}`,
    exports,
    spans,
    logs,
    waitForSpan: (match, timeoutMs = 5000) => waitFor(spans, 'span', match, timeoutMs),
    waitForLog: (match, timeoutMs = 5000) => waitFor(logs, 'log record', match, timeoutMs),
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

// The request path of a server span and the URL of a client span, under the old or the stable
// HTTP semantic conventions.
export const spanPath = (span) => span.attributes['url.path'] ?? span.attributes['http.target'];
export const spanUrl = (span) => span.attributes['url.full'] ?? span.attributes['http.url'];

const summary = (x) => (x.name !== undefined ? { name: x.name, kind: x.kind } : { body: x.body });

// --- OTLP protobuf decoding (opentelemetry-proto v1: trace, logs, common, resource) ---

function decodeTraces(buf) {
  const out = [];
  for (const rs of repeated(buf, 1)) {
    const resource = attributesOf(single(rs, 1));
    for (const ss of repeated(rs, 2)) {
      const scope = text(single(ss, 1), 1);
      for (const s of repeated(ss, 2)) {
        const f = fieldMap(s);
        out.push({
          traceId: hex(f.get(1)?.[0]),
          spanId: hex(f.get(2)?.[0]),
          parentSpanId: hex(f.get(4)?.[0]),
          name: str(f.get(5)?.[0]),
          kind: Number(f.get(6)?.[0] ?? 0n),
          attributes: keyValues(f.get(9)),
          status: { code: Number(fieldMap(f.get(15)?.[0]).get(3)?.[0] ?? 0n), message: text(f.get(15)?.[0], 2) },
          scope,
          resource,
        });
      }
    }
  }
  return out;
}

function decodeLogs(buf) {
  const out = [];
  for (const rl of repeated(buf, 1)) {
    const resource = attributesOf(single(rl, 1));
    for (const sl of repeated(rl, 2)) {
      const scope = text(single(sl, 1), 1);
      for (const l of repeated(sl, 2)) {
        const f = fieldMap(l);
        out.push({
          severityNumber: Number(f.get(2)?.[0] ?? 0n),
          severityText: str(f.get(3)?.[0]),
          body: anyValue(f.get(5)?.[0]),
          attributes: keyValues(f.get(6)),
          traceId: hex(f.get(9)?.[0]),
          spanId: hex(f.get(10)?.[0]),
          scope,
          resource,
        });
      }
    }
  }
  return out;
}

const attributesOf = (resource) => keyValues(fieldMap(resource).get(1));
const keyValues = (list = []) => Object.fromEntries(list.map((kv) => [text(kv, 1), anyValue(single(kv, 2))]));

function anyValue(buf) {
  const [field] = buf ? fields(buf) : [];
  if (!field) return undefined; // an unset value
  const [no, v] = field;
  switch (no) {
    case 1: return str(v);
    case 2: return v !== 0n;
    case 3: return Number(BigInt.asIntN(64, v));
    case 4: return v.readDoubleLE(0);
    case 5: return repeated(v, 1).map(anyValue);
    case 6: return keyValues(repeated(v, 1));
    case 7: return Buffer.from(v);
    default: return undefined;
  }
}

const str = (v) => (v === undefined ? undefined : v.toString('utf8'));
const hex = (v) => (v === undefined || v.length === 0 ? undefined : v.toString('hex'));
const single = (buf, no) => fieldMap(buf).get(no)?.[0];
const repeated = (buf, no) => fieldMap(buf).get(no) ?? [];
const text = (buf, no) => str(single(buf, no));

function fieldMap(buf) {
  const m = new Map();
  if (!buf) return m;
  for (const [no, v] of fields(buf)) m.set(no, [...(m.get(no) ?? []), v]);
  return m;
}

// Protobuf wire format: varints come back as BigInt, length-delimited and fixed fields as Buffers.
function* fields(buf) {
  let i = 0;
  const varint = () => {
    let v = 0n;
    for (let shift = 0n; ; shift += 7n) {
      const b = buf[i++];
      v |= BigInt(b & 0x7f) << shift;
      if (b < 0x80) return v;
    }
  };
  while (i < buf.length) {
    const tag = varint();
    const no = Number(tag >> 3n);
    switch (Number(tag & 7n)) {
      case 0: yield [no, varint()]; break;
      case 1: yield [no, buf.subarray(i, (i += 8))]; break;
      case 2: { const len = Number(varint()); yield [no, buf.subarray(i, (i += len))]; break; }
      case 5: yield [no, buf.subarray(i, (i += 4))]; break;
      default: throw new Error(`unsupported protobuf wire type in field ${no}`);
    }
  }
}

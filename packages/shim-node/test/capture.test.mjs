// Pins the exact output of the redaction and body-capture helpers, so any change to what the
// shim records (or leaks) is a deliberate one.

import assert from 'node:assert/strict';
import { describe, test } from 'node:test';
import { captureBody, redactHeaders } from '../src/capture.mjs';

// Written out rather than imported, so dropping a name from the shim fails here.
const REDACTED_HEADERS = ['Authorization', 'COOKIE', 'Set-Cookie', 'Proxy-Authorization', 'X-Api-Key', 'aPi-KeY'];
const REDACTED_BODY_KEYS = [
  ...REDACTED_HEADERS,
  'Password', 'PWD', 'Token', 'SECRET', 'Api_Key', 'ApiKey', 'Access_Token', 'REFRESH_TOKEN',
];

// register.mjs records headers as this JSON string.
const headersJson = (h) => JSON.stringify(redactHeaders(h));

// The secret sits in an object nested `depth` levels below the body.
const nestSecret = (depth) => {
  let v = { password: 'hunter2' };
  for (let i = 0; i < depth; i++) v = { child: v };
  return v;
};

describe('redactHeaders', () => {
  for (const name of REDACTED_HEADERS) {
    test(`redacts ${name} and lower-cases its name`, () => {
      assert.equal(
        headersJson({ [name]: 'Bearer abc', Accept: 'text/plain' }),
        `{"${name.toLowerCase()}":"[redacted]","accept":"text/plain"}`,
      );
    });
  }

  test('redacts a redacted header given as an array instead of joining it', () => {
    assert.equal(headersJson({ 'set-cookie': ['a=1', 'b=2'] }), '{"set-cookie":"[redacted]"}');
  });

  test("joins an array header value with ', '", () => {
    assert.equal(
      headersJson({ 'X-Forwarded-For': ['10.0.0.1', '10.0.0.2'] }),
      '{"x-forwarded-for":"10.0.0.1, 10.0.0.2"}',
    );
  });

  test('stringifies non-string values', () => {
    assert.equal(
      headersJson({ 'Content-Length': 42, 'X-Empty': undefined }),
      '{"content-length":"42","x-empty":"undefined"}',
    );
  });

  test('gives an empty object for missing headers', () => {
    assert.equal(headersJson(undefined), '{}');
    assert.equal(headersJson(null), '{}');
  });
});

describe('captureBody', () => {
  for (const key of REDACTED_BODY_KEYS) {
    test(`redacts ${key} at the top level, keeping the key as sent`, () => {
      assert.equal(captureBody({ [key]: 's3cret', user: 'ada' }), `{"${key}":"[redacted]","user":"ada"}`);
    });

    test(`redacts ${key} nested in objects`, () => {
      assert.equal(
        captureBody({ order: { payment: { [key]: 's3cret', amount: 5 } } }),
        `{"order":{"payment":{"${key}":"[redacted]","amount":5}}}`,
      );
    });

    test(`redacts ${key} inside arrays`, () => {
      assert.equal(
        captureBody({ users: [{ [key]: 's3cret' }, { name: 'ada' }] }),
        `{"users":[{"${key}":"[redacted]"},{"name":"ada"}]}`,
      );
      assert.equal(captureBody([{ [key]: 's3cret' }]), `[{"${key}":"[redacted]"}]`);
    });
  }

  test('redacts a whole object or array stored under a secret key', () => {
    assert.equal(
      captureBody({ token: { value: 'x' }, secret: ['a', 'b'] }),
      '{"token":"[redacted]","secret":"[redacted]"}',
    );
  });

  test('redacts a secret at depth 6', () => {
    assert.equal(captureBody(nestSecret(6)), JSON.stringify(nestSecret(6)).replace('"hunter2"', '"[redacted]"'));
  });

  test("leaves a secret at depth 7 as-is (today's depth limit)", () => {
    assert.equal(captureBody(nestSecret(7)), JSON.stringify(nestSecret(7)));
    assert.match(captureBody(nestSecret(7)), /"password":"hunter2"/);
  });

  test('counts array levels towards the depth limit', () => {
    assert.equal(captureBody([[[[[[{ password: 'p' }]]]]]]), '[[[[[[{"password":"[redacted]"}]]]]]]');
    assert.equal(captureBody([[[[[[[{ password: 'p' }]]]]]]]), '[[[[[[[{"password":"p"}]]]]]]]');
  });

  test('gives no body for an empty object, null or undefined', () => {
    assert.equal(captureBody({}), undefined);
    assert.equal(captureBody(null), undefined);
    assert.equal(captureBody(undefined), undefined);
  });

  test('keeps an empty array and primitive bodies as JSON', () => {
    assert.equal(captureBody([]), '[]');
    assert.equal(captureBody('plain text'), '"plain text"');
    assert.equal(captureBody(42), '42');
    assert.equal(captureBody(false), 'false');
  });

  test('gives no body when the body cannot be serialised', () => {
    assert.equal(captureBody({ n: 1n }), undefined);
  });

  test('keeps a body of exactly 16 KB whole', () => {
    const body = { data: 'x'.repeat(16 * 1024 - '{"data":""}'.length) };
    const out = captureBody(body);
    assert.equal(out.length, 16 * 1024);
    assert.equal(out, JSON.stringify(body));
  });

  test("truncates a body over 16 KB to 16 KB plus '...[truncated]'", () => {
    const body = { data: 'x'.repeat(20000) };
    const out = captureBody(body);
    assert.equal(out, JSON.stringify(body).slice(0, 16 * 1024) + '...[truncated]');
    assert.equal(out.length, 16 * 1024 + '...[truncated]'.length);
  });

  test('redacts before truncating', () => {
    const out = captureBody({ password: 'p'.repeat(20000), data: 'y'.repeat(20000) });
    assert.ok(out.startsWith('{"password":"[redacted]","data":"yyy'));
    assert.ok(!out.includes('ppp'));
    assert.ok(out.endsWith('...[truncated]'));
  });
});

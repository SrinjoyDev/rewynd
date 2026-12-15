// The service name the shim records under (D-107): one test per step of the precedence, the
// edge cases of each step, and a span recorded through the shim.

import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { after, describe, test } from 'node:test';
import { resolveServiceName } from '../src/service-name.mjs';
import { SpanKind, spanPath, startReceiver } from './helpers/receiver.mjs';
import { get, runWithShim } from './helpers/shim.mjs';

const tmp = mkdtempSync(path.join(tmpdir(), 'rewynd-service-name-'));
after(() => rmSync(tmp, { recursive: true, force: true }));

// Writes `files` (relative path → content, or null for a directory) under a fresh directory and
// returns that directory.
function tree(files) {
  const root = mkdtempSync(path.join(tmp, 'p-'));
  for (const [rel, content] of Object.entries(files)) {
    const file = path.join(root, rel);
    mkdirSync(content === null ? file : path.dirname(file), { recursive: true });
    if (content !== null) writeFileSync(file, content);
  }
  return root;
}

// Every step set at once, so each step's test also shows it wins over every step below it.
const ALL = {
  REWYND_SERVICE: 'from-rewynd',
  OTEL_SERVICE_NAME: 'from-otel',
  OTEL_RESOURCE_ATTRIBUTES: 'deployment.environment=dev,service.name=from-resource',
  npm_package_name: 'from-npm',
};
const without = (...names) => Object.fromEntries(Object.entries(ALL).filter(([k]) => !names.includes(k)));

// An app running in src/ of a directory named from-dir, whose package.json is named from-package.
const appDir = path.join(tree({ 'from-dir/package.json': '{"name":"from-package"}', 'from-dir/src': null }), 'from-dir/src');

describe('precedence', () => {
  test('1. REWYND_SERVICE wins over every other step', () => {
    assert.equal(resolveServiceName(ALL, appDir), 'from-rewynd');
  });

  test('2. OTEL_SERVICE_NAME comes next, and wins over the project file and the directory', () => {
    assert.equal(resolveServiceName(without('REWYND_SERVICE'), appDir), 'from-otel');
  });

  test('3. service.name in OTEL_RESOURCE_ATTRIBUTES comes next', () => {
    assert.equal(resolveServiceName(without('REWYND_SERVICE', 'OTEL_SERVICE_NAME'), appDir), 'from-resource');
  });

  test('4. npm_package_name comes next', () => {
    assert.equal(resolveServiceName({ npm_package_name: 'from-npm' }, appDir), 'from-npm');
  });

  test('5. the name in the nearest package.json from the working directory upward comes next', () => {
    assert.equal(resolveServiceName({}, appDir), 'from-package');
  });

  test("6. the working directory's name comes next: /work/shop and C:\\work\\shop yield shop", () => {
    assert.equal(resolveServiceName({}, '/work/shop', path.posix), 'shop');
    assert.equal(resolveServiceName({}, 'C:\\work\\shop', path.win32), 'shop');
  });

  test("7. app is last, for a directory with no name (the filesystem root)", () => {
    assert.equal(resolveServiceName({}, '/', path.posix), 'app');
    assert.equal(resolveServiceName({}, 'C:\\', path.win32), 'app');
  });
});

describe('environment variables', () => {
  test('an empty or blank variable counts as unset, and names are trimmed', () => {
    const blank = { REWYND_SERVICE: '', OTEL_SERVICE_NAME: '  ', OTEL_RESOURCE_ATTRIBUTES: '', npm_package_name: ' ' };
    assert.equal(resolveServiceName(blank, appDir), 'from-package');
    assert.equal(resolveServiceName({ ...blank, npm_package_name: ' web ' }, appDir), 'web');
  });

  test('OTEL_RESOURCE_ATTRIBUTES values are trimmed and percent-decoded', () => {
    const env = { OTEL_RESOURCE_ATTRIBUTES: ' team=core , service.name = orders%20api%2Cv2 ' };
    assert.equal(resolveServiceName(env, appDir), 'orders api,v2');
  });

  test('OTEL_RESOURCE_ATTRIBUTES without service.name falls through to the next step', () => {
    assert.equal(resolveServiceName({ OTEL_RESOURCE_ATTRIBUTES: 'deployment.environment=dev' }, appDir), 'from-package');
  });

  // The OpenTelemetry JS SDK discards the whole variable when any pair is malformed, so the shim
  // does not take a service.name from it either.
  for (const raw of [
    'service.name=billing,oops',
    'service.name=billing,a=b=c',
    'service.name=billing,=x',
    'service.name=%E0%A4%A',
    `service.name=billing,team=${'x'.repeat(256)}`,
  ]) {
    test(`a malformed OTEL_RESOURCE_ATTRIBUTES is ignored as a whole: ${raw.slice(0, 40)}`, () => {
      assert.equal(resolveServiceName({ OTEL_RESOURCE_ATTRIBUTES: raw, npm_package_name: 'from-npm' }, appDir), 'from-npm');
    });
  }
});

describe('package.json lookup', () => {
  test('the nearest package.json wins over one further up', () => {
    const root = tree({ 'package.json': '{"name":"outer"}', 'inner/package.json': '{"name":"inner"}', 'inner/src': null });
    assert.equal(resolveServiceName({}, path.join(root, 'inner/src')), 'inner');
  });

  test('a malformed, nameless or non-string-named package.json is skipped', () => {
    const root = tree({
      'package.json': '{"name":"from-package"}',
      'a/package.json': '{not json',
      'a/b/package.json': '{"type":"module"}',
      'a/b/c/package.json': '{"name":42}',
      'a/b/c/d/package.json': 'null',
      'a/b/c/d/e/package.json': '{"name":"  "}',
    });
    assert.equal(resolveServiceName({}, path.join(root, 'a/b/c/d/e')), 'from-package');
  });

  test('a package.json that cannot be read is skipped', () => {
    const root = tree({ 'package.json': '{"name":"from-package"}', 'a/package.json': null });
    assert.equal(resolveServiceName({}, path.join(root, 'a')), 'from-package');
  });

  test(
    'a package.json without read permission is skipped',
    { skip: process.platform === 'win32' || process.getuid?.() === 0 ? 'permissions do not stop this user' : false },
    () => {
      const root = tree({ 'package.json': '{"name":"from-package"}', 'a/package.json': '{"name":"secret"}' });
      chmodSync(path.join(root, 'a/package.json'), 0o000);
      assert.equal(resolveServiceName({}, path.join(root, 'a')), 'from-package');
    },
  );
});

describe('through the shim', () => {
  test('regression: with OTEL_SERVICE_NAME=billing and npm_package_name=web, a span carries service billing', async (t) => {
    const receiver = await startReceiver();
    t.after(() => receiver.close());
    const app = runWithShim('server.mjs', {
      env: {
        OTEL_EXPORTER_OTLP_ENDPOINT: receiver.url,
        OTEL_BSP_SCHEDULE_DELAY: '50',
        OTEL_SERVICE_NAME: 'billing',
        npm_package_name: 'web',
      },
    });
    t.after(() => app.stop());
    const [, port] = await app.waitForOutput(/listening (\d+)/);
    const reqPath = `/service-${randomUUID()}`;

    assert.equal((await get(`http://127.0.0.1:${port}${reqPath}`)).status, 200);

    const span = await receiver.waitForSpan((s) => s.kind === SpanKind.SERVER && spanPath(s) === reqPath);
    assert.equal(span.resource['service.name'], 'billing');
  });
});

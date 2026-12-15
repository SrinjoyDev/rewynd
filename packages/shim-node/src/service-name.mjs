// The service name the shim records under, so the apps on one machine can be told apart (D-107).
// The first of: REWYND_SERVICE, OTEL_SERVICE_NAME, service.name in OTEL_RESOURCE_ATTRIBUTES,
// npm_package_name, the name in the nearest package.json from the working directory upward, the
// working directory's name, then 'app'. The Python launcher (rewynd/service_name.py) follows the
// same order. register.mjs resolves it once, at startup.

import { readFileSync } from 'node:fs';
import nodePath from 'node:path';

// `cwd` is an absolute directory. `path` is the path module for its platform; tests pass
// path.win32 to resolve a Windows directory on any OS.
export function resolveServiceName(env, cwd, path = nodePath) {
  return (
    nonEmpty(env.REWYND_SERVICE) ??
    nonEmpty(env.OTEL_SERVICE_NAME) ??
    resourceServiceName(env.OTEL_RESOURCE_ATTRIBUTES) ??
    nonEmpty(env.npm_package_name) ??
    nearestPackageName(cwd, path) ??
    nonEmpty(path.basename(cwd)) ??
    'app'
  );
}

// An empty or blank value counts as unset, as OpenTelemetry treats empty variables.
const nonEmpty = (v) => (typeof v === 'string' && v.trim() !== '' ? v.trim() : undefined);

// service.name from OTEL_RESOURCE_ATTRIBUTES, read the way the OpenTelemetry JS SDK reads it
// (@opentelemetry/resources EnvDetector): comma-separated key=value pairs, trimmed and
// percent-decoded, and the whole variable ignored when any pair is malformed or over 255
// characters. So a user's setting means the same with and without rewynd.
function resourceServiceName(raw) {
  let name;
  for (const pair of (raw ?? '').split(',')) {
    if (pair.trim() === '') continue;
    const kv = pair.split('=');
    if (kv.length !== 2 || kv[0].trim() === '') return undefined;
    let key, value;
    try {
      [key, value] = kv.map((s) => decodeURIComponent(s.trim()));
    } catch {
      return undefined;
    }
    if (key.length > 255 || value.length > 255) return undefined;
    if (key === 'service.name') name = value;
  }
  return nonEmpty(name);
}

// The name in the nearest package.json that has one, from `cwd` up to the filesystem root. A
// package.json that is missing, unreadable, malformed or nameless is skipped.
function nearestPackageName(cwd, path) {
  for (let dir = cwd; ; dir = path.dirname(dir)) {
    try {
      const name = nonEmpty(JSON.parse(readFileSync(path.join(dir, 'package.json'), 'utf8'))?.name);
      if (name) return name;
    } catch {}
    if (path.dirname(dir) === dir) return undefined;
  }
}

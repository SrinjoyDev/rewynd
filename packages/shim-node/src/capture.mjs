// Redaction and body capture for the spans register.mjs records. Pure functions, no imports, so
// the shim's tests can pin their exact output.

// Headers are redacted here, inside your app — secrets never reach the core.
const REDACT = new Set(['authorization', 'cookie', 'set-cookie', 'proxy-authorization', 'x-api-key', 'api-key']);
export const redactHeaders = (h) => {
  const out = {};
  for (const [k, v] of Object.entries(h ?? {})) {
    const key = k.toLowerCase();
    out[key] = REDACT.has(key) ? '[redacted]' : Array.isArray(v) ? v.join(', ') : String(v);
  }
  return out;
};

// Body capture is read-only and post-parse (res.req.body), so it never interferes with the
// app's own body reading. Secrets are redacted; large bodies are size-capped.
const BODY_REDACT = new Set([
  ...REDACT, 'password', 'pwd', 'token', 'secret', 'api_key', 'apikey', 'access_token', 'refresh_token',
]);
const redactBody = (v, depth = 0) => {
  if (v == null || depth > 6) return v;
  if (Array.isArray(v)) return v.map((x) => redactBody(x, depth + 1));
  if (typeof v === 'object') {
    const out = {};
    for (const [k, val] of Object.entries(v)) {
      out[k] = BODY_REDACT.has(k.toLowerCase()) ? '[redacted]' : redactBody(val, depth + 1);
    }
    return out;
  }
  return v;
};
export const captureBody = (body) => {
  if (body == null) return undefined;
  if (typeof body === 'object' && !Array.isArray(body) && Object.keys(body).length === 0) return undefined;
  let s;
  try {
    s = JSON.stringify(redactBody(body));
  } catch {
    return undefined;
  }
  const cap = 16 * 1024;
  return s.length > cap ? s.slice(0, cap) + '...[truncated]' : s;
};

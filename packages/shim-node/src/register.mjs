// rewynd capture shim: loaded via `node --import` before app code. Configures OpenTelemetry
// auto-instrumentation + log correlation and exports to the local rewynd core over OTLP.

import { register as registerLoaderHook } from 'node:module';
import { captureBody, redactHeaders } from './capture.mjs';
import { resolveServiceName } from './service-name.mjs';

if (process.env.NODE_ENV === 'production' && process.env.REWYND_FORCE !== '1') {
  process.stderr.write(
    '[rewynd] refusing to start under NODE_ENV=production (set REWYND_FORCE=1 to override)\n',
  );
} else {
  // The ESM hook must be installed before instrumented libs are imported (ESM, not just CJS).
  try {
    registerLoaderHook('@opentelemetry/instrumentation/hook.mjs', import.meta.url);
  } catch (err) {
    process.stderr.write(`[rewynd] ESM hook unavailable: ${err?.message}\n`);
  }

  const { NodeSDK, core, tracing } = await import('@opentelemetry/sdk-node');
  const { getNodeAutoInstrumentations } = await import('@opentelemetry/auto-instrumentations-node');
  const { OTLPTraceExporter } = await import('@opentelemetry/exporter-trace-otlp-proto');
  const { OTLPLogExporter } = await import('@opentelemetry/exporter-logs-otlp-proto');
  const { BatchLogRecordProcessor } = await import('@opentelemetry/sdk-logs');

  // Optional, version-safe instrumentations the user opted into. Prisma isn't in the auto
  // set; Prisma users add `@prisma/instrumentation` (matching their Prisma) and we load it.
  const extra = [];
  for (const [pkg, exportName] of [['@prisma/instrumentation', 'PrismaInstrumentation']]) {
    try {
      const mod = await import(pkg);
      if (mod[exportName]) extra.push(new mod[exportName]());
    } catch {}
  }

  // Batches go out every 200 ms instead of the SDK's 5 s, so a request reaches the core within a
  // second of its response (D-104). The shim builds both processors itself because sdk-logs reads
  // OTEL_BLRP_SCHEDULE_DELAY only for a processor sdk-node builds; a delay the user set still
  // wins, read the way the SDK reads it (blank or not a number falls back to 200).
  const scheduledDelayMillis = (envName) => core.getNumberFromEnv(envName) ?? 200;

  // Exporters default to http://localhost:4318 — the core's OTLP endpoint. Zero config.
  // An explicit serviceName overrides the SDK's own reading of OTEL_SERVICE_NAME and
  // OTEL_RESOURCE_ATTRIBUTES, so resolveServiceName honours both before guessing from the project.
  const sdk = new NodeSDK({
    serviceName: resolveServiceName(process.env, process.cwd()),
    spanProcessors: [
      new tracing.BatchSpanProcessor(new OTLPTraceExporter(), {
        scheduledDelayMillis: scheduledDelayMillis('OTEL_BSP_SCHEDULE_DELAY'),
      }),
    ],
    logRecordProcessors: [
      new BatchLogRecordProcessor({
        exporter: new OTLPLogExporter(),
        scheduledDelayMillis: scheduledDelayMillis('OTEL_BLRP_SCHEDULE_DELAY'),
      }),
    ],
    instrumentations: [
      getNodeAutoInstrumentations({
        '@opentelemetry/instrumentation-fs': { enabled: false },
        '@opentelemetry/instrumentation-dns': { enabled: false },
        '@opentelemetry/instrumentation-net': { enabled: false },
        // A pg query's bound values go out as db.postgresql.values, which the core records as the
        // query's params and redacts (REQ-042). REWYND_CAPTURE_PARAMS=0 sends the statement only.
        '@opentelemetry/instrumentation-pg': { enhancedDatabaseReporting: process.env.REWYND_CAPTURE_PARAMS !== '0' },
        // mysql2's instrumentation can only inline bound values into the statement text, where the
        // core cannot tie them to columns to redact them (D-09). So its statement is always the
        // app's own SQL with its ? placeholders, whatever order the modules load in.
        '@opentelemetry/instrumentation-mysql2': { maskStatement: true, maskStatementHook: (sql) => sql },
        '@opentelemetry/instrumentation-http': {
          requestHook: (span, req) => {
            try {
              if (req?.headers) span.setAttribute('rewynd.request.headers', JSON.stringify(redactHeaders(req.headers)));
            } catch {}
          },
          responseHook: (span, res) => {
            try {
              const h = typeof res?.getHeaders === 'function' ? res.getHeaders() : res?.headers;
              if (h) span.setAttribute('rewynd.response.headers', JSON.stringify(redactHeaders(h)));
            } catch {}
          },
          applyCustomAttributesOnSpan: (span, request) => {
            try {
              const body = captureBody(request?.body); // parsed by the time the span ends
              if (body) span.setAttribute('rewynd.request.body', body);
            } catch {}
          },
        },
      }),
      ...extra,
    ],
  });
  sdk.start();

  // console output becomes log records of the request it runs in (REQ-045), once the SDK's logger
  // provider is registered. REWYND_CAPTURE_CONSOLE=0 leaves the console untouched.
  if (process.env.REWYND_CAPTURE_CONSOLE !== '0') {
    const { captureConsole } = await import('./console.mjs');
    captureConsole();
  }

  // Flush exactly once, whether we're killed (long-running server) or the event loop drains
  // on its own (a short-lived worker, script, or job — which must not lose its spans).
  // Known limit: an app that calls process.exit() itself skips both and exits synchronously, so
  // spans still waiting in the batch are lost (test/flush.test.mjs records this).
  let flushing;
  const flush = () => (flushing ??= sdk.shutdown());
  process.on('SIGTERM', () => flush().finally(() => process.exit(0)));
  process.on('SIGINT', () => flush().finally(() => process.exit(0)));
  process.on('beforeExit', () => flush());
}

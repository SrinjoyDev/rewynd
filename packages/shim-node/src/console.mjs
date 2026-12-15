// Console capture: console.log, info, warn, error, debug, trace and dir also become OpenTelemetry
// log records, correlated to the request they run in, as @opentelemetry/instrumentation-console
// makes them. No release of that package fits the shim's pinned 0.218 line (TD-11), so this is its
// behaviour on the pinned api-logs; the OpenTelemetry line bump replaces this file with the package.
// The core labels the records' scope as the `console` source (REQ-046).

import { context } from '@opentelemetry/api';
import { logs, SeverityNumber } from '@opentelemetry/api-logs';
import { format, inspect } from 'node:util';

// Each captured method's severity number and text, as the official package maps them.
const SEVERITY = {
  trace: [SeverityNumber.TRACE, 'trace'],
  debug: [SeverityNumber.DEBUG, 'debug'],
  log: [SeverityNumber.INFO, 'info'],
  info: [SeverityNumber.INFO, 'info'],
  dir: [SeverityNumber.INFO, 'info'],
  warn: [SeverityNumber.WARN, 'warn'],
  error: [SeverityNumber.ERROR, 'error'],
};

// Set while a captured call prints and emits its record. A console call made meanwhile (by an
// object's own inspect, by console.trace printing through console.error, or by anything the logs
// SDK runs) still prints but is not recorded, so capture never recurses (REQ-045 criterion 5).
let emitting = false;

// The record body: the text Node prints for the call, without colours. console.dir prints
// util.inspect of its first argument with its options; every other method util.format of its
// arguments.
const bodyOf = (method, args) =>
  method === 'dir' ? inspect(args[0], { customInspect: false, ...args[1], colors: false }) : format(...args);

// Wraps `target`'s methods so that each call prints exactly as before, then emits one record
// through `logger` in the active context, which carries the trace and span ids of the request the
// call runs in, and none outside a request.
export function captureConsole(target = console, logger = logs.getLogger('@rewynd/shim/console')) {
  for (const [method, [severityNumber, severityText]] of Object.entries(SEVERITY)) {
    const original = target[method];
    if (typeof original !== 'function') continue;
    target[method] = function (...args) {
      if (emitting) return original.apply(this, args);
      emitting = true;
      try {
        const result = original.apply(this, args);
        try {
          logger.emit({ severityNumber, severityText, body: bodyOf(method, args), context: context.active() });
        } catch {} // a record that cannot be made is dropped; the app's own output has gone out
        return result;
      } finally {
        emitting = false;
      }
    };
  }
}

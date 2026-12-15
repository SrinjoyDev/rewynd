// A short script for the shim's tests: emits one log record through the OpenTelemetry logs API
// the shim installs, with a body holding every OTLP value type, prints `logged`, then ends on its
// own, or with `wait` in argv[3] it keeps running until it is stopped.

import { logs, SeverityNumber } from '@opentelemetry/api-logs';

logs.getLogger('rewynd-test').emit({
  severityNumber: SeverityNumber.WARN,
  severityText: 'WARN',
  body: { message: process.argv[2], count: 3, ratio: 0.5, ok: true, tags: ['a', 'b'], nested: { k: 'v' } },
  attributes: { 'order.id': 42 },
});
process.stdout.write('logged\n');
if (process.argv[3] === 'wait') setInterval(() => {}, 60_000);

# Python `logging` fixtures

Recorded OTLP/HTTP log exports from a Python app running under `rewynd-run`, kept as the exact
protobuf bytes the exporter posted to `/v1/logs`. `logs_test.go` decodes them to prove that a
Python standard-library `logging` record is labelled `logging` (dashboard REQ-046, Technical
Design §5.4 and risk R5).

Recorded on 2026-10-28 with Python 3.12.3 and the versions `pip install` of
`packages/shim-python` resolved that day:

| Package | Version |
|---|---|
| `opentelemetry-sdk`, `opentelemetry-api`, `opentelemetry-proto`, `opentelemetry-exporter-otlp-proto-http` | 1.45.1 |
| `opentelemetry-distro`, `opentelemetry-instrumentation`, `opentelemetry-instrumentation-logging` | 0.66b1 |

The shim does not pin these packages, so record again when a new line changes how the logging
handler names its scope.

## What the files hold

Both files come from the same app, with `OTEL_SERVICE_NAME=shop`:

```python
import logging

logging.getLogger("shop.orders").warning("order %s declined", 42)
logging.getLogger(__name__).info("checkout started")
logging.info("root logger line")
```

- `rewynd-run.binpb`: `rewynd-run python app.py` as the shim ships. The launcher sets
  `OTEL_PYTHON_LOGGING_AUTO_INSTRUMENTATION_ENABLED=true`, so the SDK's `LoggingHandler` exports
  the records. `opentelemetry-instrumentation-logging` then logs a warning that it skipped its own
  handler. That warning is also exported, under the scope `opentelemetry.instrumentation.logging`.
- `instrumentation-logging.binpb`: the same command with
  `OTEL_PYTHON_LOGGING_AUTO_INSTRUMENTATION_ENABLED=false`. The handler from
  `opentelemetry-instrumentation-logging`, which replaces the SDK's deprecated one, exports the
  records.

In both files, the resource carries `telemetry.sdk.language=python`, and each record's
instrumentation scope is the Python logger's name: `shop.orders`, `__main__` or `root`. Both
handlers call `get_logger(record.name)`.

## Recording again

1. Install the shim into a fresh virtualenv with the versions above, for example
   `pip install ./packages/shim-python opentelemetry-sdk==1.45.1 opentelemetry-instrumentation-logging==0.66b1`.
2. Start a sink on a free port that answers `200` to `POST /v1/logs` and `POST /v1/traces` and
   writes each logs request body to a file.
3. Run the app above with `OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:<port>` and
   `OTEL_SERVICE_NAME=shop`, once as shipped and once with
   `OTEL_PYTHON_LOGGING_AUTO_INSTRUMENTATION_ENABLED=false`.
4. Replace the two files, update the versions here, and run `go test ./internal/ingest`.

# Java agent fixtures

Recorded OTLP/HTTP exports of [`examples/java-spring`](../../../../../examples/java-spring/)
answering its four requests under the OpenTelemetry Java agent, kept as the exact protobuf bytes
the agent posted to `/v1/traces` and `/v1/logs`. `javaagent_test.go` decodes them to prove that a
Spring app's server spans become requests, its JDBC spans queries with their bound parameters
(`rewynd.db.params`), its HTTP client span an outbound call, and its log lines and exception
belong to the request that caused them (dashboard REQ-044 criterion 3, agent-loop REQ-150
criterion 6). They replace the source-derived export the test used before.

Recorded on 2026-10-28 with:

| Component | Version |
|---|---|
| `io.opentelemetry.javaagent:opentelemetry-javaagent` (Maven Central, SHA-1 `2717a555a8005894654448407fc0469052dd57b1`) | 2.33.1, carrying the OpenTelemetry Java SDK 1.67.0 |
| Spring Boot (Spring Framework, Tomcat, Logback) | 3.5.16 (6.2.19, 10.1.55, 1.5.34) |
| H2 | 2.3.232 |
| Java | OpenJDK 25.0.4.1 |

## How they were recorded

```bash
(cd examples/java-spring && mvn package)
SERVER_PORT=41081 core/internal/ingest/testdata/java-agent/record.sh
```

`record.sh` starts `sink.py`, a stdlib OTLP receiver on a free loopback port that writes each
export's body to a file, and runs the app twice, once per directory:

```bash
java -javaagent:target/opentelemetry-javaagent.jar -Dotel.instrumentation.jdbc.experimental.capture-query-parameters=true [-Dotel.semconv-stability.opt-in=database] -jar target/java-spring.jar --spring.main.log-startup-info=false
```

It sends `GET /api/users/1`, `GET /api/users`, `GET /api/pay` and `POST /api/orders` with curl,
then stops the app with SIGTERM so the agent exports what it holds. The environment is the one
`rewynd run` sets, with three changes, so that the files hold one export per signal and nothing
from the recording machine:

- `OTEL_EXPORTER_OTLP_ENDPOINT` is the sink, not the core.
- `OTEL_BSP_SCHEDULE_DELAY` and `OTEL_BLRP_SCHEDULE_DELAY` are 60000, so each signal is exported
  once, at shutdown.
- `OTEL_RESOURCE_DISABLED_KEYS` drops the host, OS and process attributes (host name and id,
  architecture, OS description, type and version, command line, executable path, PID, container
  id). `--spring.main.log-startup-info=false` drops Spring's startup line, which names the jar's
  path, the user and the PID.

The script refuses to keep a file that contains the home directory, the user name or the host
name. The files hold only the example's synthetic data: the users and orders of its `data.sql`.

## What the files hold

- `default/`: the agent's default database convention: `db.system` (`h2`) and `db.statement`.
- `stable-database/`: `-Dotel.semconv-stability.opt-in=database`: `db.system.name`
  (`h2database`), `db.query.text` and `db.query.summary`.

Both runs carry the parameters as `db.query.parameter.<0-based index>`. Each directory has
`traces-1.binpb` and `logs-1.binpb`. Besides the four requests, the traces hold the startup
statements of `schema.sql` and `data.sql` as root-less JDBC spans, and the logs hold Spring's and
Tomcat's startup lines with no trace id. The stub's `POST /stub/charge` server span is a child in
`GET /api/pay`'s trace, so the export makes exactly four requests.

## Recording again

Record again when `opentelemetry-javaagent.version` in `examples/java-spring/pom.xml` changes,
update the versions above, and run `go test ./internal/ingest` from `core/`.

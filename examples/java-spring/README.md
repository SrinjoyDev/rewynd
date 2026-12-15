# Java example — Spring Boot and JDBC under the OpenTelemetry Java agent

A Spring Boot app with **no rewynd-specific code**: Spring Web, `JdbcTemplate` on an in-memory
H2 database, a `RestClient` call, and SLF4J with Logback. The
[OpenTelemetry Java agent](https://opentelemetry.io/docs/zero-code/java/agent/) records it, and
`rewynd run` points the agent at the local core. CI runs exactly these commands on every pull
request that touches ingest, the store or `rewynd run`, and on every release
([`java-example.yml`](../../.github/workflows/java-example.yml)).

Verified with **OpenTelemetry Java agent 2.33.1**, Spring Boot 3.5.16 and Java 25 (the current LTS).

## Run

Needs Java 25 and Maven 3.6.3 or later. From `examples/java-spring`:

```bash
mvn package
rewynd run -- java -javaagent:target/opentelemetry-javaagent.jar -Dotel.instrumentation.jdbc.experimental.capture-query-parameters=true -jar target/java-spring.jar
```

`mvn package` builds `target/java-spring.jar` and copies the pinned agent,
`io.opentelemetry.javaagent:opentelemetry-javaagent`, to `target/opentelemetry-javaagent.jar`.
Every artifact, the agent included, comes from Maven Central through Maven, and nothing is
downloaded from GitHub. Behind a company mirror, put this one line inside `<mirrors>` in
`~/.m2/settings.xml` (your mirror's URL):

```xml
<mirror><id>company</id><mirrorOf>central</mirrorOf><url>https://maven.example.com/repository/maven-central/</url></mirror>
```

The capture flag makes the agent record each query's bound parameters, which rewynd shows as
`params`. The agent names the service after `spring.application.name`, here `spring-shop`. The app
listens on `127.0.0.1:8080`; set `SERVER_PORT` to move it.

In another terminal:

```bash
curl http://127.0.0.1:8080/api/users/1     # healthy: one query, one log line
curl http://127.0.0.1:8080/api/users       # BUG 1: N+1, one query per user
curl http://127.0.0.1:8080/api/pay         # BUG 2: the payment stub answers 502
curl -X POST http://127.0.0.1:8080/api/orders  # BUG 3: the insert leaves out a NOT NULL column
rewynd ls --service spring-shop
```

`python3 check_recording.py -- <the rewynd run command above>` does all of this and checks the
recording through `rewynd show --json` and `rewynd diagnose --json`, printing TAP.

## What you see

From a run with `SERVER_PORT=41081`:

```text
$ rewynd ls --service spring-shop
ID        METHOD  PATH          STATUS  DURATION  QUERIES  FLAGS
3f0e5413  POST    /api/orders   500     97ms      1        error
4f20cd27  GET     /api/pay      502     969ms     1        error
c3949571  GET     /api/users    200     150ms     7        N+1
d7edb9e5  GET     /api/users/1  200     1.45s     1        slow

$ rewynd show 4f20cd27
GET /api/pay  ->  502  (969ms)
id 4f20cd27   trace 4f20cd272228434a5c6dbbb22327f86c

QUERIES (1)
      0ms  SELECT total FROM orders WHERE id = ?
           params: $1=1

OUTBOUND (1)
    592ms  POST http://127.0.0.1:41081/stub/charge -> 502

LOGS (2)
  [info] charging order 1 for 49.00
  [warn] payment provider answered 502

$ rewynd diagnose 3f0e5413
POST /api/orders  ->  500  (97ms)
problems:
  - org.h2.jdbc.JdbcSQLIntegrityConstraintViolationException: NULL not allowed for column "TOTAL"; SQL statement: INSERT INTO orders (user_id, item) VALUES (?, ?) [23502-232]
    -> org.h2.jdbc.JdbcSQLIntegrityConstraintViolationException: NULL not allowed for column "TOTAL"; SQL statement:
  - query failed: INSERT INTO orders (user_id, item) VALUES (?, ?)
```

The first requests on a fresh JVM are slow while classes load, so durations vary. The failed
insert carries exactly one exception, H2's, recorded on the query's span: the controller's
`@ExceptionHandler` answers 500 without letting Spring's wrapper reach the server span.

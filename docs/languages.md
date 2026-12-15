# Languages — recording any backend

rewynd's core speaks **OpenTelemetry over OTLP** (HTTP on `:4318`, gRPC on `:4317`). That is the
universal seam: *anything* that emits OpenTelemetry can feed rewynd, in any language. The TUI,
CLI, and MCP then work identically — same correlation, same N+1/slow detection, same load view.

`rewynd run -- <your command>` sets the standard OTLP environment variables for the process it
launches:

```
OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_TRACES_EXPORTER=otlp   OTEL_LOGS_EXPORTER=otlp   OTEL_METRICS_EXPORTER=none
```

So for any language whose OpenTelemetry instrumentation reads those variables (most do),
`rewynd run` is all the wiring you need. Your own values are never overridden.

## First-class shims (the easiest)

| Language | Setup |
|---|---|
| **Node.js** | `npm i -D @rewynd/cli`, then `rewynd run <dev cmd>`. Zero code — auto-instruments http, pg/mysql, fetch/axios, pino; the shim itself records `console`. winston logs reach rewynd only when your app installs `@opentelemetry/winston-transport`, which rewynd neither installs nor tests; rewynd then labels them `winston`. |
| **Python** | `pip install rewynd`, then `rewynd-run <cmd>`. Zero code — FastAPI/Flask/Django, psycopg2/SQLAlchemy, requests/httpx, logging. |
| **Go** | `go get github.com/SrinjoyDev/rewynd/sdk/go`; `rewynd.Start(ctx)` + `otelhttp`/`otelsql`. Minimal code (Go has no runtime auto-instrumentation). See [`sdk/go`](../sdk/go/). |

The libraries named are the ones OpenTelemetry's own instrumentation covers. Verified in this
release: for Node, Express on `http`, `pg`, `fetch` and `http` outbound calls, `console` and pino end
to end, and `mysql2` statement templates through the shim; for Python, FastAPI, Flask, `psycopg2` and
`logging`.
What each driver records of a query's parameters is under [Query parameters](#query-parameters).

## Any other language, via its OpenTelemetry auto-instrumentation

These need **no rewynd-specific code** — install the language's standard OTel auto-instrumentation
and run it under `rewynd run` (which points it at the core):

- **Java / Kotlin / Scala / JVM** — **verified** with OpenTelemetry Java agent 2.33.1, Spring Boot
  3.5.16 and Java 25. The [OpenTelemetry Java agent](https://opentelemetry.io/docs/zero-code/java/agent/)
  instruments Spring, JDBC, HTTP clients, and more with no code change. The runnable example
  [`examples/java-spring`](../examples/java-spring/) (Spring Web, `JdbcTemplate` on H2, `RestClient`,
  SLF4J/Logback) runs in CI under `rewynd run` with these commands, from its directory:
  ```bash
  mvn package
  rewynd run -- java -javaagent:target/opentelemetry-javaagent.jar -Dotel.instrumentation.jdbc.experimental.capture-query-parameters=true -jar target/java-spring.jar
  ```
  Its `pom.xml` declares the agent as the Maven artifact
  `io.opentelemetry.javaagent:opentelemetry-javaagent` and copies it beside the app jar, so a
  company Maven mirror serves it like any dependency. **Query parameters:** the agent records
  bound JDBC parameters only with `-Dotel.instrumentation.jdbc.experimental.capture-query-parameters=true`
  (rewynd shows them as each query's `params`); without it, statements are recorded without their
  values.
- **.NET** — **verified** with OpenTelemetry .NET automatic instrumentation 1.18.0, ASP.NET Core
  10.0.13, EF Core 10.0.14 and the .NET SDK 10.0.113 (.NET 10, the current LTS). The
  [OpenTelemetry .NET automatic instrumentation](https://opentelemetry.io/docs/zero-code/dotnet/)
  instruments ASP.NET Core, EF Core, SQLite, SQL Server, `HttpClient`, `ILogger`, and more with no
  code change. The runnable example [`examples/dotnet-aspnet`](../examples/dotnet-aspnet/) (a
  minimal API, EF Core on SQLite, `HttpClient`, `ILogger`) runs in CI under `rewynd run` with these
  commands, from its directory:
  ```bash
  dotnet publish -o out
  rewynd run -- env OTEL_DOTNET_AUTO_TRACES_ENTITYFRAMEWORKCORE_INSTRUMENTATION_ENABLED=false sh out/instrument.sh dotnet out/dotnet-shop.dll
  ```
  **EF Core on SQLite:** turn EF Core's traces off, as above. The instrumentation traces each query
  in EF Core and again in the SQLite driver beneath it, so rewynd would count every query twice;
  do the same for any other provider whose queries show up twice.
  Its project references the NuGet package `OpenTelemetry.AutoInstrumentation`, whose build puts
  the launcher `instrument.sh` (`instrument.cmd` on Windows) in the output folder, so a company
  NuGet feed serves it like any package. `rewynd run` also sets three of its switches, only when
  you have not set them:
  - `OTEL_DOTNET_AUTO_LOGS_INCLUDE_FORMATTED_MESSAGE=true`: a log line carries the formatted message (`Listing 6 users`), not its template (`Listing {Count} users`).
  - `OTEL_DOTNET_AUTO_SQLCLIENT_SET_DBSTATEMENT_FOR_TEXT=true`: SQL Server queries keep their SQL text with instrumentation before 1.13.0, which later releases always record.
  - `OTEL_DOTNET_AUTO_ENTITYFRAMEWORKCORE_SET_DBSTATEMENT_FOR_TEXT=true`: EF Core queries keep their SQL text with instrumentation before 1.13.0, which later releases always record.
- **Ruby** — `opentelemetry-sdk` + `opentelemetry-instrumentation-all`:
  ```bash
  rewynd run -- ruby app.rb
  ```
  A runnable example is in [`examples/ruby-service`](../examples/ruby-service/) — Ruby reads the
  standard OTLP env vars, with no rewynd-specific code. No test in this release runs it.
- **PHP** — the OpenTelemetry PHP extension + auto-instrumentation:
  ```bash
  rewynd run -- php -S localhost:8080
  ```
- **Rust** — set up `opentelemetry-otlp` in code (like Go); `rewynd run` provides the endpoint, or
  read `OTEL_EXPORTER_OTLP_ENDPOINT` yourself.

## Query parameters

rewynd shows a query's bound values as its `params` (`rewynd show` prints `params: $1=42`) when
the instrumentation sends them as `db.query.parameter.<key>`, `db.statement.parameters` or
`db.postgresql.values`. Before anything is stored, the core redacts a value bound to a sensitive
column such as `password` and any credential-shaped value; there is no switch to turn redaction
off. What each language sends:

- **Node.js** (`rewynd run`): `REWYND_CAPTURE_PARAMS=0` turns parameter capture off.
  - `pg`: recorded, one value per placeholder.
  - `mysql2`: not recorded; statement template only. The statement is the SQL your app wrote, with
    its `?` placeholders and never the values.
  - Knex, Drizzle, Sequelize, Prisma: not verified in this release.
- **Python** (`rewynd-run`): `REWYND_CAPTURE_PARAMS=0` turns parameter capture off.
  - `psycopg2`: recorded, as one string of all the query's values under the key `values`, such as
    `(1,)`.
  - `psycopg` (version 3): recorded the same way once your app installs
    `opentelemetry-instrumentation-psycopg`, which `pip install rewynd` does not install.
  - `asyncpg`, `mysql-connector-python`, `pymysql`, `mysqlclient`, `sqlite3`, `aiopg`: not recorded;
    statement only.
  - SQLAlchemy: not recorded on SQLAlchemy's own spans; not verified over `psycopg2`.
- **Go**: not verified. `otelsql` records no parameters itself; to add them, give it an attributes
  getter that sends one `db.query.parameter.<n>` attribute per argument (written for otelsql
  v0.44.0):
  ```go
  db, err := otelsql.Open("postgres", dsn,
  	otelsql.WithAttributesGetter(func(_ context.Context, _ otelsql.Method, _ string, args []driver.NamedValue) []attribute.KeyValue {
  		kv := make([]attribute.KeyValue, 0, len(args))
  		for i, a := range args {
  			kv = append(kv, attribute.String(fmt.Sprintf("db.query.parameter.%d", i), fmt.Sprint(a.Value)))
  		}
  		return kv
  	}))
  ```
- **Java**: recorded with the Java agent's
  `-Dotel.instrumentation.jdbc.experimental.capture-query-parameters=true`, as in the command
  above; without it, statements only.
- **.NET**: not verified. The verified example records each query's SQL text; no test in this
  release checks its parameters.
- **Ruby, PHP, Rust**: not verified.

## Service names — telling your apps apart

rewynd records each app under its OpenTelemetry service name (`service.name`). The service scope
uses that name to tell the apps on one machine apart, so give each app its own.

- **Node and Python** — the shim names the app for you. The first of these wins: `REWYND_SERVICE`,
  `OTEL_SERVICE_NAME`, `service.name` in `OTEL_RESOURCE_ATTRIBUTES`, `npm_package_name` (Node only;
  npm, pnpm and yarn set it when a package script starts the app), the `name` in the nearest
  `package.json` (Node) or in the `[project]` table of the nearest `pyproject.toml` (Python),
  looking from the working directory upward, then the working directory's name, and only then `app`.
- **Java, .NET, Go and every other language** — set `OTEL_SERVICE_NAME`, which every OpenTelemetry
  SDK and agent reads:
  ```bash
  OTEL_SERVICE_NAME=billing rewynd run -- java -javaagent:opentelemetry-javaagent.jar -jar app.jar
  ```
  For **Spring Boot**, setting `spring.application.name` (in `application.properties` or
  `application.yml`) is enough: the Java agent reads it. `OTEL_SERVICE_NAME` still wins when both
  are set. Without a name, each SDK or agent falls back to its own guess (a jar or assembly name,
  or a generic `unknown_service`), which may not tell your apps apart. rewynd's Go SDK falls back
  to the executable's name; `rewynd.WithService("billing")` names it in code.

## Anything at all

If your service can emit OTLP — directly, through a language SDK, or through an existing
OpenTelemetry Collector you re-point — set:

```bash
export OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318   # or :4317 for gRPC
```

and it shows up in rewynd. One local recorder, every backend — for you and the coding agents
debugging alongside you.

> rewynd is a **local development** tool: it binds `127.0.0.1`, never phones home, and refuses
> to run under `NODE_ENV=production`. Point your services at it on your machine, not in prod.

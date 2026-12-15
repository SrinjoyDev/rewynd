# .NET example — ASP.NET Core and EF Core under the OpenTelemetry automatic instrumentation

An ASP.NET Core minimal API with **no rewynd-specific code**: Entity Framework Core on an in-memory
SQLite database, an `HttpClient` call, and `ILogger`. The
[OpenTelemetry .NET automatic instrumentation](https://opentelemetry.io/docs/zero-code/dotnet/)
records it, and `rewynd run` points the instrumentation at the local core. CI runs exactly these
commands on every pull request that touches ingest, the store or `rewynd run`, and on every
release ([`dotnet-example.yml`](../../.github/workflows/dotnet-example.yml)); the release
checklist runs them before each tag ([`RELEASING.md`](../../RELEASING.md)).

Verified with **OpenTelemetry .NET automatic instrumentation 1.18.0** and EF Core 10.0.14, on the
.NET SDK 10.0.113 with the .NET and ASP.NET Core runtimes 10.0.13 (.NET 10, the current LTS), from
Ubuntu 24.04's `dotnet-sdk-10.0` package. CI uses Microsoft's build of the same SDK version.

## Run

Needs a .NET 10 SDK. From `examples/dotnet-aspnet`:

```bash
dotnet publish -o out
rewynd run -- env OTEL_DOTNET_AUTO_TRACES_ENTITYFRAMEWORKCORE_INSTRUMENTATION_ENABLED=false sh out/instrument.sh dotnet out/dotnet-shop.dll
```

On Windows, which CI does not run, the same in PowerShell:

```powershell
dotnet publish -o out
$env:OTEL_DOTNET_AUTO_TRACES_ENTITYFRAMEWORKCORE_INSTRUMENTATION_ENABLED = "false"
rewynd run -- out\instrument.cmd dotnet out\dotnet-shop.dll
```

`dotnet publish` builds the app into `out/` with the pinned `OpenTelemetry.AutoInstrumentation`
package, which adds the launcher `instrument.sh` (`instrument.cmd` on Windows) and the native
profiler for each supported OS. The launcher turns the instrumentation on and starts the app.
Every package, the instrumentation included, comes from NuGet, and `packages.lock.json` pins the
whole set; nothing is downloaded from GitHub. Behind a company feed, put this one line inside
`<packageSources>` in your `NuGet.config` (your feed's URL):

```xml
<add key="company" value="https://nuget.example.com/v3/index.json" />
```

The instrumentation traces each query twice, once in EF Core and once in the SQLite driver
underneath it, so rewynd would count every query twice and see an N+1 in each. Turning EF Core's
traces off keeps the driver's span, which carries the SQL and the database's own exception, as the
instrumentation already does for EF Core on PostgreSQL.

`rewynd run` sets `OTEL_DOTNET_AUTO_LOGS_INCLUDE_FORMATTED_MESSAGE=true` unless you set it, so log
lines read `Listing 6 users`, not `Listing {Count} users`. The instrumentation names the service
after the entry assembly, here `dotnet-shop`; set `OTEL_SERVICE_NAME` to choose another. The app
listens on `127.0.0.1:8080`; set `PORT` to move it.

In another terminal:

```bash
curl http://127.0.0.1:8080/api/users/1     # healthy: one query, one log line
curl http://127.0.0.1:8080/api/users       # BUG 1: N+1, one query per user
curl http://127.0.0.1:8080/api/pay         # BUG 2: the payment stub answers 502
curl -X POST http://127.0.0.1:8080/api/orders  # BUG 3: the insert leaves out a NOT NULL column
rewynd ls --service dotnet-shop
```

`python3 check_recording.py -- <the rewynd run command above>` does all of this and checks the
recording through `rewynd show --json` and `rewynd diagnose --json`, printing TAP.

## What you see

From a run with `PORT=41021`:

```text
$ rewynd ls --service dotnet-shop
ID        METHOD  PATH          STATUS  DURATION  QUERIES  FLAGS
dffff2a4  POST    /api/orders   500     257ms     1        error
9941e63f  GET     /api/pay      502     152ms     1        error
d2941409  GET     /api/users    200     157ms     7        N+1
3da4f995  GET     /api/users/1  200     822ms     1

$ rewynd show 9941e63f
GET /api/pay  ->  502  (152ms)
id 9941e63f   trace 9941e63fce5e1a6def193d67e11610df

QUERIES (1)
      0ms  SELECT "o"."Total" FROM "Orders" AS "o" WHERE "o"."Id" = ? LIMIT ?

OUTBOUND (1)
     49ms  POST http://127.0.0.1:41021/stub/charge -> 502

LOGS (6)
  [information] Charging order 1 for 49.0
  [information] Start processing HTTP request POST http://127.0.0.1:41021/stub/charge
  [information] Sending HTTP request POST http://127.0.0.1:41021/stub/charge
  [information] Received HTTP response headers after 54.3003ms - 502
  [information] End processing HTTP request after 79.543ms - 502
  [warning] Payment provider answered 502

$ rewynd diagnose dffff2a4
POST /api/orders  ->  500  (257ms)
problems:
  - Microsoft.Data.Sqlite.SqliteException: SQLite Error 19: 'NOT NULL constraint failed: Orders.Item'.
  - DbUpdateException: An error occurred while saving the entity changes. See the inner exception for details.
  - query failed: INSERT INTO "Orders" ("Item", "Total", "UserId") VALUES (@p0, @p1, @p2) RETURNING "Id";
```

The first request on a fresh process is slow while the instrumentation and EF Core warm up. The
failed insert carries two exceptions, each once: SQLite's, recorded on the driver's span, and EF
Core's `DbUpdateException` that wraps it, which EF Core and the handler both log. The `HttpClient`
lines are .NET's own logging of the outbound call.

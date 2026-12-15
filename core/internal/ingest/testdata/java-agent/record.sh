#!/usr/bin/env bash
# Records examples/java-spring's four requests as the pinned OpenTelemetry Java agent exports
# them, once per database convention, into default/ and stable-database/ beside this script.
# README.md says what the files hold and when to record again.
#
#   (cd examples/java-spring && mvn package)   # builds the app and copies the pinned agent
#   core/internal/ingest/testdata/java-agent/record.sh
#
# Needs Java 25, python3 and curl. SERVER_PORT sets the app's port (default 8080).
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
app=$(cd "$here/../../../../../examples/java-spring" && pwd)
port=${SERVER_PORT:-8080}

# The recording machine's own OpenTelemetry settings must not shape the fixture.
for v in $(compgen -e | grep '^OTEL_' || true); do unset "$v"; done

record() {
  local out=$here/$1
  shift
  local tmp
  tmp=$(mktemp -d)
  rm -rf "$out"
  mkdir -p "$out"

  python3 -I "$here/sink.py" "$out" >"$tmp/sink-port" &
  local sink=$!
  until [ -s "$tmp/sink-port" ]; do sleep 0.1; done

  # rewynd run's environment, with two changes: the export goes to the sink, and each signal is
  # exported once, when the agent flushes at shutdown, so each run is one file per signal. The
  # resource keeps no attribute naming this machine, its user, paths or processes.
  (cd "$app" && exec env \
    OTEL_EXPORTER_OTLP_ENDPOINT="http://127.0.0.1:$(head -1 "$tmp/sink-port")" \
    OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf \
    OTEL_TRACES_EXPORTER=otlp OTEL_LOGS_EXPORTER=otlp OTEL_METRICS_EXPORTER=none \
    OTEL_BSP_SCHEDULE_DELAY=60000 OTEL_BLRP_SCHEDULE_DELAY=60000 \
    OTEL_RESOURCE_DISABLED_KEYS=host.name,host.id,host.arch,os.description,os.type,os.version,process.command_args,process.command_line,process.executable.path,process.pid,container.id \
    SERVER_PORT="$port" \
    java -javaagent:target/opentelemetry-javaagent.jar \
    -Dotel.instrumentation.jdbc.experimental.capture-query-parameters=true "$@" \
    -jar target/java-spring.jar --spring.main.log-startup-info=false) >"$tmp/app.log" 2>&1 &
  local java=$!
  until (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; do
    if ! kill -0 "$java" 2>/dev/null; then
      cat "$tmp/app.log" >&2
      echo "record.sh: the app exited before listening on $port" >&2
      exit 1
    fi
    sleep 0.25
  done

  curl -sS -o /dev/null "http://127.0.0.1:$port/api/users/1"
  curl -sS -o /dev/null "http://127.0.0.1:$port/api/users"
  curl -sS -o /dev/null "http://127.0.0.1:$port/api/pay"
  curl -sS -o /dev/null -X POST "http://127.0.0.1:$port/api/orders"

  kill -TERM "$java" # the agent exports everything it holds before the JVM exits
  wait "$java" || true
  kill "$sink"
  wait "$sink" 2>/dev/null || true

  if [ ! -s "$out/traces-1.binpb" ] || [ ! -s "$out/logs-1.binpb" ]; then
    cat "$tmp/app.log" >&2
    echo "record.sh: no traces or logs were exported into $out" >&2
    exit 1
  fi
  for s in "$HOME" "$(id -un)" "$(hostname)"; do
    if grep -rqaF -- "$s" "$out"; then
      echo "record.sh: $out holds \"$s\" from this machine; find what carries it and keep it out" >&2
      exit 1
    fi
  done
  rm -rf "$tmp"
  echo "recorded $(ls "$out" | tr '\n' ' ')into $out"
}

record default
record stable-database -Dotel.semconv-stability.opt-in=database

// The status bar (prototype rewynd-dashboard v1, component status-bar): what this dashboard is
// connected to (REQ-004). The version is the core's own `rewynd version`; the database path is the
// one the core resolved, REWYND_DB and REWYND_HOME included; the buffer is head's count against the
// capacity the core prunes to, never clamped.

import { useLocation } from "preact-iso/router";
import type { Meta } from "../api/types.ts";
import { capacity, connection, count } from "../state/connection.ts";
import type { View } from "./Shell.tsx";

export function StatusBar({ meta, view }: { meta: Meta; view: View }) {
  const { url } = useLocation();
  const n = count.value;
  const offline = connection.value === "offline";
  return (
    <footer class="statusbar" data-testid="statusbar">
      <span class="sb-item" data-testid="sb-version">
        rewynd <span class="v">{meta.version}</span>
      </span>
      <span class="sb-item sb-path" data-testid="sb-db" title={meta.db_path}>
        db <span class="v">{meta.db_path}</span>
      </span>
      <span class="sb-item" data-testid="sb-buffer">
        buffer{" "}
        <span class="v num">
          {n === null ? "—" : n} / {capacity.value}
        </span>
      </span>
      <span class="sb-item" data-testid="sb-otlp">
        OTLP <span class="v">{meta.otlp.http}</span> · gRPC <span class="v">{grpcLabel(meta.otlp.http, meta.otlp.grpc)}</span>
      </span>
      {view === "requests" && (
        <span class="sb-item sb-url">
          url <span class="v">{location.host + url}</span>
        </span>
      )}
      <span class="sb-item sb-keys" data-testid="sb-keys">
        {offline ? (
          "stale — reconnecting"
        ) : (
          <>
            <kbd>?</kbd> keys · <kbd>/</kbd> search · <kbd>e</kbd> next error
          </>
        )}
      </span>
    </footer>
  );
}

/** gRPC's address as the status bar shows it: "off" when disabled, ":<port>" beside an OTLP/HTTP address on the same host. */
export function grpcLabel(http: string, grpc: string | null): string {
  if (grpc === null) return "off";
  const host = (addr: string) => addr.slice(0, addr.lastIndexOf(":"));
  return host(grpc) === host(http) ? grpc.slice(grpc.lastIndexOf(":")) : grpc;
}

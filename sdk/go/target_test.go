package rewynd

import (
	"strings"
	"testing"
)

// TestExportTarget pins how the protocol and endpoint URL are resolved from WithEndpoint and the
// OpenTelemetry exporter environment.
func TestExportTarget(t *testing.T) {
	rewyndRun := map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4318",
		"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
		"OTEL_TRACES_EXPORTER":        "otlp",
		"OTEL_LOGS_EXPORTER":          "otlp",
		"OTEL_METRICS_EXPORTER":       "none",
	}
	with := func(base map[string]string, kv ...string) map[string]string {
		env := map[string]string{}
		for k, v := range base {
			env[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			env[kv[i]] = kv[i+1]
		}
		return env
	}

	tests := []struct {
		name         string
		env          map[string]string
		endpoint     string // WithEndpoint
		wantProtocol string
		wantURL      string
		wantErr      string
	}{
		{name: "zero config is plaintext gRPC to the local core",
			wantProtocol: "grpc", wantURL: "http://127.0.0.1:4317"},
		{name: "rewynd run env is OTLP/HTTP on /v1/traces", env: rewyndRun,
			wantProtocol: "http/protobuf", wantURL: "http://127.0.0.1:4318/v1/traces"},
		{name: "http/protobuf without an endpoint goes to the core's HTTP port",
			env:          map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf"},
			wantProtocol: "http/protobuf", wantURL: "http://127.0.0.1:4318/v1/traces"},
		{name: "generic endpoint is a base URL",
			env:          with(rewyndRun, "OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector:4318/otlp/"),
			wantProtocol: "http/protobuf", wantURL: "http://collector:4318/otlp/v1/traces"},
		{name: "traces endpoint is used as is",
			env:          with(rewyndRun, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://collector:4318/custom/traces"),
			wantProtocol: "http/protobuf", wantURL: "http://collector:4318/custom/traces"},
		{name: "traces endpoint without a path is the root path",
			env:          with(rewyndRun, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://collector:4318"),
			wantProtocol: "http/protobuf", wantURL: "http://collector:4318/"},
		{name: "traces protocol wins over the generic one",
			env:          with(rewyndRun, "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "grpc"),
			wantProtocol: "grpc", wantURL: "http://127.0.0.1:4318"},
		{name: "explicit grpc with an endpoint URL",
			env:          map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc", "OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4317"},
			wantProtocol: "grpc", wantURL: "http://127.0.0.1:4317"},
		{name: "unset protocol with an endpoint URL is grpc",
			env:          map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4317"},
			wantProtocol: "grpc", wantURL: "http://127.0.0.1:4317"},
		{name: "https endpoint keeps its scheme so TLS is used",
			env:          with(rewyndRun, "OTEL_EXPORTER_OTLP_ENDPOINT", "https://collector.example:4318"),
			wantProtocol: "http/protobuf", wantURL: "https://collector.example:4318/v1/traces"},
		{name: "bare host:port in the environment stays plaintext",
			env:          map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "127.0.0.1:4317"},
			wantProtocol: "grpc", wantURL: "http://127.0.0.1:4317"},
		{name: "WithEndpoint host:port is plaintext gRPC", endpoint: "127.0.0.1:5317",
			wantProtocol: "grpc", wantURL: "http://127.0.0.1:5317"},
		{name: "WithEndpoint wins over the rewynd run env", env: rewyndRun, endpoint: "127.0.0.1:5317",
			wantProtocol: "grpc", wantURL: "http://127.0.0.1:5317"},
		{name: "WithEndpoint https URL is gRPC over TLS", env: rewyndRun, endpoint: "https://core.example:4317",
			wantProtocol: "grpc", wantURL: "https://core.example:4317"},
		{name: "unsupported protocol is an error",
			env:     map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/json"},
			wantErr: `unsupported OTLP protocol "http/json"`},
		{name: "unsupported endpoint scheme is an error",
			env:     map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "ftp://collector:4317"},
			wantErr: "OTEL_EXPORTER_OTLP_ENDPOINT must be host:port or an http:// or https:// URL"},
		{name: "endpoint without a host is an error", endpoint: "http://",
			wantErr: "WithEndpoint must be host:port or an http:// or https:// URL"},
		{name: "errors never echo the endpoint, which can hold credentials",
			env:     map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "ftp://user:secret@collector"},
			wantErr: "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT must be host:port or an http:// or https:// URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			protocol, target, err := exportTarget(tt.endpoint)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
				}
				if strings.Contains(err.Error(), "secret") {
					t.Fatalf("err = %v echoes the endpoint", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("exportTarget: %v", err)
			}
			if protocol != tt.wantProtocol || target.String() != tt.wantURL {
				t.Errorf("exportTarget = %s %s, want %s %s", protocol, target, tt.wantProtocol, tt.wantURL)
			}
		})
	}
}

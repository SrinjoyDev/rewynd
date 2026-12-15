package rewynd

import (
	"context"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/protobuf/proto"
)

// These tests drive Start end to end against in-process OTLP receivers on ephemeral ports: an
// httptest server decoding OTLP/HTTP protobuf, and a gRPC TraceService.

// span is what a receiver saw: the resource's service.name and the span's name.
type span struct{ service, name string }

// receiver records every request an in-process OTLP receiver got.
type receiver struct {
	mu       sync.Mutex
	requests []string // "POST /v1/traces" for HTTP, "grpc" for gRPC
	spans    []span
	tls      []bool // per request: did it arrive over TLS
}

func (r *receiver) record(request string, overTLS bool, req *coltracepb.ExportTraceServiceRequest) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, request)
	r.tls = append(r.tls, overTLS)
	for _, rs := range req.GetResourceSpans() {
		var service string
		for _, kv := range rs.GetResource().GetAttributes() {
			if kv.GetKey() == "service.name" {
				service = kv.GetValue().GetStringValue()
			}
		}
		for _, ss := range rs.GetScopeSpans() {
			for _, s := range ss.GetSpans() {
				r.spans = append(r.spans, span{service: service, name: s.GetName()})
			}
		}
	}
}

func (r *receiver) snapshot() (requests []string, spans []span, overTLS []bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests), slices.Clone(r.spans), slices.Clone(r.tls)
}

// httpHandler is an OTLP/HTTP trace receiver like the core's: POST /v1/traces with a protobuf
// ExportTraceServiceRequest. Every request is recorded, so a wrong path shows up in failures.
func (r *receiver) httpHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		line := req.Method + " " + req.URL.Path
		if req.Method != http.MethodPost || req.URL.Path != "/v1/traces" {
			r.record(line, req.TLS != nil, nil)
			http.NotFound(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var msg coltracepb.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &msg); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.record(line, req.TLS != nil, &msg)
		resp, _ := proto.Marshal(&coltracepb.ExportTraceServiceResponse{})
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(resp)
	})
}

// traceService is an OTLP/gRPC trace receiver.
type traceService struct {
	coltracepb.UnimplementedTraceServiceServer
	rec *receiver
}

func (s *traceService) Export(ctx context.Context, req *coltracepb.ExportTraceServiceRequest) (*coltracepb.ExportTraceServiceResponse, error) {
	var overTLS bool
	if p, ok := peer.FromContext(ctx); ok {
		_, overTLS = p.AuthInfo.(credentials.TLSInfo)
	}
	s.rec.record("grpc", overTLS, req)
	return &coltracepb.ExportTraceServiceResponse{}, nil
}

// startHTTPReceiver serves OTLP/HTTP on an ephemeral 127.0.0.1 port; base is its http:// URL.
func startHTTPReceiver(t *testing.T) (rec *receiver, base string) {
	t.Helper()
	rec = &receiver{}
	srv := httptest.NewServer(rec.httpHandler())
	t.Cleanup(srv.Close)
	return rec, srv.URL
}

// startGRPCReceiver serves OTLP/gRPC on an ephemeral 127.0.0.1 port; addr is its host:port.
func startGRPCReceiver(t *testing.T, opts ...grpc.ServerOption) (rec *receiver, addr string) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rec = &receiver{}
	srv := grpc.NewServer(opts...)
	coltracepb.RegisterTraceServiceServer(srv, &traceService{rec: rec})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return rec, lis.Addr().String()
}

// clearEnv unsets every OTEL_* and REWYND_* variable for the test, restoring them afterwards,
// so the developer's or CI's environment cannot steer Start.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "OTEL_") || strings.HasPrefix(k, "REWYND_") {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}
}

// setRewyndRunEnv sets exactly what `rewynd run` (core/internal/cli/run.go childEnv) puts in the
// child's environment, with the receiver's address in place of 127.0.0.1:4318.
func setRewyndRunEnv(t *testing.T, endpoint string) {
	t.Helper()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", endpoint)
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_TRACES_EXPORTER", "otlp")
	t.Setenv("OTEL_LOGS_EXPORTER", "otlp")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
}

// emitAndShutdown ends one span through the global provider Start registered, then flushes with
// the returned shutdown, as a short-lived program would on exit.
func emitAndShutdown(t *testing.T, shutdown func(context.Context) error, name string) {
	t.Helper()
	_, s := otel.Tracer("rewynd-test").Start(context.Background(), name)
	s.End()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		t.Errorf("shutdown: %v", err)
	}
}

// writeCertPEM writes a TLS test server's certificate where OTEL_EXPORTER_OTLP_CERTIFICATE can
// point, so the exporter trusts it.
func writeCertPEM(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestStartUnderRewyndRun is the regression test for a service launched with `rewynd run`: the
// env it sets selects OTLP/HTTP at a base URL, and the span must land on /v1/traces.
func TestStartUnderRewyndRun(t *testing.T) {
	clearEnv(t)
	rec, base := startHTTPReceiver(t)
	setRewyndRunEnv(t, base)

	shutdown, err := Start(context.Background(), WithService("checkout"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	emitAndShutdown(t, shutdown, "GET /orders")

	requests, spans, _ := rec.snapshot()
	if want := []span{{service: "checkout", name: "GET /orders"}}; !slices.Equal(spans, want) {
		t.Errorf("spans received = %v, want %v (requests: %v)", spans, want, requests)
	}
	for _, r := range requests {
		if r != "POST /v1/traces" {
			t.Errorf("request %q, want only POST /v1/traces", r)
		}
	}
}

// TestStartDefaultsToGRPC covers the path without `rewynd run`: no OTLP protocol in the
// environment means OTLP/gRPC, to the WithEndpoint address or to an endpoint URL.
func TestStartDefaultsToGRPC(t *testing.T) {
	t.Run("no OTEL env, WithEndpoint host:port", func(t *testing.T) {
		clearEnv(t)
		rec, addr := startGRPCReceiver(t)

		shutdown, err := Start(context.Background(), WithEndpoint(addr), WithService("widgets"))
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		emitAndShutdown(t, shutdown, "GET /api/widgets")

		requests, spans, _ := rec.snapshot()
		if want := []span{{service: "widgets", name: "GET /api/widgets"}}; !slices.Equal(spans, want) {
			t.Errorf("spans received = %v, want %v (requests: %v)", spans, want, requests)
		}
	})

	t.Run("OTEL_SERVICE_NAME and an endpoint URL, protocol unset", func(t *testing.T) {
		clearEnv(t)
		rec, addr := startGRPCReceiver(t)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+addr)
		t.Setenv("OTEL_SERVICE_NAME", "billing")

		shutdown, err := Start(context.Background())
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		emitAndShutdown(t, shutdown, "charge")

		requests, spans, _ := rec.snapshot()
		if want := []span{{service: "billing", name: "charge"}}; !slices.Equal(spans, want) {
			t.Errorf("spans received = %v, want %v (requests: %v)", spans, want, requests)
		}
	})

	t.Run("OTEL_EXPORTER_OTLP_PROTOCOL=grpc", func(t *testing.T) {
		clearEnv(t)
		rec, addr := startGRPCReceiver(t)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+addr)
		t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "grpc")

		shutdown, err := Start(context.Background(), WithService("widgets"))
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		emitAndShutdown(t, shutdown, "query")

		requests, spans, _ := rec.snapshot()
		if want := []span{{service: "widgets", name: "query"}}; !slices.Equal(spans, want) {
			t.Errorf("spans received = %v, want %v (requests: %v)", spans, want, requests)
		}
	})
}

// TestWithEndpointWinsOverRewyndRunEnv keeps code that already calls WithEndpoint with an
// OTLP/gRPC host:port working when it is launched with `rewynd run`.
func TestWithEndpointWinsOverRewyndRunEnv(t *testing.T) {
	clearEnv(t)
	httpRec, base := startHTTPReceiver(t)
	grpcRec, addr := startGRPCReceiver(t)
	setRewyndRunEnv(t, base)

	shutdown, err := Start(context.Background(), WithEndpoint(addr), WithService("widgets"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	emitAndShutdown(t, shutdown, "GET /api/widgets")

	requests, spans, _ := grpcRec.snapshot()
	if want := []span{{service: "widgets", name: "GET /api/widgets"}}; !slices.Equal(spans, want) {
		t.Errorf("gRPC spans received = %v, want %v (requests: %v)", spans, want, requests)
	}
	if requests, _, _ := httpRec.snapshot(); len(requests) != 0 {
		t.Errorf("OTLP/HTTP receiver got %v, want nothing", requests)
	}
}

// TestStartDisabled checks REWYND_DISABLED makes Start a no-op: no provider registered, nothing
// exported, and a shutdown that succeeds.
func TestStartDisabled(t *testing.T) {
	clearEnv(t)
	rec, base := startHTTPReceiver(t)
	setRewyndRunEnv(t, base)
	t.Setenv("REWYND_DISABLED", "1")

	before := otel.GetTracerProvider()
	shutdown, err := Start(context.Background(), WithService("checkout"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if otel.GetTracerProvider() != before {
		t.Error("Start registered a tracer provider while REWYND_DISABLED was set")
	}
	emitAndShutdown(t, shutdown, "GET /orders")

	if requests, _, _ := rec.snapshot(); len(requests) != 0 {
		t.Errorf("receiver got %v, want nothing", requests)
	}
}

// TestHTTPSEndpointUsesTLS checks an https:// endpoint is sent over TLS, never forced to
// plaintext: from the environment over OTLP/HTTP, and from WithEndpoint over OTLP/gRPC while
// `rewynd run`'s plaintext http:// endpoint is also set.
func TestHTTPSEndpointUsesTLS(t *testing.T) {
	t.Run("OTEL_EXPORTER_OTLP_ENDPOINT https, http/protobuf", func(t *testing.T) {
		clearEnv(t)
		rec := &receiver{}
		srv := httptest.NewTLSServer(rec.httpHandler())
		t.Cleanup(srv.Close)
		setRewyndRunEnv(t, srv.URL) // https://127.0.0.1:<port>
		t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", writeCertPEM(t, srv))

		shutdown, err := Start(context.Background(), WithService("checkout"))
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		emitAndShutdown(t, shutdown, "GET /orders")

		requests, spans, overTLS := rec.snapshot()
		if want := []span{{service: "checkout", name: "GET /orders"}}; !slices.Equal(spans, want) {
			t.Errorf("spans received = %v, want %v (requests: %v)", spans, want, requests)
		}
		if slices.Contains(overTLS, false) {
			t.Errorf("requests over TLS = %v, want all true", overTLS)
		}
	})

	t.Run("WithEndpoint https, gRPC", func(t *testing.T) {
		clearEnv(t)
		// Reuse httptest's 127.0.0.1 certificate for a gRPC TLS server.
		certSrv := httptest.NewTLSServer(http.NotFoundHandler())
		t.Cleanup(certSrv.Close)
		rec, addr := startGRPCReceiver(t, grpc.Creds(credentials.NewServerTLSFromCert(&certSrv.TLS.Certificates[0])))
		httpRec, base := startHTTPReceiver(t)
		setRewyndRunEnv(t, base)
		t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", writeCertPEM(t, certSrv))

		shutdown, err := Start(context.Background(), WithEndpoint("https://"+addr), WithService("widgets"))
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		emitAndShutdown(t, shutdown, "GET /api/widgets")

		requests, spans, overTLS := rec.snapshot()
		if want := []span{{service: "widgets", name: "GET /api/widgets"}}; !slices.Equal(spans, want) {
			t.Errorf("gRPC TLS spans received = %v, want %v (requests: %v)", spans, want, requests)
		}
		if slices.Contains(overTLS, false) {
			t.Errorf("requests over TLS = %v, want all true", overTLS)
		}
		if requests, _, _ := httpRec.snapshot(); len(requests) != 0 {
			t.Errorf("OTLP/HTTP receiver got %v, want nothing", requests)
		}
	})
}

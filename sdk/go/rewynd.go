// Package rewynd wires a Go service's OpenTelemetry traces to a local rewynd core in one call.
//
// Go has no runtime auto-instrumentation, so unlike the Node and Python shims this is minimal
// setup, not zero setup: call Start at boot, then wrap your HTTP handler with otelhttp and your
// database with otelsql (or any OpenTelemetry instrumentation). Start owns the painful part —
// the exporter, resource, provider, batching, and flush-on-exit.
//
//	shutdown, _ := rewynd.Start(ctx)
//	defer shutdown(context.Background())
//	http.ListenAndServe(":8080", otelhttp.NewHandler(mux, "server"))
package rewynd

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

// Options configure Start; the zero value is the right default for local development.
type Options struct {
	// Service is the service.name reported to rewynd. Defaults to OTEL_SERVICE_NAME, then the
	// executable name.
	Service string
	// Endpoint is the OTLP/gRPC address of the rewynd core: host:port (plaintext), or an http://
	// (plaintext) or https:// (TLS) URL. When set it wins over the OTEL_EXPORTER_OTLP_*
	// environment; when empty, Start follows that environment, then 127.0.0.1:4317.
	Endpoint string
}

// Option mutates Options.
type Option func(*Options)

// WithService sets the reported service.name.
func WithService(name string) Option { return func(o *Options) { o.Service = name } }

// WithEndpoint points at a non-default rewynd core's OTLP/gRPC address: host:port (plaintext), or
// an http:// (plaintext) or https:// (TLS) URL.
func WithEndpoint(addr string) Option { return func(o *Options) { o.Endpoint = addr } }

// Start registers a global tracer provider that exports to a local rewynd core and returns a
// shutdown that flushes — call it on exit so short-lived programs don't lose spans. It is a
// no-op (and returns a no-op shutdown) when REWYND_DISABLED is set, so it is safe to leave in.
//
// Without WithEndpoint, Start follows the standard OpenTelemetry exporter environment, which
// `rewynd run` sets: OTEL_EXPORTER_OTLP_TRACES_PROTOCOL or OTEL_EXPORTER_OTLP_PROTOCOL picks
// grpc (the default) or http/protobuf, and OTEL_EXPORTER_OTLP_TRACES_ENDPOINT (used as is) or
// OTEL_EXPORTER_OTLP_ENDPOINT (a base URL; OTLP/HTTP appends /v1/traces) is where to send. With
// none of it set, spans go to 127.0.0.1:4317 over plaintext gRPC.
func Start(ctx context.Context, opts ...Option) (func(context.Context) error, error) {
	noop := func(context.Context) error { return nil }
	if os.Getenv("REWYND_DISABLED") != "" {
		return noop, nil
	}

	o := Options{Service: defaultService()}
	for _, fn := range opts {
		fn(&o)
	}

	exp, err := newExporter(ctx, o.Endpoint)
	if err != nil {
		return noop, err
	}

	res, err := resource.New(ctx, resource.WithAttributes(semconv.ServiceName(o.Service)))
	if err != nil {
		res = resource.NewSchemaless(semconv.ServiceName(o.Service))
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(tp)

	return tp.Shutdown, nil
}

func defaultService() string {
	if s := os.Getenv("OTEL_SERVICE_NAME"); s != "" {
		return s
	}
	if s := os.Getenv("REWYND_SERVICE"); s != "" {
		return s
	}
	if len(os.Args) > 0 {
		return filepath.Base(os.Args[0])
	}
	return "go-service"
}

const (
	protocolGRPC = "grpc"
	protocolHTTP = "http/protobuf"
	tracesPath   = "/v1/traces"
)

// newExporter builds the OTLP trace exporter for the protocol and endpoint exportTarget resolves.
// The endpoint is passed as a URL so its scheme decides TLS over any OTEL_EXPORTER_OTLP_INSECURE
// or endpoint the exporter reads from the environment; its other env settings (headers,
// certificates, compression, timeout) still apply.
func newExporter(ctx context.Context, endpoint string) (sdktrace.SpanExporter, error) {
	protocol, target, err := exportTarget(endpoint)
	if err != nil {
		return nil, err
	}
	if protocol == protocolHTTP {
		return otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(target.String()))
	}
	return otlptracegrpc.New(ctx, otlptracegrpc.WithEndpointURL(target.String()))
}

// exportTarget resolves the OTLP protocol and endpoint URL. An endpoint set in code is OTLP/gRPC,
// as it always has been. Otherwise the OpenTelemetry exporter environment decides: the
// per-signal variables first, the protocol defaulting to grpc, and the local core when no
// endpoint is set.
func exportTarget(endpoint string) (protocol string, target *url.URL, err error) {
	if endpoint != "" {
		target, err = parseEndpoint("WithEndpoint", endpoint)
		return protocolGRPC, target, err
	}

	protocol = cmp.Or(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL"), os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL"), protocolGRPC)
	if protocol != protocolGRPC && protocol != protocolHTTP {
		return "", nil, fmt.Errorf("rewynd: unsupported OTLP protocol %q, want %q or %q", protocol, protocolGRPC, protocolHTTP)
	}

	// For OTLP/HTTP the per-signal endpoint is used as is (an empty path is "/") and the generic
	// endpoint is a base URL the signal path is appended to. gRPC uses only the host.
	if e := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"); e != "" {
		target, err = parseEndpoint("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", e)
		if err == nil && protocol == protocolHTTP && target.Path == "" {
			target.Path = "/"
		}
		return protocol, target, err
	}
	if e := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); e != "" {
		target, err = parseEndpoint("OTEL_EXPORTER_OTLP_ENDPOINT", e)
		if err == nil && protocol == protocolHTTP {
			target.Path = path.Join(target.Path, tracesPath)
		}
		return protocol, target, err
	}

	if protocol == protocolHTTP {
		return protocol, &url.URL{Scheme: "http", Host: "127.0.0.1:4318", Path: tracesPath}, nil
	}
	return protocol, &url.URL{Scheme: "http", Host: "127.0.0.1:4317"}, nil
}

// parseEndpoint reads an endpoint as a URL whose scheme decides TLS: http:// is plaintext and
// https:// is TLS. A bare host:port, which earlier versions accepted, stays plaintext. The value
// is left out of errors because a URL can carry credentials.
func parseEndpoint(source, s string) (*url.URL, error) {
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("rewynd: %s must be host:port or an http:// or https:// URL", source)
	}
	return u, nil
}

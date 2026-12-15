package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protodelim"
	"google.golang.org/protobuf/proto"
)

// The default run is a contract: the agent benchmark (bench/agent-eval) grades agents against
// exactly what eval-seed records with no -fixtures. These tests run the real main in its own
// process against an OTLP/gRPC server that records every export, and compare the exports byte
// for byte with testdata/default-exports.binpb, recorded before -fixtures existed.

var update = flag.Bool("update", false, "rewrite testdata/default-exports.binpb from today's run (refused when CI is set)")

// mainHelperVar makes the re-executed test binary run eval-seed's main with the arguments it is given.
const mainHelperVar = "REWYND_EVAL_SEED_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(mainHelperVar) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

var defaultGolden = filepath.Join("testdata", "default-exports.binpb")

// deterministic encodes an export the same way every time (map entries sorted), so two runs that
// send the same messages give the same bytes.
var deterministic = protodelim.MarshalOptions{MarshalOptions: proto.MarshalOptions{Deterministic: true}}

// recorder is an OTLP/gRPC server that keeps every export it is sent, in arrival order.
type recorder struct {
	mu     sync.Mutex
	traces []*coltracepb.ExportTraceServiceRequest
	logs   []*collogspb.ExportLogsServiceRequest
}

type traceRecorder struct {
	coltracepb.UnimplementedTraceServiceServer
	*recorder
}

func (r traceRecorder) Export(_ context.Context, req *coltracepb.ExportTraceServiceRequest) (*coltracepb.ExportTraceServiceResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.traces = append(r.traces, proto.Clone(req).(*coltracepb.ExportTraceServiceRequest))
	return &coltracepb.ExportTraceServiceResponse{}, nil
}

type logRecorder struct {
	collogspb.UnimplementedLogsServiceServer
	*recorder
}

func (r logRecorder) Export(_ context.Context, req *collogspb.ExportLogsServiceRequest) (*collogspb.ExportLogsServiceResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, proto.Clone(req).(*collogspb.ExportLogsServiceRequest))
	return &collogspb.ExportLogsServiceResponse{}, nil
}

// startRecorder serves a recorder on a free loopback port until the test ends.
func startRecorder(t *testing.T) (*recorder, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	srv := grpc.NewServer()
	coltracepb.RegisterTraceServiceServer(srv, traceRecorder{recorder: rec})
	collogspb.RegisterLogsServiceServer(srv, logRecorder{recorder: rec})
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	return rec, ln.Addr().String()
}

// runMain runs `eval-seed <args>` as its own process and returns its stdout and stderr.
func runMain(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(os.Environ(), mainHelperVar+"=1")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	return out.String(), errb.String(), err
}

// TestDefaultRunUnchanged: with no -fixtures, eval-seed sends the five benchmark scenarios exactly
// as before, byte for byte, sends no logs, and prints the same one line.
func TestDefaultRunUnchanged(t *testing.T) {
	rec, addr := startRecorder(t)
	stdout, stderr, err := runMain(t, "-addr", addr)
	if err != nil {
		t.Fatalf("eval-seed -addr %s: %v\n%s", addr, err, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout %q, want nothing", stdout)
	}
	// log's standard prefix (date and time), then the line eval-seed has always printed.
	if !regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d seeded 5 benchmark scenarios\n$`).MatchString(stderr) {
		t.Errorf("stderr %q, want the log line \"seeded 5 benchmark scenarios\"", stderr)
	}
	if len(rec.logs) != 0 {
		t.Errorf("%d log exports, want none", len(rec.logs))
	}

	var got bytes.Buffer
	for _, req := range rec.traces {
		if _, err := deterministic.MarshalTo(&got, req); err != nil {
			t.Fatal(err)
		}
	}
	if *update {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is refused when CI is set: the golden is the contract")
		}
		if err := os.WriteFile(defaultGolden, got.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s: %d exports, %d bytes", defaultGolden, len(rec.traces), got.Len())
		return
	}
	want, err := os.ReadFile(defaultGolden)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(got.Bytes(), want) {
		return
	}
	golden := readExports(t, want)
	if len(golden) != len(rec.traces) {
		t.Fatalf("%d trace exports, want the golden's %d", len(rec.traces), len(golden))
	}
	for k := range golden {
		if !proto.Equal(rec.traces[k], golden[k]) {
			t.Errorf("trace export %d differs from the golden's", k+1)
		}
	}
	t.Errorf("the exports' bytes differ from %s", defaultGolden)
}

// readExports decodes the length-delimited trace exports of a golden file.
func readExports(t *testing.T, b []byte) []*coltracepb.ExportTraceServiceRequest {
	t.Helper()
	var out []*coltracepb.ExportTraceServiceRequest
	r := bufio.NewReader(bytes.NewReader(b))
	for {
		req := &coltracepb.ExportTraceServiceRequest{}
		err := protodelim.UnmarshalFrom(r, req)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("golden: %v", err)
		}
		out = append(out, req)
	}
}

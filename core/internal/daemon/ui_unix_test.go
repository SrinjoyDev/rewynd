//go:build !windows

package daemon

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// TestDashboardServesBesideOTLP is AC-1 and AC-8 on a running core: the dashboard answers on its
// own address with its HTML and meta, while OTLP/HTTP and OTLP/gRPC behave exactly as before.
func TestDashboardServesBesideOTLP(t *testing.T) {
	home := filepath.Join(t.TempDir(), "rewynd")
	t.Setenv("REWYND_MAX_REQUESTS", "250")
	var ran Options
	logged := runCore(t, home, Options{UI: true, Version: "9.9.9-test"}, func(o Options) {
		ran = o
		res, body := get(t, "http://"+o.UIAddr+"/")
		if res.StatusCode != http.StatusOK || !strings.HasPrefix(body, "<!doctype html>") || res.Header.Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("GET / = %d %q", res.StatusCode, body)
		}
		meta := getMeta(t, o.UIAddr)
		want := map[string]any{
			"product": "rewynd", "version": "9.9.9-test", "db_path": config.DBPath(), "capacity": float64(250),
			"ui_url": "http://" + o.UIAddr + "/", "schema_version": float64(2), "api_version": float64(1),
			"otlp": map[string]any{"http": o.Addr, "grpc": o.GRPCAddr},
		}
		for k, v := range want {
			if fmt.Sprint(meta[k]) != fmt.Sprint(v) {
				t.Errorf("meta %s = %v, want %v", k, meta[k], v)
			}
		}
		if id, _ := meta["build_id"].(string); !regexp.MustCompile(`^9\.9\.9-test\+[0-9a-f]{12}$`).MatchString(id) {
			t.Errorf("build_id = %q", meta["build_id"])
		}

		// OTLP/HTTP: an export is stored, any other path is 404, exactly as before.
		if status := postTrace(t, o.Addr, 1); status != http.StatusOK {
			t.Errorf("POST /v1/traces = %d", status)
		}
		for _, path := range []string{"/", "/api/v1/meta", "/v1/metrics"} {
			if res, _ := get(t, "http://"+o.Addr+path); res.StatusCode != http.StatusNotFound {
				t.Errorf("GET %s on OTLP/HTTP = %d, want 404", path, res.StatusCode)
			}
		}
		// OTLP/gRPC: an export through a real gRPC client is stored.
		conn, err := grpc.NewClient(o.GRPCAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := coltracepb.NewTraceServiceClient(conn).Export(ctx, traceExport(2)); err != nil {
			t.Errorf("gRPC export: %v", err)
		}
		if head := getHead(t, o.UIAddr); head["count"] != float64(2) {
			t.Errorf("after an HTTP and a gRPC export, head = %v, want count 2", head)
		}
	})
	want := fmt.Sprintf("rewynd core listening on %s (OTLP/HTTP) and %s (OTLP/gRPC) — dashboard http://%s/ — db %s\n",
		ran.Addr, ran.GRPCAddr, ran.UIAddr, config.DBPath())
	if logged != want {
		t.Errorf("stderr = %q, want only the startup line %q", logged, want)
	}
}

// TestMetaNamesTheDatabaseREWYND_DBChose is AC-8: db_path is the database the core opened,
// honouring REWYND_DB as config.DBPath does.
func TestMetaNamesTheDatabaseREWYND_DBChose(t *testing.T) {
	home := filepath.Join(t.TempDir(), "rewynd")
	db := filepath.Join(t.TempDir(), "elsewhere", "mine.sqlite")
	t.Setenv("REWYND_DB", db)
	logged := runCore(t, home, Options{UI: true, DBPath: db}, func(o Options) {
		if got := getMeta(t, o.UIAddr)["db_path"]; got != db || config.DBPath() != db {
			t.Errorf("meta db_path = %v, config.DBPath() = %s, want %s", got, config.DBPath(), db)
		}
	})
	if !strings.HasSuffix(logged, " — db "+db+"\n") {
		t.Errorf("startup line does not name %s: %q", db, logged)
	}
}

// TestNoDashboardBindsNothing is AC-1 for --no-ui and REWYND_UI_ADDR=off, which both reach the
// daemon as UI false: nothing listens on the dashboard's address, OTLP ingest works, and the
// startup line reads "dashboard disabled".
func TestNoDashboardBindsNothing(t *testing.T) {
	uiAddr := freeAddr(t)
	logged := runCore(t, filepath.Join(t.TempDir(), "rewynd"), Options{UI: false, UIAddr: uiAddr}, func(o Options) {
		if c, err := net.DialTimeout("tcp", uiAddr, 300*time.Millisecond); err == nil {
			c.Close()
			t.Errorf("something listens on %s with the dashboard off", uiAddr)
		}
		if status := postTrace(t, o.Addr, 1); status != http.StatusOK {
			t.Errorf("POST /v1/traces = %d", status)
		}
	})
	if !strings.Contains(logged, " (OTLP/gRPC) — dashboard disabled — db ") || strings.Count(logged, "\n") != 1 {
		t.Errorf("stderr = %q, want one startup line reading dashboard disabled", logged)
	}
}

// TestBusyDashboardPortKeepsRecording is AC-3: with the dashboard's port taken, the core still
// binds OTLP and ingests, prints one line naming the address and the error, and its startup line
// reads "dashboard disabled".
func TestBusyDashboardPortKeepsRecording(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	uiAddr := held.Addr().String()
	home := filepath.Join(t.TempDir(), "rewynd")
	logged := runCore(t, home, Options{UI: true, UIAddr: uiAddr}, func(o Options) {
		if status := postTrace(t, o.Addr, 1); status != http.StatusOK {
			t.Errorf("POST /v1/traces = %d", status)
		}
		st, err := store.Open(config.DBPath())
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if n, _ := st.Count(); n != 1 {
			t.Errorf("recorded %d requests, want 1", n)
		}
	})
	lines := strings.Split(strings.TrimSuffix(logged, "\n"), "\n")
	wantBusy := fmt.Sprintf("rewynd: dashboard disabled (%s unavailable: listen tcp %s: bind: address already in use)", uiAddr, uiAddr)
	if len(lines) != 2 || lines[0] != wantBusy || !strings.Contains(lines[1], " — dashboard disabled — db ") {
		t.Errorf("stderr:\n%s\nwant exactly:\n%s\nand a startup line reading dashboard disabled", logged, wantBusy)
	}
}

// TestBusyGRPCPortIsNamedDisabled: with gRPC's port taken, the startup line and meta say so.
func TestBusyGRPCPortIsNamedDisabled(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	logged := runCore(t, filepath.Join(t.TempDir(), "rewynd"), Options{UI: true, GRPCAddr: held.Addr().String()}, func(o Options) {
		if otlp := getMeta(t, o.UIAddr)["otlp"].(map[string]any); otlp["grpc"] != nil || otlp["http"] != o.Addr {
			t.Errorf("meta otlp = %v, want http %s and grpc null", otlp, o.Addr)
		}
	})
	if !regexp.MustCompile(`(?m)^rewynd core listening on 127\.0\.0\.1:\d+ \(OTLP/HTTP\) \(OTLP/gRPC disabled\) — dashboard http://127\.0\.0\.1:\d+/ — db `).MatchString(logged) {
		t.Errorf("stderr = %q", logged)
	}
}

// TestRacingCoreExitsBeforeBindingGRPCOrTheDashboard is AC-3: a second core started beside a
// running one fails on the OTLP/HTTP bind before it tries gRPC or the dashboard. Its gRPC and
// dashboard addresses are the running core's, so had it tried them it would have said so.
func TestRacingCoreExitsBeforeBindingGRPCOrTheDashboard(t *testing.T) {
	runCore(t, filepath.Join(t.TempDir(), "rewynd"), Options{UI: true}, func(o Options) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		first := os.Stderr
		os.Stderr = w
		start := time.Now()
		err = Run(context.Background(), o)
		os.Stderr = first
		w.Close()
		second, _ := io.ReadAll(r)
		if err == nil || !strings.Contains(err.Error(), "address already in use") || !strings.Contains(err.Error(), o.Addr) {
			t.Errorf("second core: %v, want the OTLP/HTTP bind error", err)
		}
		if len(second) != 0 || time.Since(start) > 3*time.Second {
			t.Errorf("second core wrote %q and took %v; it must exit at once, binding nothing else", second, time.Since(start))
		}
		if head := getHead(t, o.UIAddr); head["api_version"] != float64(1) {
			t.Errorf("the first core's dashboard after the race: %v", head)
		}
	})
}

// TestNonLoopbackDashboardIsRefusedBeforeAnything: a caller passing a non-loopback dashboard
// address gets the loopback error before any directory is made or port bound.
func TestNonLoopbackDashboardIsRefusedBeforeAnything(t *testing.T) {
	home := filepath.Join(t.TempDir(), "rewynd")
	t.Setenv("REWYND_HOME", home)
	t.Setenv("REWYND_DB", "")
	held, err := net.Listen("tcp", "127.0.0.1:0") // a bind attempt would fail on this instead
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	for _, addr := range []string{"0.0.0.0:4319", ":4319", "192.168.1.20:4319", "[::]:4319", "example.com:4319"} {
		err := Run(context.Background(), Options{Addr: held.Addr().String(), GRPCAddr: held.Addr().String(), UI: true, UIAddr: addr})
		if !errors.Is(err, config.ErrNotLoopback) {
			t.Errorf("UIAddr %q: %v, want %v", addr, err, config.ErrNotLoopback)
		}
	}
	if _, err := os.Stat(home); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a refused start created the data directory: %v", err)
	}
}

// TestTokenChangesOnEveryStart is AC-6: each core start makes a new mutation token.
func TestTokenChangesOnEveryStart(t *testing.T) {
	home := filepath.Join(t.TempDir(), "rewynd")
	var tokens []string
	for range 2 {
		runCore(t, home, Options{UI: true}, func(o Options) {
			tokens = append(tokens, getMeta(t, o.UIAddr)["token"].(string))
		})
	}
	if len(tokens) != 2 || tokens[0] == tokens[1] || len(tokens[0]) != 64 {
		t.Errorf("tokens of two starts = %q, want two different 64-hex tokens", tokens)
	}
}

// TestDashboardServerLimits: the dashboard's server has the scale checklist's timeouts and header
// limit, and its own error log.
func TestDashboardServerLimits(t *testing.T) {
	s := newUIServer(http.NotFoundHandler())
	if s.ReadHeaderTimeout != 5*time.Second || s.ReadTimeout != 10*time.Second || s.WriteTimeout != 30*time.Second ||
		s.IdleTimeout != 60*time.Second || s.MaxHeaderBytes != 64<<10 || s.ErrorLog == nil {
		t.Errorf("dashboard server limits: header %v, read %v, write %v, idle %v, max header %d, error log %v",
			s.ReadHeaderTimeout, s.ReadTimeout, s.WriteTimeout, s.IdleTimeout, s.MaxHeaderBytes, s.ErrorLog)
	}
}

// TestDashboardFaultsNeverStopRecording is AC-9 (NFR-017): while an OTLP client posts without
// pause, a client that stops reading a large asset is cut off by the 30 s write timeout, 100
// dashboard connections poll the head, and a handler panics. Every export succeeds throughout,
// the prune loop keeps pruning, the panic is a 500 with one log line, and every poll answers.
func TestDashboardFaultsNeverStopRecording(t *testing.T) {
	if testing.Short() {
		t.Skip("runs past the dashboard's 30 s write timeout")
	}
	const bigSize = 64 << 20 // far more than the loopback socket buffers hold
	assets := faultAssets{fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html>\n")},
		"assets/big.js": {Data: make([]byte, bigSize)},
	}}
	home := filepath.Join(t.TempDir(), "rewynd")
	var posted, postFailures, polls, pollFailures, prunes atomic.Int64
	logged := runCore(t, home, Options{UI: true, UIAssets: assets, MaxRequests: 5}, func(o Options) {
		ctx, stop := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		loop := func(every time.Duration, f func()) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for ctx.Err() == nil {
					f()
					time.Sleep(every)
				}
			}()
		}

		// An OTLP client posting a new request every 20 ms.
		loop(20*time.Millisecond, func() {
			if postTrace(t, o.Addr, int(posted.Add(1))) != http.StatusOK {
				postFailures.Add(1)
			}
		})
		// The prune loop keeps the buffer at 5 every 15 s: each prune is a fall in the count.
		reader, err := store.Open(config.DBPath())
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		last := 0
		loop(100*time.Millisecond, func() {
			if n, err := reader.Count(); err == nil {
				if n < last {
					prunes.Add(1)
				}
				last = n
			}
		})

		// A client that asks for 64 MiB and never reads it.
		stalled, err := net.Dial("tcp", o.UIAddr)
		if err != nil {
			t.Fatal(err)
		}
		defer stalled.Close()
		fmt.Fprintf(stalled, "GET /assets/big.js HTTP/1.1\r\nHost: %s\r\n\r\n", o.UIAddr)
		stalledAt := time.Now()

		// A handler that panics.
		res, body := get(t, "http://"+o.UIAddr+"/assets/panic.js")
		if res.StatusCode != http.StatusInternalServerError || !strings.Contains(body, "urn:rewynd:problem:internal") || strings.Contains(body, "secret") {
			t.Errorf("the panicking handler answered %d %s", res.StatusCode, body)
		}

		// 100 dashboard connections, each polling the head on its own keep-alive connection.
		for range 100 {
			client := &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}
			loop(100*time.Millisecond, func() {
				polls.Add(1)
				res, err := client.Get("http://" + o.UIAddr + "/api/v1/head")
				if err != nil {
					pollFailures.Add(1)
					return
				}
				_, _ = io.Copy(io.Discard, res.Body)
				res.Body.Close()
				if res.StatusCode != http.StatusOK {
					pollFailures.Add(1)
				}
			})
		}

		time.Sleep(time.Until(stalledAt.Add(33 * time.Second)))
		// The server stopped writing at its 30 s write timeout and closed the connection: what the
		// socket buffers held arrives, then the end, well short of the 64 MiB.
		_ = stalled.SetReadDeadline(time.Now().Add(10 * time.Second))
		n, err := io.Copy(io.Discard, stalled)
		var ne net.Error
		if n >= bigSize || (err != nil && errors.As(err, &ne) && ne.Timeout()) {
			t.Errorf("the stalled client read %d of %d bytes (%v); the write timeout did not cut it off", n, bigSize, err)
		}
		t.Logf("the stalled client was cut off after %d of %d bytes (%v)", n, bigSize, err)
		stop()
		wg.Wait()
	})

	t.Logf("OTLP exports: %d, %d failed; head polls on 100 connections: %d, %d failed; prunes: %d",
		posted.Load(), postFailures.Load(), polls.Load(), pollFailures.Load(), prunes.Load())
	if postFailures.Load() != 0 || posted.Load() < 1000 {
		t.Errorf("OTLP exports: %d of %d failed; want every one of 1000 or more to succeed", postFailures.Load(), posted.Load())
	}
	if prunes.Load() < 2 {
		t.Errorf("the prune loop pruned %d times in 33 s, want 2", prunes.Load())
	}
	if pollFailures.Load() != 0 || polls.Load() < 10000 {
		t.Errorf("head polls: %d of %d failed", pollFailures.Load(), polls.Load())
	}
	if want := "rewynd: dashboard recovered 1 panic in GET /assets/{file...}: *errors.errorString\n"; withoutStartupLine(t, logged) != want {
		t.Errorf("stderr = %q, want only %q", logged, want)
	}
}

// faultAssets panics when assets/panic.js is opened, as a handler bug would.
type faultAssets struct{ fs.FS }

func (f faultAssets) Open(name string) (fs.File, error) {
	if name == "assets/panic.js" {
		panic(errors.New("a recorded secret in a panic"))
	}
	return f.FS.Open(name)
}

func get(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func getJSON(t *testing.T, url string) map[string]any {
	t.Helper()
	res, body := get(t, url)
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d %s (%v)", url, res.StatusCode, body, err)
	}
	return m
}

func getMeta(t *testing.T, uiAddr string) map[string]any {
	return getJSON(t, "http://"+uiAddr+"/api/v1/meta")
}

func getHead(t *testing.T, uiAddr string) map[string]any {
	return getJSON(t, "http://"+uiAddr+"/api/v1/head")
}

// traceExport is one HTTP server span, request n.
func traceExport(n int) *coltracepb.ExportTraceServiceRequest {
	traceID := make([]byte, 16)
	binary.BigEndian.PutUint64(traceID[8:], uint64(n))
	str := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	start := uint64(time.Now().UnixNano())
	return &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{str("service.name", "api")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId: traceID, SpanId: traceID[8:], Name: "GET /x", Kind: tracepb.Span_SPAN_KIND_SERVER,
			StartTimeUnixNano: start, EndTimeUnixNano: start + 1e6,
			Attributes: []*commonpb.KeyValue{str("http.request.method", "GET"), str("url.path", "/x")},
		}}}},
	}}}
}

// postTrace exports request n over OTLP/HTTP and returns the status.
func postTrace(t *testing.T, addr string, n int) int {
	body, err := proto.Marshal(traceExport(n))
	if err != nil {
		t.Error(err)
		return 0
	}
	res, err := http.Post("http://"+addr+"/v1/traces", "application/x-protobuf", bytes.NewReader(body))
	if err != nil {
		return 0
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	return res.StatusCode
}

// TestDashboardServerFailureLeavesRecording (NFR-017): if the dashboard's server stops on an
// error, it says so in one line and returns, and nothing reaches the core's error channel, so
// OTLP ingest and pruning carry on.
func TestDashboardServerFailureLeavesRecording(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	done := make(chan struct{})
	go func() {
		serveDashboard(newUIServer(http.NotFoundHandler()), brokenListener{})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("serveDashboard did not return after its listener failed")
	}
	os.Stderr = stderr
	w.Close()
	logged, _ := io.ReadAll(r)
	if want := "rewynd: dashboard stopped (127.0.0.1:4319: the listener broke); recording continues\n"; string(logged) != want {
		t.Errorf("stderr = %q, want %q", logged, want)
	}
}

// brokenListener fails every Accept with an error that is not temporary.
type brokenListener struct{}

func (brokenListener) Accept() (net.Conn, error) { return nil, errors.New("the listener broke") }
func (brokenListener) Close() error              { return nil }
func (brokenListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 4319} }

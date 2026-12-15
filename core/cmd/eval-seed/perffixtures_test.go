package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/SrinjoyDev/rewynd/core/internal/otlp"
	"github.com/SrinjoyDev/rewynd/core/internal/perftest"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// TestPerfFixtures runs `eval-seed -fixtures perf -requests 1000` against the core's real OTLP/gRPC
// server: the store then holds D-14's 1,000-request set, each request with its 20 spans, 10 queries
// and 5 logs at its fixed id and time, and eval-seed prints the database's size, which equals the
// files' size once the last export is answered.
func TestPerfFixtures(t *testing.T) {
	db := filepath.Join(t.TempDir(), "rewynd.sqlite")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := otlp.NewGRPCServer(st)
	go func() { _ = srv.Serve(ln) }()
	defer srv.Stop()

	t.Setenv("REWYND_DB", db)
	stdout, stderr, err := runMain(t, "-addr", ln.Addr().String(), "-fixtures", "perf", "-requests", "1000")
	if err != nil {
		t.Fatalf("eval-seed -fixtures perf -requests 1000: %v\n%s", err, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout %q, want nothing", stdout)
	}
	lines := regexp.MustCompile(`(?m)^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d (.*)$`).FindAllStringSubmatch(stderr, -1)
	if len(lines) != 2 || !regexp.MustCompile(`^seeded 1000 perf requests \(D-14: 20 spans, 10 queries and 5 logs each\) in [\d.]+ s, \d+ requests/s$`).MatchString(lines[0][1]) {
		t.Fatalf("stderr %q, want the seeded line and the database's size", stderr)
	}
	size := regexp.MustCompile(`^database (.+): (\d+) bytes and (\d+) bytes of write-ahead log, (\d+) bytes \([\d.]+ MiB\) in all$`).FindStringSubmatch(lines[1][1])
	if size == nil || size[1] != db {
		t.Fatalf("%q, want the size of %s", lines[1][1], db)
	}
	fi, err := os.Stat(db)
	if err != nil {
		t.Fatal(err)
	}
	if size[2] != strconv.FormatInt(fi.Size(), 10) {
		t.Errorf("printed %s bytes, the file holds %d", size[2], fi.Size())
	}
	if a, b, all := atoi(t, size[2]), atoi(t, size[3]), atoi(t, size[4]); a+b != all || a == 0 {
		t.Errorf("%d + %d bytes printed as %d in all", a, b, all)
	}

	listed, err := st.ListRequests(store.ListOptions{Limit: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1000 {
		t.Fatalf("%d requests recorded, want 1000", len(listed))
	}
	for k, r := range listed {
		i := 999 - k // newest first
		if r.ID != perftest.TraceID(i) || r.StartedAt != perftest.Start(i) {
			t.Fatalf("request %d is %s at %d, want %s at %d", i, r.ID, r.StartedAt, perftest.TraceID(i), perftest.Start(i))
		}
		if r.Counts.Queries != perftest.Queries || r.Counts.Outbound != perftest.Outbound || r.Counts.Logs != perftest.Logs {
			t.Fatalf("request %d has %+v, want D-14's 10 queries, 4 outbound calls and 5 logs", i, r.Counts)
		}
	}
	full, err := st.GetRequest(perftest.TraceID(0))
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Spans) != perftest.Spans {
		t.Errorf("request 0 has %d spans, want %d", len(full.Spans), perftest.Spans)
	}
}

func atoi(t *testing.T, s string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPerfFixturesAreFixed: two runs of the 1,000-request set send the same bytes, two trace and two
// log exports, every span within the set's fixed time: from Base to the last request's start plus
// the longest request, 1.5 s.
func TestPerfFixturesAreFixed(t *testing.T) {
	var runs [2][]byte
	for k := range runs {
		rec, addr := startRecorder(t)
		conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		if err := seedPerf(conn, 1000); err != nil {
			t.Fatal(err)
		}
		conn.Close()
		if len(rec.traces) != 2 || len(rec.logs) != 2 {
			t.Fatalf("%d trace and %d log exports, want 2 and 2", len(rec.traces), len(rec.logs))
		}
		var b bytes.Buffer
		spans := 0
		for _, req := range rec.traces {
			for _, rs := range req.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					for _, sp := range ss.Spans {
						spans++
						if start := int64(sp.StartTimeUnixNano); start < perftest.Base || start >= perftest.Start(999)+1_500_000_000 {
							t.Fatalf("span %q starts at %d, outside the set's fixed time", sp.Name, start)
						}
					}
				}
			}
			if _, err := deterministic.MarshalTo(&b, req); err != nil {
				t.Fatal(err)
			}
		}
		for _, req := range rec.logs {
			if _, err := deterministic.MarshalTo(&b, req); err != nil {
				t.Fatal(err)
			}
		}
		if spans != 1000*perftest.Spans {
			t.Fatalf("%d spans sent, want %d", spans, 1000*perftest.Spans)
		}
		runs[k] = b.Bytes()
	}
	if !bytes.Equal(runs[0], runs[1]) {
		t.Error("two runs of -fixtures perf sent different bytes")
	}
}

// TestPerfFixturesRefusals: the perf set takes exactly -requests 1000 or 50000, and -requests means
// nothing without it. Each refusal exits 1 before anything is sent. A database eval-seed cannot find
// after seeding fails the run, saying where it looked.
func TestPerfFixturesRefusals(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-fixtures", "perf"}, "-fixtures perf needs -requests 1000 or 50000, not 0"},
		{[]string{"-fixtures", "perf", "-requests", "2000"}, "-fixtures perf needs -requests 1000 or 50000, not 2000"},
		{[]string{"-requests", "1000"}, "-requests is for -fixtures perf"},
		{[]string{"-fixtures", "dashboard", "-requests", "1000"}, "-requests is for -fixtures perf"},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			rec, addr := startRecorder(t)
			_, stderr, err := runMain(t, append([]string{"-addr", addr}, c.args...)...)
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(stderr, c.want) {
				t.Fatalf("err %v, stderr %q; want exit status 1 and %q", err, stderr, c.want)
			}
			if len(rec.traces)+len(rec.logs) != 0 {
				t.Errorf("%d exports sent, want none", len(rec.traces)+len(rec.logs))
			}
		})
	}

	t.Run("no database where the core's would be", func(t *testing.T) {
		_, addr := startRecorder(t)
		missing := filepath.Join(t.TempDir(), "none.sqlite")
		t.Setenv("REWYND_DB", missing)
		_, stderr, err := runMain(t, "-addr", addr, "-fixtures", "perf", "-requests", "1000")
		var exit *exec.ExitError
		want := fmt.Sprintf("the database at %s:", missing)
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(stderr, want) || !strings.Contains(stderr, "run eval-seed with the core's REWYND_HOME or REWYND_DB") {
			t.Fatalf("err %v, stderr %q; want exit status 1 naming %s", err, stderr, missing)
		}
	})
}

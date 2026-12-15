package otlp

import (
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// TestHTTPReceiverStoresTraces drives the OTLP/HTTP path: POST a marshalled trace export to the
// handler and assert the request is recorded (the gRPC path has its own test).
func TestHTTPReceiverStoresTraces(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	body, err := proto.Marshal(&coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
				strAttr("service.name", "api"),
			}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
				TraceId: []byte("trace-id-16bytes"), SpanId: []byte("span8byt"),
				Name: "GET /api/orders", Kind: tracepb.Span_SPAN_KIND_SERVER,
				StartTimeUnixNano: 1_000_000, EndTimeUnixNano: 4_000_000,
				Attributes: []*commonpb.KeyValue{
					strAttr("http.request.method", "GET"),
					strAttr("url.path", "/api/orders"),
					intAttr("http.response.status_code", 200),
				},
			}}}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(NewReceiver(st).Handler())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/v1/traces", "application/x-protobuf", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	reqs, err := st.ListRequests(store.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 1 || reqs[0].Path != "/api/orders" || reqs[0].Service != "api" {
		t.Fatalf("expected the request recorded, got %+v", reqs)
	}
}

func TestHTTPReceiverRejectsGarbage(t *testing.T) {
	st, _ := store.Open(filepath.Join(t.TempDir(), "t.sqlite"))
	defer st.Close()
	srv := httptest.NewServer(NewReceiver(st).Handler())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/v1/traces", "application/x-protobuf", bytes.NewReader([]byte("not protobuf")))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("garbage body should be 400, got %d", resp.StatusCode)
	}
}

// The receiver's body limits, as the contract states them (NFR-006, threat T11).
const (
	rawLimit     = 32 << 20 // a request body as sent
	inflateLimit = 64 << 20 // a gzip request body once decoded
)

// TestHTTPReceiverRefusesBrowserOriginatedTraces is the regression for NFR-006 (threat T6): any web
// page can make the developer's browser post OTLP to 127.0.0.1:4318, and at d72bf91 the receiver
// stored it as recorded truth. Browsers mark such posts with Origin or a Sec-Fetch-Site other than
// "none"; server-side exporters send neither, so exactly those are refused: 403, no body, nothing
// stored.
func TestHTTPReceiverRefusesBrowserOriginatedTraces(t *testing.T) {
	cases := []struct {
		name   string
		header http.Header
		stored bool
	}{
		{"Origin of another site", http.Header{"Origin": {"https://attacker.example"}}, false},
		{"Origin null from a sandboxed page", http.Header{"Origin": {"null"}}, false},
		{"Origin of the receiver itself", http.Header{"Origin": {"http://127.0.0.1:4318"}}, false},
		{"Sec-Fetch-Site cross-site", http.Header{"Sec-Fetch-Site": {"cross-site"}}, false},
		{"Sec-Fetch-Site same-site", http.Header{"Sec-Fetch-Site": {"same-site"}}, false},
		{"Sec-Fetch-Site same-origin", http.Header{"Sec-Fetch-Site": {"same-origin"}}, false},
		{"Sec-Fetch-Site none with an Origin", http.Header{"Sec-Fetch-Site": {"none"}, "Origin": {"https://attacker.example"}}, false},
		{"Sec-Fetch-Site none", http.Header{"Sec-Fetch-Site": {"none"}}, true},
		{"no browser headers", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := openStore(t)
			srv := httptest.NewServer(NewReceiver(st).Handler())
			defer srv.Close()

			body, id := traceExport(t, 1, "/api/orders")
			status, respBody, err := post(srv.URL+"/v1/traces", bytes.NewReader(body), tc.header)
			if err != nil {
				t.Fatal(err)
			}
			n, err := st.Count()
			if err != nil {
				t.Fatal(err)
			}
			if !tc.stored {
				if status != http.StatusForbidden || len(respBody) != 0 {
					t.Errorf("status = %d, body = %q; want 403 with no body", status, respBody)
				}
				if n != 0 {
					t.Errorf("%d requests stored; want none", n)
				}
				return
			}
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200", status)
			}
			if r, err := st.GetRequest(id); err != nil || r.Path != "/api/orders" {
				t.Fatalf("export not stored as sent: %+v, %v", r, err)
			}
		})
	}
}

// TestHTTPReceiverRefusesBrowserOriginatedLogs applies the same rule to /v1/logs: a browser cannot
// attach forged log lines to a recorded request, while the app's own exporter still can.
func TestHTTPReceiverRefusesBrowserOriginatedLogs(t *testing.T) {
	st := openStore(t)
	srv := httptest.NewServer(NewReceiver(st).Handler())
	defer srv.Close()

	traces, id := traceExport(t, 1, "/api/orders")
	if status, _, err := post(srv.URL+"/v1/traces", bytes.NewReader(traces), nil); err != nil || status != http.StatusOK {
		t.Fatalf("trace export: status %d, %v", status, err)
	}
	for _, h := range []http.Header{{"Origin": {"https://attacker.example"}}, {"Sec-Fetch-Site": {"cross-site"}}} {
		status, body, err := post(srv.URL+"/v1/logs", bytes.NewReader(logsExport(t, 1, "forged")), h)
		if err != nil {
			t.Fatal(err)
		}
		if status != http.StatusForbidden || len(body) != 0 {
			t.Errorf("logs post with %v: status = %d, body = %q; want 403 with no body", h, status, body)
		}
	}
	if status, _, err := post(srv.URL+"/v1/logs", bytes.NewReader(logsExport(t, 1, "from the app")), nil); err != nil || status != http.StatusOK {
		t.Fatalf("logs export: status %d, %v", status, err)
	}
	r, err := st.GetRequest(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Logs) != 1 || r.Logs[0].Message != "from the app" {
		t.Fatalf("logs = %+v; want only the app's own line", r.Logs)
	}
}

// TestHTTPReceiverStoresGzipExports keeps the compressed path working: exporters configured with
// gzip compression (Go, Node and Python all offer it) are stored as before.
func TestHTTPReceiverStoresGzipExports(t *testing.T) {
	st := openStore(t)
	srv := httptest.NewServer(NewReceiver(st).Handler())
	defer srv.Close()

	body, id := traceExport(t, 1, "/api/orders")
	status, _, err := post(srv.URL+"/v1/traces", bytes.NewReader(gzipped(t, body)), http.Header{"Content-Encoding": {"gzip"}})
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if _, err := st.GetRequest(id); err != nil {
		t.Fatalf("gzip export not stored: %v", err)
	}
}

// TestHTTPReceiverRefusesOversizedBodies pins both limits at their boundaries on both endpoints. A
// raw body may be 32 MiB and a gzip body may decode to 64 MiB; one byte more answers 413. The bodies
// are zeros, which are not valid protobuf, so a body within the limits answers 400.
func TestHTTPReceiverRefusesOversizedBodies(t *testing.T) {
	h := NewReceiver(openStore(t)).Handler()
	raw := make([]byte, rawLimit+1)
	atLimit, overLimit := gzipZeros(t, inflateLimit), gzipZeros(t, inflateLimit+1)
	// Stored (uncompressed) gzip blocks: over 32 MiB as sent, yet well under 64 MiB decoded.
	var stored bytes.Buffer
	zw, err := gzip.NewWriterLevel(&stored, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		body func() io.Reader
		gzip bool
		want int
	}{
		{"raw body of exactly 32 MiB", func() io.Reader { return bytes.NewReader(raw[:rawLimit]) }, false, http.StatusBadRequest},
		{"raw body one byte over 32 MiB", func() io.Reader { return bytes.NewReader(raw) }, false, http.StatusRequestEntityTooLarge},
		{"raw body over 32 MiB with no declared length", func() io.Reader { return io.MultiReader(bytes.NewReader(raw)) }, false, http.StatusRequestEntityTooLarge},
		{"gzip body decoding to exactly 64 MiB", func() io.Reader { return bytes.NewReader(atLimit) }, true, http.StatusBadRequest},
		{"gzip body decoding to one byte over 64 MiB", func() io.Reader { return bytes.NewReader(overLimit) }, true, http.StatusRequestEntityTooLarge},
		{"gzip body over 32 MiB as sent with no declared length", func() io.Reader { return io.MultiReader(bytes.NewReader(stored.Bytes())) }, true, http.StatusRequestEntityTooLarge},
	}
	for _, signal := range []string{"traces", "logs"} {
		for _, tc := range cases {
			t.Run(signal+" "+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/v1/"+signal, tc.body())
				req.Header.Set("Content-Type", "application/x-protobuf")
				if tc.gzip {
					req.Header.Set("Content-Encoding", "gzip")
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != tc.want {
					t.Errorf("status = %d, want %d", rec.Code, tc.want)
				}
			})
		}
	}
}

// TestHTTPReceiverCapsGzipWhileDecoding proves the 64 MiB cap is enforced while the body is decoded,
// not after it has all been read: given a gzip bomb of sixteen members that inflates to 256 MiB,
// the receiver answers 413 having pulled only the first few members of the compressed body.
func TestHTTPReceiverCapsGzipWhileDecoding(t *testing.T) {
	h := NewReceiver(openStore(t)).Handler()
	bomb := gzipZeros(t, 256<<20)
	body := &countingReader{r: bytes.NewReader(bomb)}

	req := httptest.NewRequest(http.MethodPost, "/v1/traces", body)
	req.Header.Set("Content-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413", rec.Code)
	}
	if body.n > len(bomb)/2 {
		t.Errorf("read %d of the bomb's %d compressed bytes before refusing it; the cap must stop decoding at 64 MiB", body.n, len(bomb))
	}
}

// TestHTTPReceiverKeepsIngestingWhileRefusingOversizedBodies is AC-3 end to end: oversized raw
// bodies (with and without a declared length) and a gzip bomb are refused with 413 while valid
// exports posted at the same time, and after them, are all stored.
func TestHTTPReceiverKeepsIngestingWhileRefusingOversizedBodies(t *testing.T) {
	st := openStore(t)
	srv := httptest.NewServer(NewReceiver(st).Handler())
	defer srv.Close()

	raw := make([]byte, rawLimit+1)
	bomb := gzipZeros(t, 256<<20)
	refused := []struct {
		name   string
		body   func() io.Reader
		header http.Header
	}{
		{"raw body over 32 MiB", func() io.Reader { return bytes.NewReader(raw) }, nil},
		{"raw body over 32 MiB, chunked", func() io.Reader { return io.MultiReader(bytes.NewReader(raw)) }, nil},
		{"gzip bomb", func() io.Reader { return bytes.NewReader(bomb) }, http.Header{"Content-Encoding": {"gzip"}}},
	}

	var wg sync.WaitGroup
	for _, r := range refused {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, _, err := post(srv.URL+"/v1/traces", r.body(), r.header)
			if err != nil {
				t.Errorf("%s: %v", r.name, err)
			} else if status != http.StatusRequestEntityTooLarge {
				t.Errorf("%s: status = %d, want 413", r.name, status)
			}
		}()
	}
	var ids []string
	for i := 1; i <= 8; i++ {
		body, id := traceExport(t, i, fmt.Sprintf("/api/orders/%d", i))
		ids = append(ids, id)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if status, _, err := post(srv.URL+"/v1/traces", bytes.NewReader(body), nil); err != nil || status != http.StatusOK {
				t.Errorf("valid export %d during the refusals: status %d, %v", i, status, err)
			}
		}()
	}
	wg.Wait()

	body, id := traceExport(t, 9, "/api/after")
	if status, _, err := post(srv.URL+"/v1/traces", bytes.NewReader(body), nil); err != nil || status != http.StatusOK {
		t.Fatalf("valid export after the refusals: status %d, %v", status, err)
	}
	for _, id := range append(ids, id) {
		if _, err := st.GetRequest(id); err != nil {
			t.Errorf("valid export %s not stored: %v", id, err)
		}
	}
}

// TestHTTPReceiverReportsRefusalsOncePerMinutePerKind is AC-4: refusals reach the core's stderr as
// at most one line per minute per kind, carrying the kind and the count since that kind's last line,
// and never the request's URL, headers or body. The bubble's fake clock runs the real one-minute
// window without waiting for it.
func TestHTTPReceiverReportsRefusalsOncePerMinutePerKind(t *testing.T) {
	st := openStore(t)
	stderr := captureStderr(t)
	notProtobuf := append([]byte("body-secret"), make([]byte, 64)...)
	tooLargeRaw := append([]byte("body-secret"), make([]byte, rawLimit)...)
	tooLargeGzip := gzipZeros(t, inflateLimit+1)

	synctest.Test(t, func(t *testing.T) {
		h := NewReceiver(st).Handler()
		refuse := func(want int, body []byte, header http.Header) {
			t.Helper()
			req := httptest.NewRequest(http.MethodPost, "/v1/traces?token=url-secret", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer header-secret")
			for k, v := range header {
				req.Header[k] = v
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Fatalf("status = %d, want %d", rec.Code, want)
			}
		}
		browser := func(n int) {
			for range n {
				refuse(http.StatusForbidden, notProtobuf, http.Header{"Origin": {"https://attacker.example"}})
			}
		}
		tooLarge := func(raw, gz int) {
			for range raw {
				refuse(http.StatusRequestEntityTooLarge, tooLargeRaw, nil)
			}
			for range gz {
				refuse(http.StatusRequestEntityTooLarge, tooLargeGzip, http.Header{"Content-Encoding": {"gzip"}})
			}
		}
		expect := func(when string, want map[string][]int) {
			t.Helper()
			got := map[string][]int{}
			for _, line := range stderr() {
				kind, count := parseRefusalLine(t, line)
				got[kind] = append(got[kind], count)
			}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("%s: counts per kind = %v, want %v; stderr:\n%s", when, got, want, strings.Join(stderr(), "\n"))
			}
		}

		browser(5)
		tooLarge(2, 1)
		expect("the first refusal of each kind is reported at once", map[string][]int{"otlp-browser": {1}, "too-large": {1}})

		time.Sleep(30 * time.Second)
		browser(2)
		tooLarge(1, 0)
		expect("refusals within the minute are only counted", map[string][]int{"otlp-browser": {1}, "too-large": {1}})

		time.Sleep(30*time.Second + time.Millisecond)
		expect("a minute after its last line, each kind reports what it counted", map[string][]int{"otlp-browser": {1, 6}, "too-large": {1, 3}})

		time.Sleep(3 * time.Minute)
		expect("a quiet period writes nothing", map[string][]int{"otlp-browser": {1, 6}, "too-large": {1, 3}})

		browser(1)
		expect("the first refusal after a quiet minute is reported at once", map[string][]int{"otlp-browser": {1, 6, 1}, "too-large": {1, 3}})
	})

	for _, line := range stderr() {
		for _, leak := range []string{"attacker.example", "url-secret", "/v1/", "header-secret", "Bearer", "body-secret"} {
			if strings.Contains(line, leak) {
				t.Errorf("refusal line %q carries request content %q", line, leak)
			}
		}
	}
}

// parseRefusalLine reads the kind and the count from one refusal line on stderr.
func parseRefusalLine(t *testing.T, line string) (string, int) {
	t.Helper()
	var count int
	var kind string
	if _, err := fmt.Sscanf(line, "rewynd: OTLP/HTTP refused %d request", &count); err != nil {
		t.Fatalf("not a refusal line: %q", line)
	}
	for _, k := range []string{"otlp-browser", "too-large"} {
		if strings.Contains(line, "["+k+"]") {
			kind = k
		}
	}
	if kind == "" {
		t.Fatalf("refusal line names no kind: %q", line)
	}
	return kind, count
}

// captureStderr points os.Stderr at a file for the rest of the test, so a receiver built after it
// writes its refusal lines there, and returns a func that reads the lines written so far.
func captureStderr(t *testing.T) func() []string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = f
	t.Cleanup(func() {
		os.Stderr = old
		f.Close()
	})
	return func() []string {
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return strings.FieldsFunc(string(b), func(r rune) bool { return r == '\n' })
	}
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// traceExport is a marshalled trace export of one server span for GET path. Its trace and span ids
// come from n, so exports from one test never collide in the store; id is the stored request's id.
func traceExport(t *testing.T, n int, path string) (body []byte, id string) {
	t.Helper()
	traceID := []byte(fmt.Sprintf("trace-id-%07d", n))
	body, err := proto.Marshal(&coltracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
				strAttr("service.name", "api"),
			}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
				TraceId: traceID, SpanId: []byte(fmt.Sprintf("span%04d", n)),
				Name: "GET " + path, Kind: tracepb.Span_SPAN_KIND_SERVER,
				StartTimeUnixNano: 1_000_000, EndTimeUnixNano: 4_000_000,
				Attributes: []*commonpb.KeyValue{
					strAttr("http.request.method", "GET"),
					strAttr("url.path", path),
					intAttr("http.response.status_code", 200),
				},
			}}}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body, hex.EncodeToString(traceID)
}

// logsExport is a marshalled logs export of one line in the trace of traceExport(t, n, …).
func logsExport(t *testing.T, n int, message string) []byte {
	t.Helper()
	body, err := proto.Marshal(&collogspb.ExportLogsServiceRequest{
		ResourceLogs: []*logspb.ResourceLogs{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
				strAttr("service.name", "api"),
			}},
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
				TimeUnixNano: 2_000_000, TraceId: []byte(fmt.Sprintf("trace-id-%07d", n)),
				SeverityText: "INFO",
				Body:         &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: message}},
			}}}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// post sends an OTLP/HTTP export with the extra headers and returns the status and body. It returns
// errors rather than failing, so tests can call it from several goroutines.
func post(url string, body io.Reader, header http.Header) (int, []byte, error) {
	req, err := http.NewRequest(http.MethodPost, url, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

func gzipped(t *testing.T, p []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write(p); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// gzipZeros is a gzip body that decodes to n zero bytes. It repeats one member of 16 MiB of zeros
// (a gzip reader decodes concatenated members as one stream), so even a large bomb builds quickly.
func gzipZeros(t *testing.T, n int) []byte {
	t.Helper()
	const member = 16 << 20
	body := bytes.Repeat(gzipped(t, make([]byte, member)), n/member)
	if rest := n % member; rest > 0 {
		body = append(body, gzipped(t, make([]byte, rest))...)
	}
	return body
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

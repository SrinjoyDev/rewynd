package ingest

import (
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/SrinjoyDev/rewynd/core/internal/diag"
	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/redact"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// These tests use only identifiers the base commit has (DecodeLogs, DecodeTraces and the store's
// and diag's public API), so the same file runs on the base commit and shows the old behaviour.

// exportLog builds a one-record export. An empty language leaves telemetry.sdk.language off the
// resource; a nil scope sends ScopeLogs with no InstrumentationScope at all.
func exportLog(language string, scope *commonpb.InstrumentationScope) *collogspb.ExportLogsServiceRequest {
	res := &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strKV("service.name", "svc")}}
	if language != "" {
		res.Attributes = append(res.Attributes, strKV("telemetry.sdk.language", language))
	}
	return &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: res,
		ScopeLogs: []*logspb.ScopeLogs{{
			Scope:      scope,
			LogRecords: []*logspb.LogRecord{{TimeUnixNano: 1, Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "hello"}}}},
		}},
	}}}
}

func strKV(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func decodedSource(t *testing.T, req *collogspb.ExportLogsServiceRequest) string {
	t.Helper()
	b := DecodeLogs(req)
	if len(b.Logs) != 1 {
		t.Fatalf("DecodeLogs returned %d logs, want 1", len(b.Logs))
	}
	return b.Logs[0].Source
}

// TestDecodeLogsUnknownScopeIsNotConsole is the REQ-046 regression: a log from a scope rewynd
// does not know, or with no scope, was labelled console.
func TestDecodeLogsUnknownScopeIsNotConsole(t *testing.T) {
	for _, tc := range []struct {
		name  string
		scope *commonpb.InstrumentationScope
		want  string
	}{
		{"unknown scope", &commonpb.InstrumentationScope{Name: "my.lib"}, "my.lib"},
		{"no scope", nil, "otel"},
		{"scope without a name", &commonpb.InstrumentationScope{}, "otel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodedSource(t, exportLog("", tc.scope)); got != tc.want {
				t.Errorf("source = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDecodeLogsSource(t *testing.T) {
	for _, tc := range []struct {
		language, scope, want string
	}{
		// Console: only the official instrumentation and the Node shim's own console capture.
		{"nodejs", "@opentelemetry/instrumentation-console", "console"},
		{"nodejs", "@rewynd/shim/console", "console"},
		{"nodejs", "my-console-helper", "my-console-helper"},
		// pino, winston and bunyan keep their labels, matched by substring as before.
		{"nodejs", "@opentelemetry/instrumentation-pino", "pino"},
		{"nodejs", "@opentelemetry/winston-transport", "winston"},
		{"nodejs", "@opentelemetry/instrumentation-winston", "winston"},
		{"nodejs", "@opentelemetry/instrumentation-bunyan", "bunyan"},
		{"", "@opentelemetry/instrumentation-pino", "pino"},
		// Python's logging handler names the scope after the logger, whatever that name is.
		{"python", "shop.orders", "logging"},
		{"python", "__main__", "logging"},
		{"python", "root", "logging"},
		{"python", "opentelemetry.instrumentation.logging", "logging"},
		{"python", "pinotdb", "logging"},
		{"python", "", "otel"},
		// Any other scope is named as it is.
		{"java", "com.example.OrderService", "com.example.OrderService"},
		{"go", "my.lib", "my.lib"},
		{"", "my.lib", "my.lib"},
		{"", "", "otel"},
	} {
		t.Run("language="+tc.language+" scope="+tc.scope, func(t *testing.T) {
			got := decodedSource(t, exportLog(tc.language, &commonpb.InstrumentationScope{Name: tc.scope}))
			if got != tc.want {
				t.Errorf("source = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestDecodeLogsPythonLoggingFixture decodes exports recorded from rewynd-run with the
// OpenTelemetry Python SDK (testdata/python-logging/README.md). Every record in them came
// through Python's logging module.
func TestDecodeLogsPythonLoggingFixture(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "python-logging", "*.binpb"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures in testdata/python-logging: %v", err)
	}
	for _, path := range files {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			req := &collogspb.ExportLogsServiceRequest{}
			if err := proto.Unmarshal(raw, req); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}

			// Pin what the fixture is: the Python SDK, and scopes named after the loggers.
			res := attrsToMap(req.ResourceLogs[0].Resource.Attributes)
			if res["telemetry.sdk.language"] != "python" || res["telemetry.sdk.version"] != "1.45.1" {
				t.Fatalf("resource = %v, want telemetry.sdk.language python and version 1.45.1", res)
			}
			scopes := map[string]bool{}
			for _, sl := range req.ResourceLogs[0].ScopeLogs {
				scopes[sl.Scope.GetName()] = true
			}
			for _, logger := range []string{"shop.orders", "__main__", "root"} {
				if !scopes[logger] {
					t.Errorf("no scope named after the logger %q; scopes = %v", logger, scopes)
				}
			}

			b := DecodeLogs(req)
			messages := map[string]bool{}
			for _, l := range b.Logs {
				messages[l.Message] = true
				if l.Source != "logging" {
					t.Errorf("log %q has source %q, want logging", l.Message, l.Source)
				}
				if l.Service != "shop" {
					t.Errorf("log %q has service %q, want shop", l.Message, l.Service)
				}
			}
			for _, m := range []string{"order 42 declined", "checkout started", "root logger line"} {
				if !messages[m] {
					t.Errorf("no decoded log with message %q", m)
				}
			}
		})
	}
}

// pyStack is the stack Python's logging handler sends with logger.exception().
const pyStack = "Traceback (most recent call last):\n  File \"/srv/shop/orders.py\", line 42, in total\n" +
	"    raise ValueError(\"bad total\")\nValueError: bad total\n"

// exceptionLog is a log record as Python's logging handler sends logger.exception(): an error with
// the trace and span it was logged in and the exception.* attributes. An empty value leaves its
// attribute off; a nil trace makes it a log that belongs to no request.
func exceptionLog(trace, span []byte, at uint64, body, typ, message, stack string) *logspb.LogRecord {
	lr := &logspb.LogRecord{TimeUnixNano: at, TraceId: trace, SpanId: span, SeverityText: "ERROR",
		Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: body}}}
	for _, a := range [][2]string{{"exception.type", typ}, {"exception.message", message}, {"exception.stacktrace", stack}} {
		if a[1] != "" {
			lr.Attributes = append(lr.Attributes, strKV(a[0], a[1]))
		}
	}
	return lr
}

func pythonLogs(records ...*logspb.LogRecord) *collogspb.ExportLogsServiceRequest {
	return &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strKV("service.name", "shop"), strKV("telemetry.sdk.language", "python")}},
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: "shop.orders"}, LogRecords: records}},
	}}}
}

// spanException is the span event an SDK's record_exception adds.
func spanException(typ, message, stack string) *tracepb.Span_Event {
	return &tracepb.Span_Event{Name: "exception", TimeUnixNano: 3_000, Attributes: []*commonpb.KeyValue{
		strKV("exception.type", typ), strKV("exception.message", message), strKV("exception.stacktrace", stack)}}
}

// ordersTrace is POST /api/orders answering 500: its server span, then one internal span per
// events list, each carrying those exception events.
func ordersTrace(trace, root []byte, events ...[]*tracepb.Span_Event) *coltracepb.ExportTraceServiceRequest {
	spans := []*tracepb.Span{{
		TraceId: trace, SpanId: root, Name: "POST /api/orders", Kind: tracepb.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: 1_000, EndTimeUnixNano: 9_000,
		Attributes: []*commonpb.KeyValue{strKV("http.request.method", "POST"), strKV("url.path", "/api/orders"),
			strKV("http.route", "/api/orders"), anyKV("http.response.status_code", 500)},
	}}
	for i, evs := range events {
		spans = append(spans, &tracepb.Span{
			TraceId: trace, SpanId: []byte{'c', 'h', 'i', 'l', 'd', '0', '0', byte('0' + i)}, ParentSpanId: root,
			Name: "total", Kind: tracepb.Span_SPAN_KIND_INTERNAL, StartTimeUnixNano: 2_000, EndTimeUnixNano: 4_000, Events: evs,
		})
	}
	return &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   &resourcepb.Resource{Attributes: []*commonpb.KeyValue{strKV("service.name", "shop")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
	}}}
}

func write(t *testing.T, st *store.Store, batches ...store.Batch) {
	t.Helper()
	for _, b := range batches {
		if err := st.WriteBatch(b); err != nil {
			t.Fatal(err)
		}
	}
}

func storedRequest(t *testing.T, st *store.Store, trace []byte) *model.Request {
	t.Helper()
	r, err := st.GetRequest(hex.EncodeToString(trace))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

var randomExceptionID = regexp.MustCompile(`^exc_[0-9a-f]{32}$`)

// TestLogRecordExceptionBecomesAnException is REQ-152 criterion 1 (AC-1): a log record carrying
// exception.type, exception.message and a stack becomes the request's exception, and diagnose
// lists it. On the base commit the request's exceptions are empty.
func TestLogRecordExceptionBecomesAnException(t *testing.T) {
	trace, root := []byte("py-exception-001"), []byte("root0001")
	st := openStore(t)
	write(t, st,
		DecodeTraces(ordersTrace(trace, root)),
		DecodeLogs(pythonLogs(exceptionLog(trace, root, 2_000, "order 42 failed", "ValueError", "bad total", pyStack))))

	r := storedRequest(t, st, trace)
	if len(r.Exceptions) != 1 {
		t.Fatalf("request has %d exceptions, want the one the log record carried: %+v", len(r.Exceptions), r.Exceptions)
	}
	e := r.Exceptions[0]
	if !randomExceptionID.MatchString(e.ID) {
		t.Errorf("exception id %q is not REWYND-001's random id", e.ID)
	}
	e.ID = ""
	want := model.Exception{RequestID: r.ID, SpanID: hex.EncodeToString(root), Type: "ValueError", Message: "bad total", Stack: pyStack, At: 2_000}
	if !reflect.DeepEqual(e, want) {
		t.Errorf("exception =\n  %+v\nwant\n  %+v", e, want)
	}
	// diag.Diagnose is what rewynd diagnose and the MCP diagnose tool print for the request.
	if ps := diag.Diagnose(r); !slices.Contains(ps, diag.Problem{Type: "exception", Summary: "ValueError: bad total", Suggestion: "Traceback (most recent call last):"}) {
		t.Errorf("diagnose = %+v, want it to list ValueError: bad total", ps)
	}
	if r.Counts.Exceptions != 1 {
		t.Errorf("counts.exceptions = %d, want 1", r.Counts.Exceptions)
	}
}

// TestLogRecordWithAnExceptionKeepsItsLogLine is REQ-152 criterion 4 (AC-4): the log line is
// stored and shown as before, its exception.* attributes included.
func TestLogRecordWithAnExceptionKeepsItsLogLine(t *testing.T) {
	trace, root := []byte("py-exception-002"), []byte("root0002")
	st := openStore(t)
	write(t, st,
		DecodeTraces(ordersTrace(trace, root)),
		DecodeLogs(pythonLogs(exceptionLog(trace, root, 2_000, "order 42 failed", "ValueError", "bad total", pyStack))))

	r := storedRequest(t, st, trace)
	if len(r.Logs) != 1 {
		t.Fatalf("request has %d logs, want 1", len(r.Logs))
	}
	l := r.Logs[0]
	l.ID = ""
	want := model.Log{RequestID: r.ID, Service: "shop", TraceID: r.ID, SpanID: hex.EncodeToString(root), At: 2_000, Level: "error",
		Message: "order 42 failed", Source: "logging", Attributes: map[string]any{
			"exception.type": "ValueError", "exception.message": "bad total", "exception.stacktrace": pyStack, "service.name": "shop"}}
	if !reflect.DeepEqual(l, want) {
		t.Errorf("log =\n  %+v\nwant\n  %+v", l, want)
	}
}

// TestLogExceptionMessageFallsBackToTheBody is REQ-152 criterion 4 (AC-4) and the card's trigger:
// exception.type or exception.stacktrace makes an exception, whose message is exception.message
// or else the log body; a log without either is only a log.
func TestLogExceptionMessageFallsBackToTheBody(t *testing.T) {
	trace, span := []byte("py-exception-003"), []byte("span0003")
	for _, tc := range []struct {
		name                string
		typ, message, stack string
		want                *model.Exception
	}{
		{"type, message and stack", "ValueError", "bad total", pyStack,
			&model.Exception{Type: "ValueError", Message: "bad total", Stack: pyStack}},
		{"type and stack, no message", "ValueError", "", pyStack,
			&model.Exception{Type: "ValueError", Message: "order 42 failed", Stack: pyStack}},
		{"type only", "ValueError", "", "",
			&model.Exception{Type: "ValueError", Message: "order 42 failed"}},
		{"stack only", "", "", pyStack,
			&model.Exception{Message: "order 42 failed", Stack: pyStack}},
		{"message only", "", "bad total", "", nil},
		{"no exception attributes", "", "", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := DecodeLogs(pythonLogs(exceptionLog(trace, span, 2_000, "order 42 failed", tc.typ, tc.message, tc.stack)))
			if len(b.Logs) != 1 || b.Logs[0].Message != "order 42 failed" {
				t.Fatalf("logs = %+v, want the one log line", b.Logs)
			}
			if tc.want == nil {
				if len(b.Exceptions) != 0 {
					t.Fatalf("exceptions = %+v, want none", b.Exceptions)
				}
				return
			}
			if len(b.Exceptions) != 1 {
				t.Fatalf("exceptions = %+v, want one", b.Exceptions)
			}
			got := b.Exceptions[0]
			if got.Type != tc.want.Type || got.Message != tc.want.Message || got.Stack != tc.want.Stack {
				t.Errorf("exception = {%q, %q, %q}, want {%q, %q, %q}", got.Type, got.Message, got.Stack, tc.want.Type, tc.want.Message, tc.want.Stack)
			}
			if got.RequestID != hex.EncodeToString(trace) || got.SpanID != hex.EncodeToString(span) || got.At != 2_000 {
				t.Errorf("exception is in request %q, span %q at %d; want the log's trace, span and time", got.RequestID, got.SpanID, got.At)
			}
		})
	}
}

// TestLogExceptionIsRedacted is the card's security item: the exception made from a log passes
// through the core's redaction like any other free text, before anything is stored.
func TestLogExceptionIsRedacted(t *testing.T) {
	trace, span := []byte("py-exception-004"), []byte("span0004")
	for _, tc := range []struct {
		name, body, message, stack string
		wantMessage, wantStack     string
	}{
		{"exception.message and stack", "charge failed", "token rejected: " + redactJWT, "at charge\nkey " + redactAWS,
			"token rejected: " + redact.MarkerJWT, "at charge\nkey " + redact.MarkerAWS},
		{"message from the body", "token rejected: " + redactJWT, "", "at charge",
			"token rejected: " + redact.MarkerJWT, "at charge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := DecodeLogs(pythonLogs(exceptionLog(trace, span, 2_000, tc.body, "AuthError", tc.message, tc.stack)))
			if len(b.Exceptions) != 1 {
				t.Fatalf("exceptions = %+v, want one", b.Exceptions)
			}
			if e := b.Exceptions[0]; e.Message != tc.wantMessage || e.Stack != tc.wantStack {
				t.Errorf("exception message %q, stack %q; want %q, %q", e.Message, e.Stack, tc.wantMessage, tc.wantStack)
			}
			for _, field := range []any{b.Exceptions[0].Message, b.Exceptions[0].Stack, b.Logs[0].Message, b.Logs[0].Attributes} {
				if text := fmt.Sprint(field); strings.Contains(text, redactJWT) || strings.Contains(text, redactAWS) {
					t.Errorf("a secret survived: %q", text)
				}
			}
		})
	}
}

// TestSpanEventAndLogRecordMakeOneException is REQ-152 criterion 2 (AC-2): a trace whose exception
// arrives both as a span event and as a log record with the same type and message has exactly one
// exception, whichever arrives first, in one batch or in two.
func TestSpanEventAndLogRecordMakeOneException(t *testing.T) {
	trace, root := []byte("py-exception-005"), []byte("root0005")
	spans := DecodeTraces(ordersTrace(trace, root, []*tracepb.Span_Event{spanException("ValueError", "bad total", pyStack)}))
	logs := DecodeLogs(pythonLogs(exceptionLog(trace, root, 2_000, "order 42 failed", "ValueError", "bad total", pyStack)))
	if len(spans.Exceptions) != 1 || len(logs.Exceptions) != 1 {
		t.Fatalf("decoded %d span-event and %d log exceptions, want one of each", len(spans.Exceptions), len(logs.Exceptions))
	}
	oneBatch := func(first, second store.Batch) store.Batch {
		return store.Batch{
			Requests:   append(slices.Clone(first.Requests), second.Requests...),
			Spans:      append(slices.Clone(first.Spans), second.Spans...),
			Logs:       append(slices.Clone(first.Logs), second.Logs...),
			Exceptions: append(slices.Clone(first.Exceptions), second.Exceptions...),
		}
	}
	for _, tc := range []struct {
		name    string
		batches []store.Batch
		first   model.Exception // the one kept
	}{
		{"span event first, two batches", []store.Batch{spans, logs}, spans.Exceptions[0]},
		{"log record first, two batches", []store.Batch{logs, spans}, logs.Exceptions[0]},
		{"span event first, one batch", []store.Batch{oneBatch(spans, logs)}, spans.Exceptions[0]},
		{"log record first, one batch", []store.Batch{oneBatch(logs, spans)}, logs.Exceptions[0]},
		{"span event, then the log record twice", []store.Batch{spans, logs, logs}, spans.Exceptions[0]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := openStore(t)
			write(t, st, tc.batches...)
			r := storedRequest(t, st, trace)
			if len(r.Exceptions) != 1 {
				t.Fatalf("request has %d exceptions, want exactly one: %+v", len(r.Exceptions), r.Exceptions)
			}
			if r.Exceptions[0] != tc.first {
				t.Errorf("kept %+v, want the first to arrive, %+v", r.Exceptions[0], tc.first)
			}
			if len(r.Logs) != 1 {
				t.Errorf("request has %d logs, want the log line kept", len(r.Logs))
			}
			if ps := diag.Diagnose(r); len(ps) != 1 || ps[0].Summary != "ValueError: bad total" {
				t.Errorf("diagnose = %+v, want ValueError: bad total once", ps)
			}
		})
	}
}

// TestRepeatedExceptionsInOneRequestAreStoredOnce is Theo's condition of 28 Oct 2026 on D-114: the
// store keeps one exception per request, type and message, span events included, so two spans
// recording the same exception store one row, while the same type with another message, or the
// same exception logged in another request, stores its own.
func TestRepeatedExceptionsInOneRequestAreStoredOnce(t *testing.T) {
	trace, root := []byte("py-exception-006"), []byte("root0006")
	other, otherRoot := []byte("py-exception-007"), []byte("root0007")
	st := openStore(t)
	write(t, st,
		DecodeTraces(ordersTrace(trace, root,
			[]*tracepb.Span_Event{spanException("ValueError", "bad total", pyStack)},
			[]*tracepb.Span_Event{spanException("ValueError", "bad total", pyStack), spanException("ValueError", "bad tax", pyStack)})),
		DecodeTraces(ordersTrace(other, otherRoot)),
		DecodeLogs(pythonLogs(exceptionLog(other, otherRoot, 2_000, "order 43 failed", "ValueError", "bad total", pyStack))))

	var got []string
	for _, e := range storedRequest(t, st, trace).Exceptions {
		got = append(got, e.Type+": "+e.Message)
	}
	if want := []string{"ValueError: bad total", "ValueError: bad tax"}; !slices.Equal(got, want) {
		t.Errorf("exceptions = %q, want %q", got, want)
	}
	if n := len(storedRequest(t, st, other).Exceptions); n != 1 {
		t.Errorf("the other request has %d exceptions, want its own one", n)
	}
}

// TestLogExceptionWithNoTraceIsUnattributedAndBounded is REQ-152 criterion 3 (AC-3): a log record
// with exception attributes and no trace id makes an exception that belongs to no request. Each
// one is stored, even when identical, because nothing ties two of them to one occurrence, and
// REWYND-040's retention keeps the newest 10 × MaxRequests of them.
func TestLogExceptionWithNoTraceIsUnattributedAndBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rewynd.sqlite")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	unattributed := func() (n int, oldest, newest int64) {
		t.Helper()
		if err := raw.QueryRow("SELECT COUNT(*), COALESCE(MIN(at),0), COALESCE(MAX(at),0) FROM exceptions WHERE request_id = ''").Scan(&n, &oldest, &newest); err != nil {
			t.Fatal(err)
		}
		return n, oldest, newest
	}

	twice := DecodeLogs(pythonLogs(
		exceptionLog(nil, nil, 1, "reconcile failed", "ConnectionError", "refused", pyStack),
		exceptionLog(nil, nil, 2, "reconcile failed", "ConnectionError", "refused", pyStack)))
	for _, e := range twice.Exceptions {
		if e.RequestID != "" || e.SpanID != "" {
			t.Errorf("exception is in request %q, span %q; want neither", e.RequestID, e.SpanID)
		}
	}
	write(t, st, twice)
	if n, _, _ := unattributed(); n != 2 {
		t.Fatalf("%d exceptions with no request, want both identical ones", n)
	}

	var records []*logspb.LogRecord
	for at := uint64(3); at <= 300; at++ {
		records = append(records, exceptionLog(nil, nil, at, "reconcile failed", "ConnectionError", "refused", pyStack))
	}
	write(t, st, DecodeLogs(pythonLogs(records...)))
	if err := st.Prune(10); err != nil {
		t.Fatal(err)
	}
	if n, oldest, newest := unattributed(); n != 100 || oldest != 201 || newest != 300 {
		t.Errorf("after a prune at MaxRequests 10: %d exceptions with no request, at %d to %d; want the newest 100, 201 to 300", n, oldest, newest)
	}
}

// Each session of TestLogExceptionIDsSurviveARestart is this test binary run again with these
// set, so a restart is a real new process with nothing carried over in memory.
const (
	restartDBEnv    = "REWYND_TEST_LOG_EXCEPTION_DB"
	restartTraceEnv = "REWYND_TEST_LOG_EXCEPTION_TRACE"
)

// TestLogExceptionIDsSurviveARestart is REQ-152 criterion 5 (AC-4): exceptions made from log
// records take REWYND-001's random ids, so the exception a core records after a restart on the
// same database is stored, not dropped as a clash with an older row.
func TestLogExceptionIDsSurviveARestart(t *testing.T) {
	if db := os.Getenv(restartDBEnv); db != "" {
		trace := []byte(os.Getenv(restartTraceEnv))
		st, err := store.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		write(t, st,
			DecodeTraces(ordersTrace(trace, trace[:8])),
			DecodeLogs(pythonLogs(exceptionLog(trace, trace[:8], 2_000, "order failed", "ValueError", string(trace), pyStack))))
		return
	}

	db := filepath.Join(t.TempDir(), "rewynd.sqlite")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sessions := [][]byte{[]byte("session1-restart"), []byte("session2-restart")}
	for _, trace := range sessions {
		cmd := exec.Command(exe, "-test.run=^TestLogExceptionIDsSurviveARestart$", "-test.count=1")
		cmd.Env = append(os.Environ(), restartDBEnv+"="+db, restartTraceEnv+"="+string(trace))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("core session %s: %v\n%s", trace, err, out)
		}
	}

	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ids := map[string]bool{}
	for _, trace := range sessions {
		r := storedRequest(t, st, trace)
		if len(r.Exceptions) != 1 || r.Exceptions[0].Message != string(trace) {
			t.Fatalf("session %s: exceptions = %+v, want the one its log record carried", trace, r.Exceptions)
		}
		id := r.Exceptions[0].ID
		if !randomExceptionID.MatchString(id) || ids[id] {
			t.Errorf("session %s: exception id %q is not a fresh REWYND-001 random id", trace, id)
		}
		ids[id] = true
	}
}

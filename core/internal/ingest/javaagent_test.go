package ingest

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// recordJavaAgentFixture writes one run of testdata/java-agent into st, as the core ingests it:
// every trace export, then every log export. The run is examples/java-spring answering its four
// requests, recorded by the OpenTelemetry Java agent 2.33.1 with
// -Dotel.instrumentation.jdbc.experimental.capture-query-parameters=true (README.md there).
func recordJavaAgentFixture(t *testing.T, st *store.Store, run string) {
	t.Helper()
	for _, signal := range []string{"traces", "logs"} {
		files, err := filepath.Glob(filepath.Join("testdata", "java-agent", run, signal+"-*.binpb"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no %s in testdata/java-agent/%s: %v", signal, run, err)
		}
		for _, path := range files {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var b store.Batch
			if signal == "traces" {
				req := &coltracepb.ExportTraceServiceRequest{}
				err = proto.Unmarshal(raw, req)
				b = DecodeTraces(req)
			} else {
				req := &collogspb.ExportLogsServiceRequest{}
				err = proto.Unmarshal(raw, req)
				b = DecodeLogs(req)
			}
			if err != nil {
				t.Fatalf("unmarshal %s: %v", path, err)
			}
			if err := st.WriteBatch(b); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestDecodeJavaAgentRequest is dashboard REQ-044 criterion 3 on a recorded Java-agent trace, for
// the agent's two database conventions: each HTTP server span is a request, its JDBC spans are
// queries carrying their bound parameters (from rewynd.db.params), its HTTP client span is an
// outbound call, and the app's log lines and exception belong to the request that caused them.
// GET /api/pay holds all of them under one request (AC-6).
func TestDecodeJavaAgentRequest(t *testing.T) {
	type query struct {
		Statement string
		Params    []model.QueryParam
	}
	type logLine struct{ Level, Message string }
	// GET /api/users is an N+1: the user list, then one order count per user, users 1 to 6.
	users := []query{{"SELECT id, name, email FROM users ORDER BY id", nil}}
	for _, id := range []string{"1", "2", "3", "4", "5", "6"} {
		users = append(users, query{"SELECT COUNT(*) FROM orders WHERE user_id = ?", []model.QueryParam{p("0", id)}})
	}
	want := map[string]struct {
		route     string
		status    int
		queries   []query
		logs      []logLine
		exception string
	}{
		"GET /api/users/1": {route: "/api/users/{id}", status: 200,
			queries: []query{{"SELECT id, name, email FROM users WHERE id = ?", []model.QueryParam{p("0", "1")}}},
			logs:    []logLine{{"info", "looked up user 1"}}},
		"GET /api/users": {route: "/api/users", status: 200,
			queries: users,
			logs:    []logLine{{"info", "listing users"}}},
		"GET /api/pay": {route: "/api/pay", status: 502,
			queries: []query{{"SELECT total FROM orders WHERE id = ?", []model.QueryParam{p("0", "1")}}},
			logs:    []logLine{{"info", "charging order 1 for 49.00"}, {"warn", "payment provider answered 502"}}},
		"POST /api/orders": {route: "/api/orders", status: 500,
			queries: []query{{"INSERT INTO orders (user_id, item) VALUES (?, ?)", []model.QueryParam{p("0", "1"), p("1", "notebook")}}},
			logs: []logLine{{"info", "creating order for user 1"},
				{"error", "request failed: NULL not allowed for column \"TOTAL\"; SQL statement:\nINSERT INTO orders (user_id, item) VALUES (?, ?) [23502-232]"}},
			exception: "org.h2.jdbc.JdbcSQLIntegrityConstraintViolationException"},
	}

	for _, tc := range []struct{ run, dbSystem string }{
		{"default", "h2"},                 // db.system and db.statement, the agent's default
		{"stable-database", "h2database"}, // db.system.name and db.query.text, -Dotel.semconv-stability.opt-in=database
	} {
		t.Run(tc.run, func(t *testing.T) {
			st := openStore(t)
			recordJavaAgentFixture(t, st, tc.run)

			// Four requests: the stub's server span is inside GET /api/pay's trace, and the
			// startup statements are root-less traces, so neither makes a request of its own.
			listed, err := st.ListRequests(store.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if len(listed) != len(want) {
				t.Fatalf("recorded %d requests, want %d: %+v", len(listed), len(want), listed)
			}

			for _, l := range listed {
				key := l.Method + " " + l.Path
				w, ok := want[key]
				if !ok {
					t.Errorf("unexpected request %s", key)
					continue
				}
				r, err := st.GetRequest(l.ID)
				if err != nil {
					t.Fatal(err)
				}
				if r.Kind != model.KindHTTP || r.Service != "spring-shop" || r.Route != w.route || r.StatusCode != w.status {
					t.Errorf("%s = {kind %s, service %q, route %q, status %d}, want http by spring-shop (spring.application.name), route %q, %d",
						key, r.Kind, r.Service, r.Route, r.StatusCode, w.route, w.status)
				}

				var queries []query
				for _, q := range r.Queries {
					if q.DBSystem != tc.dbSystem || q.RequestID != r.ID {
						t.Errorf("%s: query %q has db_system %q, request %s; want %q, %s", key, q.Statement, q.DBSystem, q.RequestID, tc.dbSystem, r.ID)
					}
					queries = append(queries, query{q.Statement, q.Params})
				}
				if !reflect.DeepEqual(queries, w.queries) {
					t.Errorf("%s: queries =\n  %+v\nwant\n  %+v", key, queries, w.queries)
				}

				var logs []logLine
				for _, lg := range r.Logs {
					if lg.RequestID != r.ID || lg.SpanID == "" {
						t.Errorf("%s: log %q has request %q, span %q; want %s and its span", key, lg.Message, lg.RequestID, lg.SpanID, r.ID)
					}
					logs = append(logs, logLine{lg.Level, lg.Message})
				}
				if !reflect.DeepEqual(logs, w.logs) {
					t.Errorf("%s: logs =\n  %q\nwant\n  %q", key, logs, w.logs)
				}

				var exceptions []string
				for _, e := range r.Exceptions {
					if e.Stack == "" {
						t.Errorf("%s: exception %s has no stack", key, e.Type)
					}
					exceptions = append(exceptions, e.Type)
				}
				if w.exception == "" && len(exceptions) != 0 || w.exception != "" && !reflect.DeepEqual(exceptions, []string{w.exception}) {
					t.Errorf("%s: exceptions = %v, want %q only", key, exceptions, w.exception)
				}

				switch key {
				case "GET /api/users":
					if len(r.Detections) != 1 || r.Detections[0].Type != model.DetectNPlusOne || r.Detections[0].Evidence["count"] != 6 {
						t.Errorf("%s: detections = %+v, want one n_plus_one of 6", key, r.Detections)
					}
				case "GET /api/pay":
					// The outbound POST to the stub, recorded by the JDK HttpClient instrumentation.
					if len(r.Outbound) != 1 {
						t.Fatalf("%s: outbound = %+v, want one call", key, r.Outbound)
					}
					o := r.Outbound[0]
					if o.Method != "POST" || !strings.HasPrefix(o.URL, "http://127.0.0.1:") || !strings.HasSuffix(o.URL, "/stub/charge") ||
						o.StatusCode != 502 || !o.Error || o.RequestID != r.ID {
						t.Errorf("%s: outbound = %+v, want POST http://127.0.0.1:<port>/stub/charge -> 502, failed, in request %s", key, o, r.ID)
					}
				default:
					if len(r.Outbound) != 0 {
						t.Errorf("%s: outbound = %+v, want none", key, r.Outbound)
					}
				}

				for _, sp := range r.Spans {
					for k := range sp.Attributes {
						if strings.HasPrefix(k, "db.query.parameter.") {
							t.Errorf("%s: span %q still stores %s", key, sp.Name, k)
						}
					}
				}
			}
		})
	}
}

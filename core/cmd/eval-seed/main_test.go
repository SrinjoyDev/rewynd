package main

import (
	"encoding/hex"
	"net"
	"path/filepath"
	"reflect"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/otlp"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// TestSeedRecordsEveryScenario seeds a store through the real OTLP/gRPC server and checks that
// each benchmark scenario (bench/agent-eval/manifest.json) records the root cause it is graded
// against, with exactly the detections a reader of the trace sees.
func TestSeedRecordsEveryScenario(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "eval.sqlite"))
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

	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := seed(conn); err != nil {
		t.Fatalf("seed: %v", err)
	}

	reqs, err := st.ListRequests(store.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 5 {
		t.Fatalf("recorded %d requests, want the 5 benchmark scenarios", len(reqs))
	}

	payments := "https://payments.acme.com/v1/charge"
	cases := []struct {
		task               string
		trace              int
		kind, method, path string
		status             int
		queries, outbound  int
		exceptions         []string
		outboundStatuses   []int
		detections         []model.DetectionType
	}{
		{task: "checkout-500", trace: 10, kind: "http", method: "POST", path: "/api/checkout", status: 500,
			queries: 2, exceptions: []string{"DatabaseError"}},
		{task: "users-nplus1", trace: 50, kind: "http", method: "GET", path: "/api/users", status: 200,
			queries: 51, detections: []model.DetectionType{model.DetectNPlusOne}},
		{task: "pay-502", trace: 200, kind: "http", method: "POST", path: "/api/pay", status: 502,
			outbound: 1, outboundStatuses: []int{500}},
		{task: "email-job", trace: 300, kind: "job",
			exceptions: []string{"SMTPConnectError"}},
		{task: "duplicate-payment", trace: 500, kind: "http", method: "POST", path: "/api/orders/42/pay", status: 200,
			outbound: 2, outboundStatuses: []int{200, 200}, detections: []model.DetectionType{model.DetectDuplicateCall}},
	}
	for _, c := range cases {
		t.Run(c.task, func(t *testing.T) {
			r, err := st.GetRequest(hex.EncodeToString(id(c.trace, 16)))
			if err != nil {
				t.Fatalf("GetRequest: %v", err)
			}
			if r.Kind != c.kind || r.StatusCode != c.status {
				t.Errorf("kind %q status %d, want %q %d", r.Kind, r.StatusCode, c.kind, c.status)
			}
			if c.kind == "http" && (r.Method != c.method || r.Path != c.path) {
				t.Errorf("request %s %s, want %s %s", r.Method, r.Path, c.method, c.path)
			}
			if len(r.Queries) != c.queries || len(r.Outbound) != c.outbound {
				t.Errorf("%d queries and %d outbound calls, want %d and %d", len(r.Queries), len(r.Outbound), c.queries, c.outbound)
			}
			var excs []string
			for _, e := range r.Exceptions {
				excs = append(excs, e.Type)
			}
			if !reflect.DeepEqual(excs, c.exceptions) {
				t.Errorf("exceptions %v, want %v", excs, c.exceptions)
			}
			var statuses []int
			for _, o := range r.Outbound {
				if o.Method != "POST" || o.URL != payments {
					t.Errorf("outbound %s %s, want POST %s", o.Method, o.URL, payments)
				}
				statuses = append(statuses, o.StatusCode)
			}
			if !reflect.DeepEqual(statuses, c.outboundStatuses) {
				t.Errorf("outbound statuses %v, want %v", statuses, c.outboundStatuses)
			}
			var types []model.DetectionType
			for _, d := range r.Detections {
				types = append(types, d.Type)
			}
			if !reflect.DeepEqual(types, c.detections) {
				t.Errorf("detections %v, want %v", types, c.detections)
			}
		})
	}

	// The duplicated payment is the double charge an agent must find: one high detection naming
	// the call, its count and both statuses.
	t.Run("duplicate-payment-detection", func(t *testing.T) {
		r, err := st.GetRequest(hex.EncodeToString(id(500, 16)))
		if err != nil {
			t.Fatalf("GetRequest: %v", err)
		}
		if len(r.Detections) != 1 {
			t.Fatalf("detections %+v, want one duplicate_outbound", r.Detections)
		}
		d := r.Detections[0]
		if d.Type != model.DetectDuplicateCall || d.Severity != "high" {
			t.Errorf("detection %s/%s, want duplicate_outbound/high", d.Type, d.Severity)
		}
		if want := "Duplicate outbound call — POST " + payments + " ×2"; d.Title != want {
			t.Errorf("title %q, want %q", d.Title, want)
		}
		wantEvidence := map[string]any{"method": "POST", "url": payments, "count": 2, "statuses": []int{200, 200}, "total_ms": 385.0}
		if !reflect.DeepEqual(d.Evidence, wantEvidence) {
			t.Errorf("evidence %v, want %v", d.Evidence, wantEvidence)
		}
	})
}

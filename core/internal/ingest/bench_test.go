package ingest

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/redact"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// The redaction budget (REQ-041 AC-6, Theo's ruling of 28 Oct 2026): on a 50-span batch,
// redaction adds under 20% to decode time and under 2% to decode + redaction + WriteBatch, with no
// more than 32 extra allocations per batch.
//
//	go test -run '^$' -bench 'BenchmarkDecodeTraces' -benchmem -count 10 ./internal/ingest | benchstat -
//
// BenchmarkDecodeTraces measures decoding alone. BenchmarkDecodeTracesRedacted runs what
// DecodeTraces runs, decodeTraces and then redact.Batch, and times the two halves of every
// iteration apart, so load on a shared machine slows both alike instead of skewing the ratio:
// redact-% is redaction's time as a share of decoding's. It then writes the batch to a store with
// the benchmark timer stopped, so ns/op and allocs/op stay decode + redaction, and path-% is
// redaction's share of decode + redaction + WriteBatch.

func BenchmarkDecodeTraces(b *testing.B) {
	req := benchExport()
	b.ReportAllocs()
	for b.Loop() {
		decodeTraces(req)
	}
}

func BenchmarkDecodeTracesRedacted(b *testing.B) {
	st, err := store.Open(filepath.Join(b.TempDir(), "rewynd.sqlite"))
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	req := benchExport()
	var decoding, redacting, writing time.Duration
	n := 0
	b.ReportAllocs()
	for b.Loop() {
		t0 := time.Now()
		batch := decodeTraces(req)
		t1 := time.Now()
		redact.Batch(&batch)
		t2 := time.Now()

		b.StopTimer()
		n++
		uniqueIDs(&batch, n) // spans are keyed by span id alone
		t3 := time.Now()
		if err := st.WriteBatch(batch); err != nil {
			b.Fatal(err)
		}
		decoding, redacting, writing = decoding+t1.Sub(t0), redacting+t2.Sub(t1), writing+time.Since(t3)
		b.StartTimer()
	}
	b.ReportMetric(100*float64(redacting)/float64(decoding), "redact-%")
	b.ReportMetric(100*float64(redacting)/float64(decoding+redacting+writing), "path-%")
}

// uniqueIDs gives the n-th copy of the batch its own trace and span ids.
func uniqueIDs(b *store.Batch, n int) {
	suffix := fmt.Sprintf("-%d", n)
	for i := range b.Requests {
		b.Requests[i].ID += suffix
		b.Requests[i].TraceID += suffix
	}
	for i := range b.Spans {
		sp := &b.Spans[i]
		sp.SpanID, sp.RequestID, sp.TraceID = sp.SpanID+suffix, sp.RequestID+suffix, sp.TraceID+suffix
	}
}

// benchExport is one request as the Node shim exports it from an Express app on pg, in 50 spans:
// the server span with the shim's header, body and response carriers, 8 middleware spans, 30
// queries with their values captured, 6 pool connects and 5 outbound calls with their response
// headers.
func benchExport() *coltracepb.ExportTraceServiceRequest {
	trace := []byte("bench-trace-0001")
	root := []byte("root0000")
	var spans []*tracepb.Span
	n := 0
	span := func(name string, kind tracepb.Span_SpanKind, attrs ...*commonpb.KeyValue) {
		n++
		spans = append(spans, &tracepb.Span{
			TraceId: trace, SpanId: []byte(fmt.Sprintf("span%04d", n)), ParentSpanId: root, Name: name, Kind: kind,
			StartTimeUnixNano: uint64(1_000_000 + n*1000), EndTimeUnixNano: uint64(1_000_500 + n*1000),
			Status: &tracepb.Status{}, Attributes: attrs,
		})
	}

	spans = append(spans, &tracepb.Span{
		TraceId: trace, SpanId: root, Name: "POST /api/orders", Kind: tracepb.Span_SPAN_KIND_SERVER,
		StartTimeUnixNano: 1_000_000, EndTimeUnixNano: 90_000_000, Status: &tracepb.Status{},
		Attributes: []*commonpb.KeyValue{
			anyKV("http.method", "POST"), anyKV("http.target", "/api/orders?expand=items"), anyKV("http.route", "/api/orders"),
			anyKV("http.scheme", "http"), anyKV("http.flavor", "1.1"), anyKV("http.status_code", 201),
			anyKV("http.user_agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"),
			anyKV("net.host.name", "localhost"), anyKV("net.host.port", 3000), anyKV("net.peer.ip", "::1"), anyKV("net.peer.port", 51234),
			anyKV("rewynd.request.headers", `{"host":"localhost:3000","connection":"keep-alive","content-length":"212",`+
				`"sec-ch-ua":"\"Chromium\";v=\"131\"","accept":"application/json","content-type":"application/json",`+
				`"user-agent":"Mozilla/5.0 (X11; Linux x86_64) Chrome/131.0","origin":"http://localhost:5173",`+
				`"referer":"http://localhost:5173/checkout","accept-encoding":"gzip, deflate, br","accept-language":"en-GB,en;q=0.9",`+
				`"authorization":"[redacted]","cookie":"[redacted]","x-request-id":"6f1c2b4e-0d9a-4f3b-8e1d-2a4f5c8e1d2a",`+
				`"traceparent":"00-6928a80f1c2b4e0d9a7f3b5c8e1d2a4f-1c2b4e0d9a7f3b5c-01"}`),
			anyKV("rewynd.request.body", `{"customerId":"c_8f2e1a","currency":"EUR","items":[{"sku":"BK-1042","qty":2,"price":"19.90"},`+
				`{"sku":"MG-0007","qty":1,"price":"8.50"},{"sku":"ST-2210","qty":3,"price":"2.10"}],`+
				`"shipping":{"method":"standard","address":{"line1":"12 Rue de la Paix","city":"Paris","postcode":"75002","country":"FR"}},`+
				`"coupon":"AUTUMN10","note":"Leave at the door"}`),
			anyKV("rewynd.response.headers", `{"x-powered-by":"Express","content-type":"application/json; charset=utf-8",`+
				`"content-length":"148","etag":"W/\"94-k1Xh3PuU0rT9b8xjVxXn6eYtcuA\"","location":"/api/orders/ord_1042"}`),
		},
	})
	for _, mw := range []string{"query", "expressInit", "corsMiddleware", "jsonParser", "urlencodedParser", "requestId", "auth", "router"} {
		span("middleware - "+mw, tracepb.Span_SPAN_KIND_INTERNAL,
			anyKV("express.name", mw), anyKV("express.type", "middleware"), anyKV("http.route", "/"))
	}
	queries := []struct {
		stmt   string
		values []any
	}{
		{"SELECT id, email, name, role FROM users WHERE id = $1", []any{"u_1042"}},
		{"SELECT user_id, expires_at FROM sessions WHERE token = $1 AND expires_at > now()", []any{"s_0f1e2d3c4b5a"}},
		{"BEGIN", nil},
		{"SELECT id, name, price, stock FROM products WHERE sku = $1 FOR UPDATE", []any{"BK-1042"}},
		{"SELECT id, name, price, stock FROM products WHERE sku = $1 FOR UPDATE", []any{"MG-0007"}},
		{"SELECT id, name, price, stock FROM products WHERE sku = $1 FOR UPDATE", []any{"ST-2210"}},
		{"SELECT code, percent_off, valid_until FROM coupons WHERE code = $1 AND active = true", []any{"AUTUMN10"}},
		{"INSERT INTO orders (customer_id, currency, coupon_code, note, status) VALUES ($1, $2, $3, $4, $5) RETURNING id",
			[]any{"c_8f2e1a", "EUR", "AUTUMN10", "Leave at the door", "pending"}},
		{"INSERT INTO order_items (order_id, product_id, qty, unit_price) VALUES ($1, $2, $3, $4)", []any{"ord_1042", "p_1", "2", "19.90"}},
		{"INSERT INTO order_items (order_id, product_id, qty, unit_price) VALUES ($1, $2, $3, $4)", []any{"ord_1042", "p_2", "1", "8.50"}},
		{"INSERT INTO order_items (order_id, product_id, qty, unit_price) VALUES ($1, $2, $3, $4)", []any{"ord_1042", "p_3", "3", "2.10"}},
		{"UPDATE products SET stock = stock - $1 WHERE id = $2", []any{"2", "p_1"}},
		{"UPDATE products SET stock = stock - $1 WHERE id = $2", []any{"1", "p_2"}},
		{"UPDATE products SET stock = stock - $1 WHERE id = $2", []any{"3", "p_3"}},
		{"INSERT INTO addresses (order_id, line1, city, postcode, country) VALUES ($1, $2, $3, $4, $5)",
			[]any{"ord_1042", "12 Rue de la Paix", "Paris", "75002", "FR"}},
		{"SELECT rate FROM tax_rates WHERE country = $1 AND category = $2", []any{"FR", "books"}},
		{"SELECT rate FROM tax_rates WHERE country = $1 AND category = $2", []any{"FR", "general"}},
		{"UPDATE orders SET subtotal = $1, tax = $2, total = $3 WHERE id = $4", []any{"54.60", "10.92", "65.52", "ord_1042"}},
		{"INSERT INTO payments (order_id, provider, amount, currency, status) VALUES ($1, $2, $3, $4, $5)",
			[]any{"ord_1042", "stripe", "65.52", "EUR", "requires_capture"}},
		{"UPDATE coupons SET uses = uses + 1 WHERE code = $1", []any{"AUTUMN10"}},
		{"INSERT INTO audit_log (actor_id, action, entity, entity_id, at) VALUES ($1, $2, $3, $4, now())",
			[]any{"u_1042", "order.create", "order", "ord_1042"}},
		{"COMMIT", nil},
		{"SELECT o.id, o.status, o.total, c.email FROM orders o JOIN customers c ON c.id = o.customer_id WHERE o.id = $1", []any{"ord_1042"}},
		{"SELECT product_id, qty, unit_price FROM order_items WHERE order_id = $1 ORDER BY id", []any{"ord_1042"}},
		{"SELECT id, title FROM recommendations WHERE user_id = $1 LIMIT 5", []any{"u_1042"}},
		{"SELECT id, title FROM recommendations WHERE user_id = $1 LIMIT 5", []any{"u_1042"}},
		{"SELECT count(*) FROM orders WHERE customer_id = $1 AND created_at > now() - interval '30 days'", []any{"c_8f2e1a"}},
		{"INSERT INTO outbox (topic, payload) VALUES ($1, $2)", []any{"order.created", `{"orderId":"ord_1042","total":"65.52"}`}},
		{"SELECT value FROM feature_flags WHERE name = $1", []any{"checkout.v2"}},
		{"UPDATE users SET last_order_at = now() WHERE id = $1", []any{"u_1042"}},
	}
	for _, q := range queries {
		attrs := []*commonpb.KeyValue{
			anyKV("db.system", "postgresql"), anyKV("db.name", "shop"), anyKV("db.user", "app"),
			anyKV("db.connection_string", "postgresql://localhost:5432/shop"), anyKV("net.peer.name", "localhost"),
			anyKV("net.peer.port", 5432), anyKV("db.statement", q.stmt),
		}
		if q.values != nil {
			attrs = append(attrs, anyKV("db.postgresql.values", q.values))
		}
		span("pg.query:"+strings.Fields(q.stmt)[0]+" shop", tracepb.Span_SPAN_KIND_CLIENT, attrs...)
	}
	for range 6 {
		span("pg-pool.connect", tracepb.Span_SPAN_KIND_INTERNAL, anyKV("db.system", "postgresql"), anyKV("db.name", "shop"),
			anyKV("net.peer.name", "localhost"), anyKV("net.peer.port", 5432))
	}
	for i, url := range []string{
		"https://api.stripe.example/v1/payment_intents", "https://api.stripe.example/v1/payment_intents/pi_3Q/confirm",
		"http://inventory.internal:8080/reserve", "http://mailer.internal:8025/send", "https://hooks.example/orders/created",
	} {
		span("POST", tracepb.Span_SPAN_KIND_CLIENT,
			anyKV("http.method", "POST"), anyKV("http.url", url), anyKV("http.status_code", 200), anyKV("http.flavor", "1.1"),
			anyKV("net.peer.name", "upstream"), anyKV("net.peer.port", 443),
			anyKV("rewynd.response.headers", fmt.Sprintf(`{"content-type":"application/json","content-length":"%d",`+
				`"date":"Wed, 28 Oct 2026 10:00:00 GMT","x-request-id":"req_%d","connection":"keep-alive"}`, 300+i, i)))
	}
	return &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
			anyKV("service.name", "shop-api"), anyKV("telemetry.sdk.language", "nodejs"),
			anyKV("telemetry.sdk.name", "opentelemetry"), anyKV("telemetry.sdk.version", "2.7.1"),
		}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
	}}}
}

// The benchmark's batch is what the description says it is.
func TestBenchExportShape(t *testing.T) {
	b := decodeTraces(benchExport())
	counts := map[string]int{}
	for _, sp := range b.Spans {
		counts[string(sp.Type)]++
	}
	if len(b.Spans) != 50 || counts["db_query"] != 30 || counts["http_client"] != 5 || counts["http_server"] != 1 || len(b.Requests) != 1 {
		t.Fatalf("bench batch: %d spans %v, %d requests", len(b.Spans), counts, len(b.Requests))
	}
}

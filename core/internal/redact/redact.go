// Package redact removes secrets from a decoded batch before the store writes it, so a secret
// never reaches the database file, any reader, the HTML export or a copied JSON (dashboard
// REQ-041, NFR-008, Technical Design §5.4, TD-09 and threat T12).
//
// ingest.DecodeTraces and ingest.DecodeLogs call Batch once on every batch, so both OTLP
// receivers (HTTP and gRPC) and every SDK, with or without a rewynd shim, pass through it. The
// package is pure: no I/O, no logging, no settings, and no way to turn it off (D-10). It adds
// to the Node shim's own header and body redaction and never relies on it.
//
// Four rules, as REQ-041 states them:
//  1. Sensitive keys: the value of an attribute key (at any depth), a header name or a JSON body
//     object key that SensitiveKey accepts becomes Marker.
//  2. Named query parameters follow rule 1 on the parameter's name.
//  3. Positional query parameters bound to a sensitive column become Marker (Params, sql.go).
//  4. Credential shapes: a value starting "Bearer " or "Basic " becomes MarkerAuth, and JWTs, PEM
//     private key blocks and AWS access key ids are replaced in place, in values and in free text
//     (Shapes, shapes.go).
package redact

import (
	"strings"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// The markers a redacted value is stored as.
const (
	Marker     = "[redacted]"
	MarkerAuth = "[redacted:auth]"
	MarkerJWT  = "[redacted:jwt]"
	MarkerPEM  = "[redacted:pem]"
	MarkerAWS  = "[redacted:aws_key]"
)

// The span attributes the Node shim carries a request's payload in (packages/shim-node). Their
// values are JSON documents, so rule 1 applies to the keys inside them too.
const (
	reqHeadersAttr  = "rewynd.request.headers"
	respHeadersAttr = "rewynd.response.headers"
	reqBodyAttr     = "rewynd.request.body"
	paramsAttr      = "rewynd.db.params" // ingest's canonical []model.QueryParam (REWYND-006)
	statementAttr   = "db.statement"     // ingest's canonical statement text
)

// Batch redacts every value b holds that the store will write, in place: requests' labels,
// headers, query and bodies; spans' names, attributes and query parameters; logs' messages and
// attributes; exceptions' types, messages and stacks.
func Batch(b *store.Batch) {
	for i := range b.Requests {
		r := &b.Requests[i]
		r.Method, r.Path, r.Route = Shapes(r.Method), Shapes(r.Path), Shapes(r.Route)
		payload(r.Request)
		payload(r.Response)
	}
	for i := range b.Spans {
		sp := &b.Spans[i]
		sp.Name = Shapes(sp.Name)
		spanAttributes(sp.Attributes)
	}
	for i := range b.Logs {
		l := &b.Logs[i]
		l.Message = Shapes(l.Message)
		attributes(l.Attributes)
	}
	for i := range b.Exceptions {
		e := &b.Exceptions[i]
		e.Type, e.Message, e.Stack = Shapes(e.Type), Shapes(e.Message), Shapes(e.Stack)
	}
}

// Value redacts one decoded attribute value by rules 1 and 4 and returns it: the keys of maps at
// any depth, and every string in it. Maps and slices are redacted in place. ingest uses it for a
// structured log body, whose keys would be lost once the body is flattened into the message.
func Value(v any) any {
	switch x := v.(type) {
	case string:
		return value(x)
	case map[string]any:
		attributes(x)
	case []any:
		for i, e := range x {
			x[i] = Value(e)
		}
	}
	return v
}

// spanAttributes redacts a span's attributes. The statement is read before the walk, because the
// tokenizer must see the placeholders and columns the shape scan could rewrite.
func spanAttributes(attrs map[string]any) {
	if params, ok := attrs[paramsAttr].([]model.QueryParam); ok && len(params) > 0 {
		stmt, _ := attrs[statementAttr].(string)
		if r := Params(stmt, params); &r[0] != &params[0] {
			attrs[paramsAttr] = r
		}
	}
	for k, v := range attrs {
		switch x := v.(type) {
		case []model.QueryParam:
			if k == paramsAttr {
				continue
			}
		case string:
			if k != "" && k[0] == 'r' && (k == reqHeadersAttr || k == respHeadersAttr || k == reqBodyAttr) {
				if r := body(x); r != x {
					attrs[k] = r
				}
				continue
			}
		}
		redactAttr(attrs, k, v)
	}
}

// attributes redacts a map of attributes in place, recursing into maps and arrays.
func attributes(m map[string]any) {
	for k, v := range m {
		redactAttr(m, k, v)
	}
}

func redactAttr(m map[string]any, k string, v any) {
	if SensitiveKey(k) {
		if present(v) && v != Marker {
			m[k] = Marker
		}
		return
	}
	switch x := v.(type) {
	case string:
		if r := value(x); r != x {
			m[k] = r
		}
	case map[string]any, []any:
		Value(x)
	}
}

// present reports whether a value carries anything to hide; an empty or absent value is kept, so
// a redaction always means a value existed.
func present(v any) bool {
	return v != nil && v != ""
}

// value redacts one string value by rule 4: a credential with an auth scheme is replaced whole,
// and any credential shape inside is replaced in place.
func value(s string) string {
	if isAuth(s) {
		return MarkerAuth
	}
	return Shapes(s)
}

// isAuth reports whether s matches ^(Bearer|Basic) \S+: an HTTP credential with its scheme.
func isAuth(s string) bool {
	if len(s) < len("Basic x") || s[0] != 'B' {
		return false
	}
	rest, ok := strings.CutPrefix(s, "Bearer ")
	if !ok {
		if rest, ok = strings.CutPrefix(s, "Basic "); !ok {
			return false
		}
	}
	return rest != "" && !strings.ContainsRune(" \t\n\f\r", rune(rest[0]))
}

// payload redacts a request's or response's recorded headers, query and body.
func payload(p *model.HTTPPayload) {
	if p == nil {
		return
	}
	stringMap(p.Headers)
	stringMap(p.Query)
	p.Body = body(p.Body)
}

// stringMap redacts a header or query map: sensitive names by rule 1, every value by rule 4.
func stringMap(m map[string]string) {
	for k, v := range m {
		switch {
		case SensitiveKey(k):
			if v != "" && v != Marker {
				m[k] = Marker
			}
		default:
			if r := value(v); r != v {
				m[k] = r
			}
		}
	}
}

// body redacts a recorded body, or the shim's header carrier (a JSON object of header names to
// values). A body that parses as JSON keeps its bytes except the values it redacts: the value of
// every sensitive object key at any depth (rule 1) and every string value (rule 4). Any other body
// is redacted as one value: replaced whole when it is a credential with its scheme, and otherwise
// scanned for credential shapes in place.
func body(s string) string {
	if r, ok := jsonText(s); ok {
		return r
	}
	return value(s)
}

package ingest

import (
	"fmt"
	"strings"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/redact"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// DecodeLogs decodes a log export into a batch for the store, with every secret in it already
// redacted (REQ-041): both OTLP receivers write only what this returns.
func DecodeLogs(req *collogspb.ExportLogsServiceRequest) store.Batch {
	var b store.Batch
	for _, rl := range req.ResourceLogs {
		service := resourceService(rl.Resource)
		language := firstAttr(attrsToMap(rl.Resource.GetAttributes()), "telemetry.sdk.language")
		for _, sl := range rl.ScopeLogs {
			source := logSource(sl.Scope.GetName(), language)
			for _, lr := range sl.LogRecords {
				l := decodeLog(lr, source, service)
				b.Logs = append(b.Logs, l)
				if e, ok := logException(l); ok {
					b.Exceptions = append(b.Exceptions, e)
				}
			}
		}
	}
	redact.Batch(&b)
	return b
}

// logException is the exception a log record carries in its exception.* attributes, the way
// Python's logging handler, ASP.NET Core and the Java agent's log signal send one (REQ-152). The
// log line is kept as it is. The store keeps one exception per request, type and message, so an
// exception also recorded as a span event is stored once (D-114).
func logException(l model.Log) (model.Exception, bool) {
	typ := firstAttr(l.Attributes, "exception.type")
	stack := firstAttr(l.Attributes, "exception.stacktrace")
	if typ == "" && stack == "" {
		return model.Exception{}, false
	}
	message := firstAttr(l.Attributes, "exception.message")
	if message == "" {
		message = l.Message
	}
	return model.Exception{
		ID: newID("exc"), RequestID: l.RequestID, SpanID: l.SpanID,
		Type: typ, Message: message, Stack: stack, At: l.At,
	}, true
}

func decodeLog(lr *logspb.LogRecord, source, service string) model.Log {
	at := int64(lr.TimeUnixNano)
	if at == 0 {
		at = int64(lr.ObservedTimeUnixNano)
	}
	traceID := hexID(lr.TraceId)
	attrs := attrsToMap(lr.Attributes)
	if service != "" {
		if attrs == nil {
			attrs = map[string]any{}
		}
		attrs["service.name"] = service
	}
	return model.Log{
		ID:         newID("log"),
		RequestID:  traceID, // empty => unattributed; we never guess a parent
		Service:    service,
		TraceID:    traceID,
		SpanID:     hexID(lr.SpanId),
		At:         at,
		Level:      severityText(lr),
		Message:    bodyString(lr.Body),
		Source:     source,
		Attributes: attrs,
	}
}

func severityText(lr *logspb.LogRecord) string {
	if lr.SeverityText != "" {
		return strings.ToLower(lr.SeverityText)
	}
	switch n := lr.SeverityNumber; {
	case n >= 21:
		return "fatal"
	case n >= 17:
		return "error"
	case n >= 13:
		return "warn"
	case n >= 9:
		return "info"
	case n >= 5:
		return "debug"
	case n >= 1:
		return "trace"
	}
	return ""
}

// bodyString is a log body as message text. A structured body (a map or an array) is redacted by
// key before it is flattened, because its keys are gone once it is text.
func bodyString(v *commonpb.AnyValue) string {
	if v == nil {
		return ""
	}
	if s, ok := v.Value.(*commonpb.AnyValue_StringValue); ok {
		return s.StringValue
	}
	return fmt.Sprint(redact.Value(anyValue(v)))
}

// logSource names where a log came from, from its instrumentation scope and the resource's
// telemetry.sdk.language. The result is a free string: console, pino, winston, bunyan, logging,
// the scope name, or otel when there is no scope.
func logSource(scope, language string) string {
	switch {
	case scope == "":
		return "otel"
	case scope == "@opentelemetry/instrumentation-console", scope == "@rewynd/shim/console":
		return "console"
	case language == "python":
		// The Python logging handler names its scope after the logger (testdata/python-logging),
		// so any name is possible. Checked before the Node library names below, so a Python
		// logger called "pinotdb" is not labelled pino.
		return "logging"
	case strings.Contains(scope, "pino"):
		return "pino"
	case strings.Contains(scope, "winston"):
		return "winston"
	case strings.Contains(scope, "bunyan"):
		return "bunyan"
	default:
		return scope
	}
}

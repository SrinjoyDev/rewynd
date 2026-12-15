package otlp

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/SrinjoyDev/rewynd/core/internal/ratelog"
)

// Limits on one OTLP/HTTP export (NFR-006, threat T11). An SDK's batches sit far below both; they
// only stop a malformed or hostile body from exhausting the core's memory. The gRPC receiver keeps
// grpc-go's 4 MiB receive limit.
const (
	maxBodyBytes    = 32 << 20 // the body as sent
	maxDecodedBytes = 64 << 20 // a gzip body once decoded
)

// errTooLarge reports a gzip body that decodes past maxDecodedBytes.
var errTooLarge = errors.New("request body too large")

// The kinds of refusal, as the core's stderr names them, with the fixed reason each line gives.
const (
	refusedBrowser  = "otlp-browser"
	refusedTooLarge = "too-large"
)

var refusalReasons = map[string]string{
	refusedBrowser:  "browser-originated posts are not accepted (browser-side OpenTelemetry is not supported)",
	refusedTooLarge: "the body was over 32 MiB, or over 64 MiB after gzip decoding",
}

// guard wraps the receiver's mux. Before routing, it refuses a browser-originated request, so a web
// page the developer visits cannot inject telemetry that the developer or their agent would trust as
// recorded (threat T6), and it bounds every body to maxBodyBytes.
func (rc *Receiver) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if browserOriginated(req.Header) {
			rc.refusals.Add(refusedBrowser)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if req.ContentLength > maxBodyBytes {
			rc.refuseTooLarge(w)
			return
		}
		req.Body = http.MaxBytesReader(w, req.Body, maxBodyBytes)
		next.ServeHTTP(w, req)
	})
}

// browserOriginated reports whether a browser made the request. Browsers send Origin with every POST
// and every cross-origin request, and Sec-Fetch-Site with every request, "none" only for one the user
// started from the address bar or a bookmark. Server-side exporters send neither header.
func browserOriginated(h http.Header) bool {
	if _, ok := h["Origin"]; ok {
		return true
	}
	for _, v := range h.Values("Sec-Fetch-Site") {
		if v != "none" {
			return true
		}
	}
	return false
}

// bodyError answers an export whose body could not be read: 413 when it went past a limit, else 400.
func (rc *Receiver) bodyError(w http.ResponseWriter, err error) {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) || errors.Is(err, errTooLarge) {
		rc.refuseTooLarge(w)
		return
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
}

func (rc *Receiver) refuseTooLarge(w http.ResponseWriter) {
	rc.refusals.Add(refusedTooLarge)
	http.Error(w, "request body too large: the limit is 32 MiB, or 64 MiB after gzip decoding", http.StatusRequestEntityTooLarge)
}

// newRefusalLog reports refused requests on w, at most one line per minute per kind, naming the
// kind, the count and the kind's fixed reason, never anything from the request.
func newRefusalLog(w io.Writer) *ratelog.Log {
	return ratelog.New(w, func(kind string, n int) string {
		return fmt.Sprintf("rewynd: OTLP/HTTP refused %d %s [%s]: %s", n, ratelog.Requests(n), kind, refusalReasons[kind])
	})
}

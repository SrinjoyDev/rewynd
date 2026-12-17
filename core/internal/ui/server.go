// Package ui is the dashboard server: the HTML shell and assets embedded in the binary, and the
// versioned read API under /api/v1, behind the localhost guards of Technical Design §5.5. The
// daemon owns the listener and the http.Server; this package is their handler.
package ui

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"

	"github.com/SrinjoyDev/rewynd/core/internal/ratelog"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// apiVersion is the read API's version, carried by every JSON response. It moves independently
// of model.SchemaVersion: fields are only added within v1 (Technical Design §6.1).
const apiVersion = 1

// Options is what the dashboard serves and how it is reached.
type Options struct {
	Store        *store.Store
	Version      string    // the rewynd version, as `rewynd version` prints it
	BuildID      string    // Version and the assets' manifest digest (BuildID)
	DataDir      string    // the data directory, where snapshots and core.log live
	DBPath       string    // the database the store was opened from
	Capacity     int       // the ring-buffer size the core prunes to
	OTLPHTTPAddr string    // the bound OTLP/HTTP address
	OTLPGRPCAddr string    // the bound OTLP/gRPC address, "" when gRPC is disabled
	UIAddr       string    // the bound dashboard address, host:port
	Assets       fs.FS     // the shell and assets; nil serves the ones embedded in the binary
	Stderr       io.Writer // the core's stderr, for the refusal and recovery lines
}

type server struct {
	o        Options
	assets   fs.FS
	token    string          // the mutation token, new for every server
	hosts    map[string]bool // the Host values hostGuard allows, lower-cased
	cop      *http.CrossOriginProtection
	refusals *ratelog.Log
	panics   *ratelog.Log
}

// New returns the dashboard's handler. Each call makes a new mutation token, so the token
// changes on every core start.
func New(o Options) http.Handler {
	s := newServer(o)
	return s.handler(s.routes())
}

func newServer(o Options) *server {
	if o.Stderr == nil {
		o.Stderr = io.Discard
	}
	assets := o.Assets
	if assets == nil {
		assets = Embedded()
	}
	var token [32]byte
	_, _ = rand.Read(token[:]) // never fails: crypto/rand crashes the program instead
	return &server{
		o:        o,
		assets:   assets,
		token:    hex.EncodeToString(token[:]),
		hosts:    allowedHosts(o.UIAddr),
		cop:      http.NewCrossOriginProtection(),
		refusals: newRefusalLog(o.Stderr),
		panics:   newPanicLog(o.Stderr),
	}
}

func (s *server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/meta", s.meta)
	mux.HandleFunc("GET /api/v1/head", s.head)
	// The client routes all get the shell; the page itself reads the path.
	mux.HandleFunc("GET /{$}", s.shell)
	mux.HandleFunc("GET /requests/{id}", s.shell)
	mux.HandleFunc("GET /load", s.shell)
	mux.HandleFunc("GET /compare/{before}/{after}", s.shell)
	mux.HandleFunc("GET /assets/{file...}", s.asset)
	s.requestRoutes(mux)
	s.loadRoutes(mux)
	return mux
}

// handler wraps the routes in the dashboard's middleware, outermost first: recoverer, hostGuard
// (before routing, so pages, assets and API alike are covered), headers, apiGuard (/api/* only)
// and mutationGuard (POST and DELETE only).
func (s *server) handler(routes http.Handler) http.Handler {
	return s.recoverer(s.hostGuard(s.headers(s.apiGuard(s.mutationGuard(routes)))))
}

// recoverer turns a handler panic into a 500 Problem with no recorded data, and one line naming
// the route and the panic's type, never its value, which can hold recorded content (threat T15).
// The standard library's own recovery would log the value. http.ErrAbortHandler keeps its
// meaning: the server aborts the response without logging.
func (s *server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tw := &trackingWriter{ResponseWriter: w}
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			route := r.Pattern // set by the mux on this request; empty if the panic came first
			if route == "" {
				route = "an unrouted request"
			}
			s.panics.Add(fmt.Sprintf("%s: %T", route, v))
			if tw.wrote {
				panic(http.ErrAbortHandler) // the response has begun: end the connection
			}
			clear(w.Header())
			writeProblem(w, slugInternal, "the dashboard hit an internal error; recording continues", nil)
		}()
		next.ServeHTTP(tw, r)
	})
}

// trackingWriter records whether a response has begun.
type trackingWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *trackingWriter) WriteHeader(code int) {
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *trackingWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection's writer.
func (w *trackingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// writeJSON answers 200 with v as JSON.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

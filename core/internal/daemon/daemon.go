// Package daemon runs the long-lived core: the OTLP receivers (sole writer to the store), the
// ring-buffer prune loop and the dashboard. CLI/TUI/MCP are separate read clients over the same DB
// file.
package daemon

import (
	"context"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/otlp"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
	"github.com/SrinjoyDev/rewynd/core/internal/ui"
)

type Options struct {
	Addr        string // OTLP/HTTP listen address
	GRPCAddr    string // OTLP/gRPC listen address
	DBPath      string
	MaxRequests int
	UI          bool   // serve the dashboard
	UIAddr      string // the dashboard's listen address; it must be a loopback address
	UIAssets    fs.FS  // the dashboard's shell and assets; nil serves the embedded ones
	Version     string // the rewynd version the dashboard reports
}

func (o *Options) withDefaults() {
	if o.Addr == "" {
		o.Addr = config.DefaultOTLPAddr
	}
	if o.GRPCAddr == "" {
		o.GRPCAddr = config.DefaultOTLPGRPCAddr
	}
	if o.DBPath == "" {
		o.DBPath = config.DBPath()
	}
	if o.MaxRequests == 0 {
		o.MaxRequests = config.MaxRequests()
	}
	if o.UIAddr == "" {
		o.UIAddr = config.DefaultUIAddr
	}
	if o.UIAssets == nil {
		o.UIAssets = ui.Embedded()
	}
}

// Run starts the OTLP/HTTP and OTLP/gRPC receivers and the dashboard, and blocks until ctx is
// cancelled or a server errors. OTLP/HTTP is bound first and its failure is fatal, so a second core
// racing this one exits before binding anything else. gRPC and the dashboard are best-effort: if
// a port is taken (another collector, say), the core still records over HTTP rather than refusing
// to start. The dashboard's server is its own http.Server, so its timeouts and guards never touch
// OTLP traffic, and nothing it does can stop ingest or pruning.
func Run(ctx context.Context, opts Options) error {
	opts.withDefaults()
	// Refuse a non-loopback dashboard before anything is bound (NFR-001); `serve` has already
	// checked, and any other caller gets the same guarantee.
	if opts.UI {
		if _, _, err := config.ParseUIAddr(opts.UIAddr); err != nil {
			return err
		}
	}
	dir, err := config.EnsureDataDir()
	if err != nil {
		return err
	}
	// Only the daemon tightens what an older version left readable; read clients never do.
	logf := func(format string, args ...any) { fmt.Fprintln(os.Stderr, fmt.Sprintf(format, args...)) }
	if err := config.TightenPerms(dir, logf); err != nil {
		fmt.Fprintf(os.Stderr, "rewynd: could not make %q private: %v\n", dir, err)
	}
	// REWYND_DB may place the database outside the data directory.
	if err := os.MkdirAll(filepath.Dir(opts.DBPath), 0o700); err != nil {
		return err
	}
	st, err := store.Open(opts.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	httpLn, err := net.Listen("tcp", opts.Addr)
	if err != nil {
		return err
	}
	httpSrv := &http.Server{Handler: otlp.NewReceiver(st).Handler()}

	grpcSrv := otlp.NewGRPCServer(st)
	grpcLn, grpcErr := net.Listen("tcp", opts.GRPCAddr)
	if grpcErr != nil {
		fmt.Fprintf(os.Stderr, "rewynd: OTLP/gRPC disabled (%s unavailable: %v); HTTP only\n", opts.GRPCAddr, grpcErr)
		grpcSrv = nil
	}

	var uiSrv *http.Server
	var uiLn net.Listener
	if opts.UI {
		var uiErr error
		if uiLn, uiErr = net.Listen("tcp", opts.UIAddr); uiErr != nil {
			fmt.Fprintf(os.Stderr, "rewynd: dashboard disabled (%s unavailable: %v)\n", opts.UIAddr, uiErr)
		} else {
			grpcAddr := ""
			if grpcSrv != nil {
				grpcAddr = grpcLn.Addr().String()
			}
			uiSrv = newUIServer(ui.New(ui.Options{
				Store:        st,
				Version:      opts.Version,
				BuildID:      ui.BuildID(opts.Version, opts.UIAssets),
				DataDir:      dir,
				DBPath:       opts.DBPath,
				Capacity:     opts.MaxRequests,
				OTLPHTTPAddr: httpLn.Addr().String(),
				OTLPGRPCAddr: grpcAddr,
				UIAddr:       uiLn.Addr().String(),
				Assets:       opts.UIAssets,
				Stderr:       os.Stderr,
			}))
		}
	}
	fmt.Fprintln(os.Stderr, startupLine(httpLn, grpcLn, uiLn, opts.DBPath))

	go pruneLoop(ctx, st, opts.MaxRequests)
	// Only the daemon fills the service index for requests an older core recorded.
	go func() {
		if err := st.Backfill(ctx); err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "rewynd: service index backfill stopped: %v\n", err)
		}
	}()

	errc := make(chan error, 2)
	go func() {
		if err := httpSrv.Serve(httpLn); err != nil && err != http.ErrServerClosed {
			errc <- err
		}
	}()
	if grpcSrv != nil {
		go func() {
			if err := grpcSrv.Serve(grpcLn); err != nil {
				errc <- err
			}
		}()
	}
	if uiSrv != nil {
		go serveDashboard(uiSrv, uiLn)
	}

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errc:
	}
	shutdown(httpSrv)
	if grpcSrv != nil {
		stopGRPC(grpcSrv)
	}
	if uiSrv != nil {
		shutdown(uiSrv)
	}
	return runErr
}

// shutdown gives a server 2 s to finish what it is serving, then closes what is left, such as a
// dashboard client that stopped reading.
func shutdown(srv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if srv.Shutdown(ctx) != nil {
		_ = srv.Close()
	}
}

// serveDashboard serves the dashboard until it is shut down. Should its server stop on an error,
// that is one line on stderr and the end of the dashboard alone: it never reaches the core's error
// channel, so OTLP ingest and pruning carry on (NFR-017).
func serveDashboard(srv *http.Server, ln net.Listener) {
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "rewynd: dashboard stopped (%s: %v); recording continues\n", ln.Addr(), err)
	}
}

// newUIServer is the dashboard's http.Server, with the limits of Technical Design §5.1: a client
// that stalls sending its headers or body, or reading the response, is cut off, idle keep-alive
// connections are closed, and the server's own error messages are rate-limited.
func newUIServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          ui.ErrorLog(os.Stderr),
	}
}

// startupLine is the one line the core prints once its listeners are known: the OTLP addresses,
// the dashboard's URL or "dashboard disabled", and the database. A nil listener is a part that
// is disabled.
func startupLine(httpLn, grpcLn, uiLn net.Listener, dbPath string) string {
	grpc := " (OTLP/gRPC disabled)"
	if grpcLn != nil {
		grpc = " and " + grpcLn.Addr().String() + " (OTLP/gRPC)"
	}
	dashboard := "dashboard disabled"
	if uiLn != nil {
		dashboard = "dashboard http://" + uiLn.Addr().String() + "/"
	}
	return fmt.Sprintf("rewynd core listening on %s (OTLP/HTTP)%s — %s — db %s", httpLn.Addr(), grpc, dashboard, dbPath)
}

// stopGRPC drains in-flight exports, but never hangs shutdown waiting on a stuck stream.
func stopGRPC(s interface {
	GracefulStop()
	Stop()
}) {
	done := make(chan struct{})
	go func() { s.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		s.Stop()
	}
}

func pruneLoop(ctx context.Context, st *store.Store, max int) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = st.Prune(max)
		}
	}
}

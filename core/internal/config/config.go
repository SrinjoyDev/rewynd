// Package config holds rewynd's zero-config defaults and resolved paths.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	DefaultOTLPAddr     = "127.0.0.1:4318" // OTLP/HTTP
	DefaultOTLPGRPCAddr = "127.0.0.1:4317" // OTLP/gRPC (the SDK default)
	DefaultUIAddr       = "127.0.0.1:4319" // the dashboard
	DefaultMaxRequests  = 1000

	// UIOff is the REWYND_UI_ADDR value that turns the dashboard off, like `serve --no-ui`.
	UIOff = "off"

	dbFile = "rewynd.sqlite" // the database's name inside the data directory
)

// MaxRequests is the ring-buffer ceiling: how many recent requests to retain before pruning.
// Defaults to 1000 (plenty for local dev); raise it via REWYND_MAX_REQUESTS for large projects
// or long sessions that want to leave nothing behind.
func MaxRequests() int {
	if v := os.Getenv("REWYND_MAX_REQUESTS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return DefaultMaxRequests
}

// UIAddr is where the core serves the dashboard: REWYND_UI_ADDR, else DefaultUIAddr. It is UIOff
// when the variable turns the dashboard off; a core that `rewynd run` starts in the background
// inherits the variable. The address is as the user wrote it; ParseUIAddr validates it.
func UIAddr() string {
	if v := os.Getenv("REWYND_UI_ADDR"); v != "" {
		return v
	}
	return DefaultUIAddr
}

// ErrNotLoopback refuses a dashboard address off the loopback interface (NFR-001): the dashboard
// serves recorded headers, bodies and SQL, so it must never be reachable from the network.
var ErrNotLoopback = errors.New("the dashboard only binds a loopback address")

// ParseUIAddr validates a dashboard address of the form host:port. The host must be an IPv4
// address in 127.0.0.0/8, [::1], or localhost, which it maps to 127.0.0.1 so the bind never
// depends on name resolution. Anything else, including an empty host (":4319", which binds every
// interface), 0.0.0.0, ::, another address or any other hostname, is ErrNotLoopback.
func ParseUIAddr(s string) (host string, port int, err error) {
	h, p, err := net.SplitHostPort(s)
	if err != nil {
		// No port, or not host:port at all ("::", "localhost"): a non-loopback host is still
		// refused as such, and a loopback one is only missing its port.
		if _, ok := loopbackHost(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")); !ok {
			return "", 0, ErrNotLoopback
		}
		return "", 0, fmt.Errorf("the dashboard address needs a port, as in %s", DefaultUIAddr)
	}
	host, ok := loopbackHost(h)
	if !ok {
		return "", 0, ErrNotLoopback
	}
	n, err := strconv.ParseUint(p, 10, 16)
	if err != nil {
		return "", 0, fmt.Errorf("invalid dashboard port %q", p)
	}
	return host, int(n), nil
}

// loopbackHost returns the address to bind for a loopback host, and false for any other host.
func loopbackHost(h string) (string, bool) {
	if strings.EqualFold(h, "localhost") {
		return "127.0.0.1", true
	}
	ip, err := netip.ParseAddr(h)
	if err != nil || ip.Zone() != "" {
		return "", false
	}
	if (ip.Is4() && ip.IsLoopback()) || ip == netip.IPv6Loopback() {
		return ip.String(), true
	}
	return "", false
}

func DataDir() string {
	if d := os.Getenv("REWYND_HOME"); d != "" {
		return d
	}
	if d, err := os.UserConfigDir(); err == nil {
		return filepath.Join(d, "rewynd")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".rewynd")
}

// EnsureDataDir creates the data directory private to its user (0700) and returns it. An
// existing directory keeps its mode here; only the daemon tightens it, with TightenPerms.
func EnsureDataDir() (string, error) {
	dir := DataDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func DBPath() string {
	if p := os.Getenv("REWYND_DB"); p != "" {
		return p
	}
	return filepath.Join(DataDir(), dbFile)
}

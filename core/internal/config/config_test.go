package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureDataDirCreatesTheDataDirectory(t *testing.T) {
	home := filepath.Join(t.TempDir(), "nested", "rewynd")
	t.Setenv("REWYND_HOME", home)
	dir, err := EnsureDataDir()
	if err != nil {
		t.Fatal(err)
	}
	if dir != home || dir != DataDir() {
		t.Fatalf("EnsureDataDir() = %q, want the data directory %q", dir, home)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("data directory not created: %v", err)
	}
	if _, err := EnsureDataDir(); err != nil {
		t.Fatalf("second call on an existing directory: %v", err)
	}
}

func TestDBPathDefaultsToTheDataDirectory(t *testing.T) {
	t.Setenv("REWYND_HOME", t.TempDir())
	t.Setenv("REWYND_DB", "")
	if got, want := DBPath(), filepath.Join(DataDir(), "rewynd.sqlite"); got != want {
		t.Fatalf("DBPath() = %q, want %q", got, want)
	}
}

func TestUIAddrComesFromTheEnvironment(t *testing.T) {
	for _, tc := range []struct{ env, want string }{
		{"", DefaultUIAddr},
		{"127.0.0.1:5999", "127.0.0.1:5999"},
		{"off", UIOff},
	} {
		t.Setenv("REWYND_UI_ADDR", tc.env)
		if got := UIAddr(); got != tc.want {
			t.Errorf("REWYND_UI_ADDR=%q: UIAddr() = %q, want %q", tc.env, got, tc.want)
		}
	}
}

// TestParseUIAddr is the loopback table of REQ-001 criterion 5 and NFR-001: only 127.0.0.0/8,
// [::1] and localhost are accepted, and every other host is refused with the one error.
func TestParseUIAddr(t *testing.T) {
	accepted := []struct {
		in   string
		host string
		port int
	}{
		{"127.0.0.1:4319", "127.0.0.1", 4319},
		{"127.0.0.2:5999", "127.0.0.2", 5999},
		{"127.255.255.254:1", "127.255.255.254", 1},
		{"[::1]:4319", "::1", 4319},
		{"localhost:4319", "127.0.0.1", 4319},
		{"LocalHost:4319", "127.0.0.1", 4319},
		{"127.0.0.1:0", "127.0.0.1", 0},
		{"127.0.0.1:65535", "127.0.0.1", 65535},
	}
	for _, tc := range accepted {
		host, port, err := ParseUIAddr(tc.in)
		if err != nil || host != tc.host || port != tc.port {
			t.Errorf("ParseUIAddr(%q) = %q, %d, %v; want %q, %d", tc.in, host, port, err, tc.host, tc.port)
		}
	}
	notLoopback := []string{
		"0.0.0.0:4319",          // every interface
		":4319",                 // an empty host binds every interface too
		"::",                    // every IPv6 interface, with no port
		"[::]:4319",             // every IPv6 interface
		"192.168.1.20:4319",     // a LAN address
		"10.0.0.5:4319",         // another
		"[fe80::1]:4319",        // link-local
		"[::1%lo]:4319",         // a zone makes it another address
		"[::ffff:127.0.0.1]:80", // IPv4-mapped, not [::1]
		"::1:4319",              // unbracketed: the IPv6 address ::1:4319, not [::1] port 4319
		"example.com:4319",      // a hostname
		"localhost.:4319",       // not the literal localhost
		"127.1:4319",            // not a dotted quad
		"0177.0.0.1:4319",       // octal is not accepted
		"",                      // nothing at all
		"0.0.0.0",               // a non-loopback host without a port is still refused as such
	}
	for _, in := range notLoopback {
		if _, _, err := ParseUIAddr(in); !errors.Is(err, ErrNotLoopback) || err.Error() != "the dashboard only binds a loopback address" {
			t.Errorf("ParseUIAddr(%q) = %v, want %q", in, err, ErrNotLoopback)
		}
	}
	badPort := []string{"127.0.0.1", "[::1]", "localhost", "127.0.0.1:", "127.0.0.1:65536", "127.0.0.1:http", "127.0.0.1:-1", "127.0.0.1:+80"}
	for _, in := range badPort {
		if _, _, err := ParseUIAddr(in); err == nil || errors.Is(err, ErrNotLoopback) {
			t.Errorf("ParseUIAddr(%q) = %v, want a port error", in, err)
		}
	}
}

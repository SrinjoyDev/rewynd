package cli

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// openEnv is what the choice of a browser opener depends on. Tests inject it, so every
// platform's choice is proven on any platform (NFR-012).
type openEnv struct {
	goos      string
	getenv    func(string) string
	lookPath  func(string) (string, error)
	osRelease func() string // the Linux kernel release, which names Microsoft under WSL
}

// hostOpenEnv is the openEnv of this machine.
func hostOpenEnv() openEnv {
	return openEnv{
		goos:     runtime.GOOS,
		getenv:   os.Getenv,
		lookPath: exec.LookPath,
		osRelease: func() string {
			b, _ := os.ReadFile("/proc/sys/kernel/osrelease")
			return string(b)
		},
	}
}

// browserCommand returns the program, and its arguments, that opens url in the user's browser
// (Technical Design §5.2, after the GitHub CLI): $BROWSER when it is set, and nothing else then,
// so BROWSER=true or BROWSER=none opens nothing; `open` on macOS; rundll32's FileProtocolHandler
// on Windows; under WSL, wslview, else Windows' rundll32.exe through WSL interop; xdg-open on any
// other system. The URL is always an argument of its own and no shell ever runs (threat T13).
func (e openEnv) browserCommand(url string) (string, []string, error) {
	if b := strings.TrimSpace(e.getenv("BROWSER")); b != "" {
		return e.fromBrowserEnv(b, url)
	}
	var cands [][]string
	switch {
	case e.goos == "darwin":
		cands = [][]string{{"open", url}}
	case e.goos == "windows":
		cands = [][]string{{"rundll32", "url.dll,FileProtocolHandler", url}}
	case e.goos == "linux" && e.isWSL():
		cands = [][]string{{"wslview", url}, {"rundll32.exe", "url.dll,FileProtocolHandler", url}}
	default:
		cands = [][]string{{"xdg-open", url}}
	}
	var names []string
	for _, c := range cands {
		if path, err := e.lookPath(c[0]); err == nil {
			return path, c[1:], nil
		}
		names = append(names, c[0])
	}
	return "", nil, fmt.Errorf("no browser opener found (%s)", strings.Join(names, ", "))
}

// fromBrowserEnv is the command $BROWSER names. A value that is itself a program's path, such as
// a Windows browser under /mnt/c/Program Files in WSL, is run whole. Otherwise the value is split
// on spaces into a program and its arguments, with the URL in place of %s, or after the last
// argument when there is no %s.
func (e openEnv) fromBrowserEnv(b, url string) (string, []string, error) {
	if path, err := e.lookPath(b); err == nil {
		return path, []string{url}, nil
	}
	f := strings.Fields(b)
	path, err := e.lookPath(f[0])
	if err != nil {
		return "", nil, fmt.Errorf("BROWSER=%s: %w", b, err)
	}
	args, placed := make([]string, 0, len(f)), false
	for _, a := range f[1:] {
		if strings.Contains(a, "%s") {
			a, placed = strings.ReplaceAll(a, "%s", url), true
		}
		args = append(args, a)
	}
	if !placed {
		args = append(args, url)
	}
	return path, args, nil
}

// isWSL reports whether this Linux runs under the Windows Subsystem for Linux, which sets
// WSL_DISTRO_NAME and names Microsoft in its kernel release ("4.4.0-…-Microsoft" on WSL 1,
// "…-microsoft-standard-WSL2" on WSL 2).
func (e openEnv) isWSL() bool {
	return e.getenv("WSL_DISTRO_NAME") != "" || strings.Contains(strings.ToLower(e.osRelease()), "microsoft")
}

// openURL starts the user's browser on url and returns without waiting for it, because some
// xdg-open handlers block until the browser exits. The opener runs detached, as the core does,
// so closing the terminal does not close the browser it started, and its output is discarded.
func openURL(e openEnv, url string) error {
	path, args, err := e.browserCommand(url)
	if err != nil {
		return err
	}
	c := exec.Command(path, args...)
	detachSysProcAttr(c)
	if err := c.Start(); err != nil {
		return err
	}
	_ = c.Process.Release() // never waited on; the browser is already starting
	return nil
}

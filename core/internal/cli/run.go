package cli

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/uiprobe"
)

func runCmd() *cobra.Command {
	return &cobra.Command{
		Use:                "run <command> [args...]",
		Short:              "Run your dev command with rewynd recording enabled (auto-starts the core)",
		Args:               cobra.MinimumNArgs(1),
		DisableFlagParsing: true,
		RunE: func(_ *cobra.Command, args []string) error {
			if len(args) > 0 && args[0] == "--" {
				args = args[1:]
			}
			if len(args) == 0 {
				return fmt.Errorf("usage: rewynd run <command> [args...]")
			}
			began := time.Now()
			started, err := ensureDaemon()
			if err != nil {
				return err
			}
			if started {
				announceDashboard(began.Add(probeWait))
			}

			child := exec.Command(args[0], args[1:]...)
			child.Env = childEnv()
			child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
			if err := child.Start(); err != nil {
				return err
			}

			stop := relaySignals(child.Process) // run_unix.go, run_windows.go
			err = child.Wait()
			stop()
			if exit, ok := err.(*exec.ExitError); ok {
				os.Exit(exit.ExitCode())
			}
			return err
		},
	}
}

// announceDashboard says on stderr where the dashboard of the core this run has just started is,
// once it answers, waiting no longer than deadline, the end of the core's 3 s readiness wait.
// When it does not answer it says nothing, and it never opens a browser (REQ-003 criterion 1,
// TD-02): a run that found the core running stays quiet.
func announceDashboard(deadline time.Time) {
	addr := uiprobe.Addr()
	if addr == "" {
		return
	}
	if u := waitForDashboard(addr, deadline); u != "" {
		fmt.Fprintf(os.Stderr, "rewynd: recording — dashboard at %s\n", u)
	}
}

// childEnv is the environment the recorded command runs in. It points any OpenTelemetry SDK or
// agent at the local rewynd core via the standard OTLP env vars — so a Java agent, a .NET or
// Ruby auto-instrumentation, a Rust service, anything OTel, exports to rewynd with no shim — and
// additionally injects the Node auto-instrumentation shim when it's installed. User-set values
// are never overridden.
func childEnv() []string {
	env := os.Environ()
	set := func(k, v string) {
		if os.Getenv(k) == "" {
			env = append(env, k+"="+v)
		}
	}
	set("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+config.DefaultOTLPAddr) // 127.0.0.1:4318
	set("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	set("OTEL_TRACES_EXPORTER", "otlp")
	set("OTEL_LOGS_EXPORTER", "otlp")
	set("OTEL_METRICS_EXPORTER", "none") // rewynd records traces + logs, not metrics
	// Export batches every 200 ms instead of the SDKs' 5 s, so a request reaches the core within
	// a second of its response (D-104). Batching stays; only the wait shortens.
	set("OTEL_BSP_SCHEDULE_DELAY", "200")
	set("OTEL_BLRP_SCHEDULE_DELAY", "200")
	// .NET automatic instrumentation's development switches (REQ-153); other runtimes ignore them.
	// Log bodies carry the formatted message ("Listing 3 users"), not the template. Releases before
	// 1.13.0 also need the two statement switches to record SQL text; later ones always record it
	// and ignore them.
	set("OTEL_DOTNET_AUTO_LOGS_INCLUDE_FORMATTED_MESSAGE", "true")
	set("OTEL_DOTNET_AUTO_SQLCLIENT_SET_DBSTATEMENT_FOR_TEXT", "true")
	set("OTEL_DOTNET_AUTO_ENTITYFRAMEWORKCORE_SET_DBSTATEMENT_FOR_TEXT", "true")

	if register := findShimRegister(); register != "" {
		env = append(env, "NODE_OPTIONS="+appendImport(os.Getenv("NODE_OPTIONS"), register))
	}
	return env
}

// findShimRegister walks up from the cwd looking for the installed @rewynd/shim entrypoint; it
// returns "" (not an error) when absent, since non-Node commands don't need it.
func findShimRegister() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		for _, rel := range []string{"src/register.mjs", "dist/register.mjs"} {
			cand := filepath.Join(dir, "node_modules", "@rewynd", "shim", rel)
			if _, err := os.Stat(cand); err == nil {
				return cand
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// ensureDaemon starts the core in the background if it isn't already listening, and reports
// whether it started one. The core it starts inherits this environment, REWYND_UI_ADDR included,
// and writes its stdout and stderr to <DataDir>/core.log, so its startup, refusal and bind
// messages are kept (TD-17).
func ensureDaemon() (started bool, err error) {
	if dialOK(config.DefaultOTLPAddr) {
		return false, nil
	}
	self, err := os.Executable()
	if err != nil {
		return false, err
	}
	logPath, logFile, err := openCoreLog()
	if err != nil {
		return false, err
	}
	c := exec.Command(self, "serve")
	c.Stdout, c.Stderr = logFile, logFile
	detachSysProcAttr(c) // platform-specific: own session/process group so the core outlives us
	err = c.Start()
	logFile.Close() // the core holds its own copy
	if err != nil {
		return false, fmt.Errorf("start core: %w", err)
	}
	for i := 0; i < 30; i++ {
		if dialOK(config.DefaultOTLPAddr) {
			return true, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return true, fmt.Errorf("rewynd core did not become ready (its log: %s)", logPath)
}

// coreLogName is the file in the data directory a core ensureDaemon starts writes to.
const coreLogName = "core.log"

// maxCoreLog is the size above which an auto-started core's log is truncated when the next
// one starts.
const maxCoreLog = 1 << 20

// openCoreLog opens <DataDir>/core.log for a core about to start, private to its user (0600) and
// appended to, unless it has grown past maxCoreLog, when it starts over.
func openCoreLog() (string, *os.File, error) {
	dir, err := config.EnsureDataDir()
	if err != nil {
		return "", nil, err
	}
	path := filepath.Join(dir, coreLogName)
	flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND
	if fi, err := os.Stat(path); err == nil && fi.Size() > maxCoreLog {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o600)
	return path, f, err
}

// appendImport adds the shim's --import to the user's NODE_OPTIONS, after a single space.
func appendImport(existing, registerPath string) string {
	imp := "--import " + fileURL(registerPath)
	if existing == "" {
		return imp
	}
	return existing + " " + imp
}

// fileURL is the file: URL of an absolute path, built as Node's url.pathToFileURL builds it:
// forward slashes, a "/" before a Windows drive letter, a UNC server as the host, and anything a
// URL path cannot hold percent-encoded. --import takes a URL, not a path, and Node splits
// NODE_OPTIONS on spaces, so the URL must hold none. Windows paths are told apart by their form,
// not by GOOS (an absolute path elsewhere starts with "/"), so one test covers both everywhere.
func fileURL(path string) string {
	u := url.URL{Scheme: "file", Path: path}
	switch {
	case len(path) >= 3 && isASCIILetter(path[0]) && path[1] == ':' && (path[2] == '\\' || path[2] == '/'):
		u.Path = "/" + strings.ReplaceAll(path, `\`, "/") // C:\dir -> file:///C:/dir
	case strings.HasPrefix(path, `\\`):
		host, rest, _ := strings.Cut(strings.ReplaceAll(path[2:], `\`, "/"), "/") // \\host\share -> file://host/share
		u.Host, u.Path = host, "/"+rest
	}
	return u.String()
}

func isASCIILetter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

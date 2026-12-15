package cli

import (
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/uiprobe"
)

// uiCmd is `rewynd ui` (REQ-002, Technical Design §5.2): it makes sure the core is running,
// starting it detached as `rewynd run` does, waits for its dashboard, prints the dashboard's URL
// and opens it in the browser. It never holds the terminal (D-04).
func uiCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ui",
		Short: "Open the dashboard in your browser (auto-starts the core)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			noOpen, _ := cmd.Flags().GetBool("no-open")
			path, _ := cmd.Flags().GetString("path")
			return openDashboard(cmd.OutOrStdout(), hostOpenEnv(), path, noOpen)
		},
	}
	cmd.Flags().Bool("no-open", false, "print the dashboard URL without opening a browser")
	cmd.Flags().String("path", "", "open this dashboard page: /requests/<id> or /load, optionally with ?<query>")
	return cmd
}

// dashboardPage is what `rewynd ui --path` may open: the list, a request's detail or the load
// view, with an optional query of URL-safe characters. Anything else, a shell metacharacter
// included, is refused before anything runs (threat T13).
var dashboardPage = regexp.MustCompile(`^/(requests/[0-9a-f]{4,32}|load)?(\?[A-Za-z0-9=&%._,-]*)?$`)

// The dashboard's meta is asked for every probeInterval, each attempt given uiprobe.Timeout,
// until probeWait has passed (Technical Design §5.2 step 2).
const (
	probeWait     = 3 * time.Second
	probeInterval = 100 * time.Millisecond
)

// openDashboard is `rewynd ui [--path path] [--no-open]`, writing what it prints to out.
func openDashboard(out io.Writer, env openEnv, path string, noOpen bool) error {
	if path != "" && !dashboardPage.MatchString(path) {
		return fmt.Errorf("--path %q is not a dashboard page: use /requests/<id> or /load, optionally followed by ?<query>", path)
	}
	// The dashboard is where the core serves it: REWYND_UI_ADDR, which a core started here
	// inherits, else the default. off means no core serves one.
	addr := ""
	_, port, _ := net.SplitHostPort(config.DefaultUIAddr)
	if raw := config.UIAddr(); raw != config.UIOff {
		host, p, err := config.ParseUIAddr(raw)
		if err != nil {
			return fmt.Errorf("REWYND_UI_ADDR %q: %w", raw, err)
		}
		addr, port = net.JoinHostPort(host, strconv.Itoa(p)), strconv.Itoa(p)
	}
	if _, err := ensureDaemon(); err != nil {
		return err
	}
	base := ""
	if addr != "" {
		base = waitForDashboard(addr, time.Now().Add(probeWait))
	}
	if base == "" {
		// The core answers OTLP but no dashboard answers: a core older than the dashboard, a
		// dashboard port another program holds, or REWYND_UI_ADDR=off (REQ-002 criterion 5).
		return fmt.Errorf("a rewynd core is running without the dashboard (older version or port %s busy). Stop it and run `rewynd ui` again.", port)
	}
	u := base
	if path != "" {
		u = strings.TrimSuffix(base, "/") + path
	}
	fmt.Fprintf(out, "rewynd dashboard: %s\n", u)
	if noOpen {
		return nil
	}
	if err := openURL(env, u); err != nil {
		// No browser here (headless, SSH, WSL without an opener): the URL is printed, and that
		// is enough to go on (REQ-002 criterion 4).
		fmt.Fprintln(out, "open this URL in your browser")
	}
	return nil
}

// waitForDashboard asks the dashboard at addr for its meta until it answers, and returns the
// dashboard URL it reports, or "" when it has not answered by deadline. It asks at least once.
func waitForDashboard(addr string, deadline time.Time) string {
	client := uiprobe.Client()
	for ; ; time.Sleep(probeInterval) {
		if u := uiprobe.Meta(client, addr); u != "" {
			return u
		}
		if time.Now().Add(probeInterval).After(deadline) {
			return ""
		}
	}
}

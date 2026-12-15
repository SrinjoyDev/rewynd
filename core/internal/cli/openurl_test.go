package cli

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// TestBrowserCommand is AC-3: each platform's opener is chosen as Technical Design §5.2 says,
// $BROWSER wins wherever it is set, and the URL is always one argument of its own. GOOS, the
// environment, the programs on PATH and the kernel release are injected, so every platform's
// choice runs on any platform.
func TestBrowserCommand(t *testing.T) {
	const url = "http://127.0.0.1:4319/requests/6928a80f?q=a%20b&x=1"
	const (
		linuxRelease = "6.8.0-45-generic"
		wsl1Release  = "4.4.0-19041-Microsoft"
		wsl2Release  = "6.6.114.1-microsoft-standard-WSL2"
		firefoxWin   = "/mnt/c/Program Files/Mozilla Firefox/firefox.exe"
	)
	wsl := map[string]string{"WSL_DISTRO_NAME": "Ubuntu"}
	for _, tc := range []struct {
		name      string
		goos      string
		env       map[string]string
		onPath    []string // the programs PATH holds
		osRelease string
		want      []string // the program as PATH resolves it, then its arguments
		err       string
	}{
		{name: "macOS: open", goos: "darwin", onPath: []string{"open", "xdg-open"},
			want: []string{"/usr/bin/open", url}},
		{name: "Windows: rundll32's URL handler", goos: "windows", onPath: []string{"rundll32", "xdg-open"},
			want: []string{"/usr/bin/rundll32", "url.dll,FileProtocolHandler", url}},
		{name: "WSL 2: wslview first", goos: "linux", env: wsl, osRelease: wsl2Release,
			onPath: []string{"wslview", "rundll32.exe", "xdg-open"}, want: []string{"/usr/bin/wslview", url}},
		{name: "WSL without wslview: Windows' rundll32.exe through interop", goos: "linux", env: wsl, osRelease: wsl2Release,
			onPath: []string{"rundll32.exe", "xdg-open"}, want: []string{"/usr/bin/rundll32.exe", "url.dll,FileProtocolHandler", url}},
		{name: "WSL 2 told by its kernel release when WSL_DISTRO_NAME is gone", goos: "linux", osRelease: wsl2Release,
			onPath: []string{"rundll32.exe", "xdg-open"}, want: []string{"/usr/bin/rundll32.exe", "url.dll,FileProtocolHandler", url}},
		{name: "WSL 1 told by its kernel release", goos: "linux", osRelease: wsl1Release,
			onPath: []string{"wslview", "xdg-open"}, want: []string{"/usr/bin/wslview", url}},
		{name: "WSL without wslview or rundll32.exe: none", goos: "linux", env: wsl, osRelease: wsl2Release,
			onPath: []string{"xdg-open"}, err: "no browser opener found (wslview, rundll32.exe)"},
		{name: "Linux: xdg-open", goos: "linux", osRelease: linuxRelease, onPath: []string{"xdg-open", "wslview"},
			want: []string{"/usr/bin/xdg-open", url}},
		{name: "headless Linux without xdg-open: none", goos: "linux", osRelease: linuxRelease,
			err: "no browser opener found (xdg-open)"},
		{name: "another Unix: xdg-open", goos: "freebsd", onPath: []string{"xdg-open"},
			want: []string{"/usr/bin/xdg-open", url}},
		{name: "macOS without open: none", goos: "darwin", err: "no browser opener found (open)"},
		{name: "Windows without rundll32: none", goos: "windows", err: "no browser opener found (rundll32)"},

		{name: "$BROWSER on macOS", goos: "darwin", env: map[string]string{"BROWSER": "firefox"},
			onPath: []string{"open", "firefox"}, want: []string{"/usr/bin/firefox", url}},
		{name: "$BROWSER on Windows", goos: "windows", env: map[string]string{"BROWSER": "chrome"},
			onPath: []string{"rundll32", "chrome"}, want: []string{"/usr/bin/chrome", url}},
		{name: "$BROWSER under WSL", goos: "linux", env: map[string]string{"WSL_DISTRO_NAME": "Ubuntu", "BROWSER": "w3m"},
			osRelease: wsl2Release, onPath: []string{"wslview", "w3m"}, want: []string{"/usr/bin/w3m", url}},
		{name: "$BROWSER on Linux", goos: "linux", env: map[string]string{"BROWSER": "firefox"}, osRelease: linuxRelease,
			onPath: []string{"xdg-open", "firefox"}, want: []string{"/usr/bin/firefox", url}},
		{name: "$BROWSER with arguments: the URL comes last", goos: "linux", env: map[string]string{"BROWSER": "firefox --new-window"},
			onPath: []string{"firefox"}, want: []string{"/usr/bin/firefox", "--new-window", url}},
		{name: "$BROWSER with %s: the URL takes its place", goos: "linux", env: map[string]string{"BROWSER": "chromium --app=%s --incognito"},
			onPath: []string{"chromium"}, want: []string{"/usr/bin/chromium", "--app=" + url, "--incognito"}},
		{name: "$BROWSER that is a program's path with spaces", goos: "linux", env: map[string]string{"WSL_DISTRO_NAME": "Ubuntu", "BROWSER": firefoxWin},
			osRelease: wsl2Release, onPath: []string{firefoxWin, "wslview"}, want: []string{firefoxWin, url}},
		{name: "$BROWSER that is not installed: nothing else is tried", goos: "linux", env: map[string]string{"BROWSER": "nosuchbrowser"},
			osRelease: linuxRelease, onPath: []string{"xdg-open"}, err: `BROWSER=nosuchbrowser: exec: "nosuchbrowser": executable file not found in $PATH`},
		{name: "$BROWSER of blanks is not set", goos: "linux", env: map[string]string{"BROWSER": "  "}, osRelease: linuxRelease,
			onPath: []string{"xdg-open"}, want: []string{"/usr/bin/xdg-open", url}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := openEnv{
				goos:   tc.goos,
				getenv: func(k string) string { return tc.env[k] },
				lookPath: func(name string) (string, error) {
					if !slices.Contains(tc.onPath, name) {
						return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
					}
					if strings.Contains(name, "/") {
						return name, nil
					}
					return "/usr/bin/" + name, nil
				},
				osRelease: func() string { return tc.osRelease },
			}
			path, args, err := e.browserCommand(url)
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("browserCommand = %q %q, %v; want the error %q", path, args, err, tc.err)
				}
				return
			}
			if got := append([]string{path}, args...); err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("browserCommand = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

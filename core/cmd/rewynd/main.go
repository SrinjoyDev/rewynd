// Command rewynd is the single static binary: the brain (OTLP receiver, correlation, store,
// detections) plus the TUI, CLI, and MCP frontends.
package main

import (
	"fmt"
	"os"
	"regexp"
	"runtime/debug"
	"strings"

	"github.com/SrinjoyDev/rewynd/core/internal/cli"
)

// devVersion is what a build of no release reports.
const devVersion = "0.0.0-dev"

// version is overridden at release time via -ldflags "-X main.version=X.Y.Z" (.goreleaser.yaml).
var version = devVersion

// releaseVersion matches a version a release tag names: vMAJOR.MINOR.PATCH with an optional
// pre-release, and no build metadata, so a "+dirty" build of a modified checkout is not one.
var releaseVersion = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// pseudoVersion matches the version the go command makes up for a commit no tag names, such as
// v0.2.3-0.20261028101500-abcdef123456 (pseudoVersionRE in golang.org/x/mod/module).
var pseudoVersion = regexp.MustCompile(`^v[0-9]+\.(0\.0-|\d+\.\d+-([^+]*\.)?0\.)\d{14}-[A-Za-z0-9]+(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

func main() {
	if err := cli.Execute(resolveVersion(version, debug.ReadBuildInfo)); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// resolveVersion is the version the binary reports: the release stamp when it has one; otherwise
// the main module's version from the build information when that names a release, as it does for
// `go install github.com/SrinjoyDev/rewynd/core/cmd/rewynd@vX.Y.Z` through the core/vX.Y.Z tag;
// otherwise devVersion.
func resolveVersion(stamped string, buildInfo func() (*debug.BuildInfo, bool)) string {
	if stamped != devVersion {
		return stamped
	}
	if info, ok := buildInfo(); ok {
		if v := info.Main.Version; releaseVersion.MatchString(v) && !pseudoVersion.MatchString(v) {
			return strings.TrimPrefix(v, "v")
		}
	}
	return devVersion
}

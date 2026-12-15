package main

import (
	"runtime/debug"
	"testing"
)

// built returns build information whose main module carries the given version, as the go command
// records it: the tag's version for `go install …/core/cmd/rewynd@vX.Y.Z`, "(devel)" or a
// pseudo-version for a build from a checkout.
func built(moduleVersion string) func() (*debug.BuildInfo, bool) {
	return func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{
			Path: "github.com/SrinjoyDev/rewynd/core/cmd/rewynd",
			Main: debug.Module{Path: "github.com/SrinjoyDev/rewynd/core", Version: moduleVersion},
		}, true
	}
}

func TestReleaseStampWinsOverBuildInfo(t *testing.T) {
	// goreleaser's -ldflags "-X main.version=9.9.9" is the release build's version.
	if got := resolveVersion("9.9.9", built("v1.0.0")); got != "9.9.9" {
		t.Fatalf("resolveVersion(stamp 9.9.9) = %q, want 9.9.9", got)
	}
}

func TestUnstampedBuildReportsItsModuleReleaseVersion(t *testing.T) {
	for _, tc := range []struct{ module, want string }{
		{"v9.9.9", "9.9.9"},
		{"v0.2.2", "0.2.2"},
		{"v10.20.30", "10.20.30"},
		// A pre-release tag is published by the release workflow too (prerelease: auto).
		{"v1.4.0-rc.1", "1.4.0-rc.1"},
	} {
		if got := resolveVersion(devVersion, built(tc.module)); got != tc.want {
			t.Errorf("module version %q: reported %q, want %q", tc.module, got, tc.want)
		}
	}
}

func TestUnstampedBuildOfNoReleaseReportsTheDevVersion(t *testing.T) {
	for _, tc := range []struct{ module, why string }{
		{"(devel)", "go build or go run in a checkout, before Go 1.24 or without VCS information"},
		{"", "no module version recorded"},
		{"v0.0.0-20261028101500-abcdef123456", "go install …@<commit> with no tag before it"},
		{"v0.2.3-0.20261028101500-abcdef123456", "a commit after v0.2.2"},
		{"v1.4.0-rc.1.0.20261028101500-abcdef123456", "a commit after the v1.4.0-rc.1 pre-release"},
		{"v0.2.2+dirty", "a Go 1.24+ build of a modified checkout at the tag"},
		{"v0.2.3-0.20261028101500-abcdef123456+dirty", "a modified checkout after the tag"},
		{"0.2.2", "not a module version: no leading v"},
		{"v1.2", "not a full version"},
		{"v01.2.3", "a leading zero"},
	} {
		if got := resolveVersion(devVersion, built(tc.module)); got != devVersion {
			t.Errorf("module version %q (%s): reported %q, want %q", tc.module, tc.why, got, devVersion)
		}
	}
}

func TestBuildWithoutBuildInfoReportsTheDevVersion(t *testing.T) {
	none := func() (*debug.BuildInfo, bool) { return nil, false }
	if got := resolveVersion(devVersion, none); got != devVersion {
		t.Fatalf("resolveVersion with no build information = %q, want %q", got, devVersion)
	}
}

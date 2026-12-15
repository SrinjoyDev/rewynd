#!/bin/bash
# Measure the dashboard's gzipped first load and the linux/amd64 rewynd binary as RELEASING.md's
# release checks 1 and 2 do, without a tag (release check, REWYND-059 AC-5).
#
#   bash scripts/release-check/sizes.sh <empty work dir>
#
# 1. In a clone of HEAD: `pnpm --filter @rewynd/dashboard build`, whose first-load figure must stay
#    within its 350 KB budget (the team's font-budget decision: Plex Sans goes only above it), and
#    core/internal/ui/static must not differ from the committed files.
# 2. In the same clone: `goreleaser release --snapshot --clean` (nothing is published), then the
#    size of the linux/amd64 binary that dist/artifacts.json names, at most 22,992,760 bytes, and
#    the Go it was built with.
# Needs Node 22 and pnpm (`pnpm install` done here, so the store holds every package), goreleaser
# (on PATH or in $GOPATH/bin), Go and jq. Prints the transcript and TAP; exit code 0 when every
# check passes.
set -uo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
work="${1:?usage: sizes.sh <empty work dir>}"
mkdir -p "$work" && work="$(cd "$work" && pwd)"
[ -z "$(ls -A "$work")" ] || { echo "Bail out! $work is not empty"; exit 2; }
max_bytes=22992760 budget=350000
goreleaser="$(command -v goreleaser || echo "$(go env GOPATH)/bin/goreleaser")"

n=0 failed=0
tap() { # tap <ok?> <description>
  n=$((n + 1))
  if [ "$1" = 0 ]; then echo "ok $n - $2"; else echo "not ok $n - $2"; failed=$((failed + 1)); fi
}

echo "TAP version 13"
head="$(git -C "$root" rev-parse HEAD)"
echo "# head $head; node $(node --version); pnpm $(pnpm --version 2>/dev/null | tail -1); $($goreleaser --version 2>&1 | grep -m1 GitVersion)"
git clone --quiet --shared --no-checkout "$root" "$work/rewynd" && git -C "$work/rewynd" checkout --quiet "$head"
cd "$work/rewynd" || exit 2

echo "# \$ pnpm install --frozen-lockfile --offline"
pnpm install --frozen-lockfile --offline >"$work/pnpm-install.log" 2>&1
tap $? "pnpm install --frozen-lockfile --offline exits 0"
echo "# \$ pnpm --filter @rewynd/dashboard build"
pnpm --filter @rewynd/dashboard build 2>&1 | tee "$work/dashboard-build.log" | grep -v '^\[WARN\]' | sed 's/^/#   /'
rc=${PIPESTATUS[0]}
load="$(grep -o 'first load, gzip (HTML + JS + CSS + fonts): [0-9]* bytes' "$work/dashboard-build.log" | grep -o '[0-9]* bytes' | cut -d' ' -f1)"
tap "$([ "$rc" = 0 ] && [ -n "$load" ] && [ "$load" -le "$budget" ] && echo 0 || echo 1)" \
  "the dashboard build's gzipped first load is ${load:-?} bytes, within its $budget-byte budget"
drift="$(git status --porcelain -- core/internal/ui/static)"
echo "# \$ git status --porcelain -- core/internal/ui/static: ${drift:-(nothing)}"
tap "$([ -z "$drift" ] && echo 0 || echo 1)" "the build's core/internal/ui/static is the committed one (release check 1)"

echo "# \$ goreleaser release --snapshot --clean"
"$goreleaser" release --snapshot --clean >"$work/goreleaser.log" 2>&1
rc=$?
tail -5 "$work/goreleaser.log" | sed 's/^/#   /'
tap "$rc" "goreleaser release --snapshot --clean exits 0"
bin="$(jq -r '.[] | select(.type == "Binary" and .goos == "linux" and .goarch == "amd64") | .path' dist/artifacts.json)"
size="$(stat -c '%s' "$bin")"
echo "# \$ jq ... dist/artifacts.json | xargs stat -c '%s bytes %n': $size bytes $bin"
echo "# binaries: $(jq -r '[.[] | select(.type == "Binary") | "\(.goos)/\(.goarch)"] | join(" ")' dist/artifacts.json)"
go version -m "$bin" | sed -n '1p;/-ldflags/p;/CGO_ENABLED/p' | sed 's/^/#   /'
tap "$([ -n "$size" ] && [ "$size" -le "$max_bytes" ] && echo 0 || echo 1)" \
  "the linux/amd64 rewynd binary is $size bytes, at most $max_bytes (release check 2)"

echo "1..$n"
[ "$failed" -eq 0 ]

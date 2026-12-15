#!/bin/sh
# Build and vet the core and the Go SDK for Windows and macOS on amd64 and arm64, without running
# anything (release check, REWYND-056 AC-5). Tests run on Linux only, per Srinjoy's decision of
# 28 Oct 2026; this proves the other platforms compile and vet clean, test files included.
#
#   sh scripts/release-check/cross-build.sh
#
# Prints TAP, one line per command; exit code 0 when every build and vet passes.
cd "$(dirname "$0")/../.." || exit 2
echo "TAP version 13"
echo "# $(go -C core version)"
n=0
failed=0
for goos in windows darwin; do
  for goarch in amd64 arm64; do
    for module in core sdk/go; do
      for verb in build vet; do
        n=$((n + 1))
        if out=$(GOOS=$goos GOARCH=$goarch CGO_ENABLED=0 go -C "$module" "$verb" ./... 2>&1); then
          echo "ok $n - GOOS=$goos GOARCH=$goarch CGO_ENABLED=0 go -C $module $verb ./..."
        else
          failed=$((failed + 1))
          echo "not ok $n - GOOS=$goos GOARCH=$goarch CGO_ENABLED=0 go -C $module $verb ./..."
          printf '%s\n' "$out" | sed 's/^/  # /'
        fi
      done
    done
  done
done
echo "1..$n"
[ "$failed" -eq 0 ]

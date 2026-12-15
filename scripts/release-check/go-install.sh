#!/bin/bash
# `go install` the core from this checkout with no Node anywhere, start it, and check that it serves
# the dashboard's committed assets byte for byte (release check, REWYND-059 AC-4). CI's go-install
# job does the same on a hosted runner; this adds the byte comparison of every served file.
#
#   bash scripts/release-check/go-install.sh <empty work dir>
#
# GOPATH, GOMODCACHE, GOCACHE and REWYND_HOME are fresh folders under <work dir>, so every module
# is downloaded and every package compiled again. Go runs with a PATH that holds core/go.mod's Go
# (its toolchain line, already installed) and git, which Go stamps the build with, and nothing else:
# no node, no pnpm. GOTOOLCHAIN=local keeps Go from downloading another toolchain. Needs network
# access to the Go module proxy, and nothing answering on 127.0.0.1:4317, 4318 or 4319. Prints the
# transcript and TAP; exit code 0 when every check passes.
set -uo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
work="${1:?usage: go-install.sh <empty work dir>}"
mkdir -p "$work" && work="$(cd "$work" && pwd)"
[ -z "$(ls -A "$work")" ] || { echo "Bail out! $work is not empty"; exit 2; }
goroot="$(go -C "$root/core" env GOROOT)"
static="$root/core/internal/ui/static"

export GOPATH="$work/gopath" GOMODCACHE="$work/gomodcache" GOCACHE="$work/gocache" REWYND_HOME="$work/home"
export GOTOOLCHAIN=local GOFLAGS=-modcacherw
mkdir -p "$GOPATH" "$GOMODCACHE" "$GOCACHE" "$REWYND_HOME" "$work/tools" "$work/served/assets"
ln -s "$(command -v git)" "$work/tools/git"
gopath_env="$goroot/bin:$work/tools" # the PATH every go command below runs with
unset NODE_OPTIONS npm_config_cache npm_config_store_dir

n=0 failed=0
tap() { # tap <ok?> <description>
  n=$((n + 1))
  if [ "$1" = 0 ]; then echo "ok $n - $2"; else echo "not ok $n - $2"; failed=$((failed + 1)); fi
}

echo "TAP version 13"
echo "# go runs with PATH=$gopath_env ($work/tools holds: $(ls "$work/tools"))"
echo "# PATH=\$gopath_env command -v node pnpm npm npx:"
PATH="$gopath_env" command -v node pnpm npm npx; found=$?
tap "$([ "$found" -ne 0 ] && echo 0 || echo 1)" "no node, pnpm, npm or npx is on the PATH go runs with"
echo "# $(PATH="$gopath_env" go version)"
PATH="$gopath_env" go env GOPATH GOMODCACHE GOCACHE GOTOOLCHAIN GOPROXY | sed 's/^/# go env: /'
echo "# GOMODCACHE holds $(ls -A "$GOMODCACHE" | wc -l) entries and GOCACHE $(ls -A "$GOCACHE" | wc -l) before the install"
echo "# head $(git -C "$root" rev-parse HEAD)"

echo "# \$ (cd core && go install ./cmd/rewynd)"
start=$(date +%s)
(cd "$root/core" && PATH="$gopath_env" go install ./cmd/rewynd) 2>&1 | sed 's/^/#   /'
rc=${PIPESTATUS[0]}
tap "$rc" "go install ./cmd/rewynd from core/ exits 0 ($(($(date +%s) - start)) s, $(find "$GOMODCACHE/cache/download" -name '*.zip' | wc -l) module zips downloaded)"
bin="$GOPATH/bin/rewynd"
[ -x "$bin" ] || { echo "Bail out! $bin was not built"; echo "1..$n"; exit 1; }
echo "# $(ls -l "$bin")"
echo "# \$ rewynd version: $("$bin" version)"
PATH="$gopath_env" go version -m "$bin" | sed -n '1,3p;/vcs.revision/p;/vcs.modified/p' | sed 's/^/#   /'

echo "# \$ rewynd serve &"
"$bin" serve >"$work/serve.log" 2>&1 &
core=$!
trap 'kill "$core" 2>/dev/null; wait "$core" 2>/dev/null' EXIT
for _ in $(seq 50); do
  curl -fsS -o "$work/served/index.html" http://127.0.0.1:4319/ 2>/dev/null && break
  sleep 0.2
done
code="$(curl -sS -o "$work/served/index.html" -w '%{http_code}' http://127.0.0.1:4319/)"
echo "# GET http://127.0.0.1:4319/ -> $code, $(wc -c <"$work/served/index.html") bytes"
tap "$([ "$code" = 200 ] && echo 0 || echo 1)" "the installed rewynd serves the dashboard page: GET / answers 200"
cmp -s "$work/served/index.html" "$static/index.html"
tap $? "GET / is byte-identical to core/internal/ui/static/index.html ($(sha256sum <"$static/index.html" | cut -c1-16)…)"

named="$(grep -o '/assets/[A-Za-z0-9._-]*' "$work/served/index.html" | sort -u)"
echo "# the page names: $(echo $named)"
for path in $named $(ls "$static/assets" | sed 's|^|/assets/|' | grep -vxF "$named"); do
  file="${path#/assets/}"
  code="$(curl -sS -o "$work/served/assets/$file" -w '%{http_code}' "http://127.0.0.1:4319$path")"
  served="$(sha256sum <"$work/served/assets/$file" | cut -d' ' -f1)"
  want="$(sha256sum <"$static/assets/$file" | cut -d' ' -f1)"
  echo "# GET $path -> $code, $(wc -c <"$work/served/assets/$file") bytes, sha256 $served; static/assets/$file sha256 $want"
  [ "$code" = 200 ] && cmp -s "$work/served/assets/$file" "$static/assets/$file"
  tap $? "GET $path answers 200 and is byte-identical to core/internal/ui/static/assets/$file"
done

echo "1..$n"
[ "$failed" -eq 0 ]

#!/usr/bin/env bash
# Builds mangest with its web page in it: bin/mangest.
#
# Needs bun (https://bun.sh) and Go. Without this script, go build gives a
# mangest whose / only says how to build the page.
set -euo pipefail
cd "$(dirname "$0")/.."

step() { printf '\n== %s\n' "$1"; }

if ! command -v bun >/dev/null 2>&1; then
  echo "FAIL: bun is not installed. Install bun 1.4.5 or later from https://bun.sh, then run this again." >&2
  exit 1
fi

# web/bun.lock is in bun 1.4's format, and an older bun stops with only
# "Unknown lockfile version". The page is built and tested with bun 1.4.5.
bun_version=$(bun --version)
if [[ ! $bun_version =~ ^([0-9]+)\.([0-9]+)\. ]] ||
  ((BASH_REMATCH[1] < 1 || (BASH_REMATCH[1] == 1 && BASH_REMATCH[2] < 4))); then
  echo "FAIL: $(command -v bun) is bun $bun_version, and the page needs bun 1.4 or later (it is built with 1.4.5). Run bun upgrade, or put a newer bun first in PATH, then run this again." >&2
  exit 1
fi

step "web page: install packages"
(cd web && bun install --frozen-lockfile)

step "web page: build"
(cd web && bun run build)

# go:embed reads only files in its package's own folder, so the built page
# is copied beside internal/web. The copy is ignored by git.
step "embed the page"
rm -rf internal/web/dist
cp -R web/dist internal/web/dist

# The version is in one place, the file VERSION.
version=$(tr -d '[:space:]' <VERSION)
if [ -z "$version" ]; then
  echo "FAIL: the file VERSION is empty. Put the version in it, for example 0.6.0-alpha." >&2
  exit 1
fi

# Builds for this machine by default. Set GOOS and GOARCH to build for
# another one, for example GOOS=linux GOARCH=arm64 for an arm64 server. The
# database driver is pure Go, and Go switches CGO off when it builds for
# another system, so that binary is static.
target=$(go env GOOS)/$(go env GOARCH)
step "go build -tags ui (version $version, $target)"
go build -tags ui -ldflags "-X main.version=$version" -o bin/mangest ./cmd/mangest

printf '\nBUILT bin/mangest for %s\n' "$target"

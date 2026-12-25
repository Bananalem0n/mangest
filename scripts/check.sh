#!/usr/bin/env bash
# The gate for every change: frozen files, formatting, vet, tests, build.
# Frozen. Building agents run this script and may not change it.
set -euo pipefail
cd "$(dirname "$0")/.."

FROZEN_TAG="slice-1-frozen"
FROZEN_PATHS=(docs/api.md scripts/check.sh scripts/demo.sh examples/sample-repo)

step() { printf '\n== %s\n' "$1"; }

step "frozen files"
if git rev-parse -q --verify "refs/tags/$FROZEN_TAG" >/dev/null; then
  if ! git diff --quiet "$FROZEN_TAG" -- "${FROZEN_PATHS[@]}"; then
    echo "FAIL: these files are frozen and differ from tag $FROZEN_TAG:"
    git diff --stat "$FROZEN_TAG" -- "${FROZEN_PATHS[@]}"
    exit 1
  fi
  extra=$(git ls-files --others --exclude-standard -- "${FROZEN_PATHS[@]}")
  if [ -n "$extra" ]; then
    echo "FAIL: new files under frozen paths:"
    echo "$extra"
    exit 1
  fi
  echo "ok"
else
  echo "FAIL: tag $FROZEN_TAG is missing"
  exit 1
fi

step "gofmt"
unformatted=$(gofmt -l . 2>/dev/null || true)
if [ -n "$unformatted" ]; then
  echo "FAIL: run gofmt on:"
  echo "$unformatted"
  exit 1
fi
echo "ok"

step "go vet"
go vet ./...
echo "ok"

step "go test"
if [ "$(go env CGO_ENABLED)" = "1" ]; then
  go test -race -count=1 -timeout 10m ./...
else
  go test -count=1 -timeout 10m ./...
fi

step "go build"
go build -o /dev/null ./cmd/mangest
echo "ok"

printf '\nCHECK PASSED\n'

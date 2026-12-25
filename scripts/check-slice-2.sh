#!/usr/bin/env bash
# The gate for every slice-2 change: the slice-2 frozen files, then the slice-1
# gate and demo (slice 1 must keep working), then the slice-2 demo up to the
# stage given as STAGE.
# Frozen. Building agents run this script and may not change it.
#
# scripts/check-slice-2.sh [STAGE]   STAGE is one of dry, projects, follow,
# run, access. Without it the slice-2 demo is not run.
set -euo pipefail
cd "$(dirname "$0")/.."

STAGE=${1:-}
FROZEN_TAG="slice-2-frozen"
FROZEN_PATHS=(docs/api-slice-2.md scripts/check-slice-2.sh scripts/demo-slice-2.sh examples/sample-repo-2)

step() { printf '\n== %s\n' "$1"; }

step "slice-2 frozen files"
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

step "slice-1 gate"
scripts/check.sh

step "slice-1 demo"
scripts/demo.sh

if [ -n "$STAGE" ]; then
  step "slice-2 demo, up to: $STAGE"
  scripts/demo-slice-2.sh "$STAGE"
fi

printf '\nCHECK 2 PASSED%s\n' "${STAGE:+ ($STAGE)}"

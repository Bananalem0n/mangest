#!/usr/bin/env bash
# The gate for 0.6.0-alpha: one command that says whether everything still
# holds. Steps, in order:
#
#   frozen files    slice-1 and slice-2 frozen files unchanged against their tags
#   gofmt, go vet
#   go test         the Go suite with -p=2; the race detector only with --race
#   web page        bun install, then the page's tests, types and lint
#   build           scripts/build.sh (stamps VERSION into bin/mangest)
#   demos           every scripts/demo*.sh, on bin/mangest, and the home-servers
#                   pack's logic on sample values (scripts/test-home-servers.sh)
#   data model      the data-model check script
#   scanner tools   unit tests for the scanner converter and catalog tool
#
# One line per step; the output of a step that fails is shown and the gate
# stops. Ends with ALPHA CHECK PASSED. Runs at low priority on its own.
#
# The frozen gates scripts/check.sh and check-slice-2.sh always run the race
# detector, so their frozen-file checks are repeated here, not called.
#
# --fast is the check for every pull request: frozen files, gofmt,
# vet, and go test without -count=1 or the race detector, so Go re-runs only
# the packages whose code or dependencies changed. The page's steps run only
# when web/ differs from main's merge base or has uncommitted changes (always
# when there is no main). No build, demos or data-model check: the nightly
# full gate has those. Go's test cache does not see a changed ansible or git
# on the machine; the nightly gate covers that too.
#
# scripts/check-alpha.sh [--race] [--fast]
set -euo pipefail
cd "$(dirname "$0")/.."
renice -n 15 $$ >/dev/null 2>&1 || true

RACE=""
FAST=""
for a in "$@"; do
  case $a in
    --race) RACE="-race" ;;
    --fast) FAST=1 ;;
    *) echo "usage: scripts/check-alpha.sh [--race] [--fast]" >&2; exit 2 ;;
  esac
done

LOG=$(mktemp -t mangest-check-alpha.XXXXXX)
trap 'rm -f "$LOG"' EXIT
START=$SECONDS

# step NAME COMMAND...: runs COMMAND with its output in the log, prints one line.
step() {
  local name=$1 t0=$SECONDS
  shift
  if "$@" >"$LOG" 2>&1; then
    printf 'ok    %-34s %4ds\n' "$name" $((SECONDS - t0))
  else
    printf 'FAIL  %-34s %4ds\n\n' "$name" $((SECONDS - t0))
    tail -n 60 "$LOG"
    printf '\nALPHA CHECK FAILED at: %s\n' "$name"
    exit 1
  fi
}

frozen() {
  local tag=$1
  shift
  git rev-parse -q --verify "refs/tags/$tag" >/dev/null || { echo "tag $tag is missing"; return 1; }
  if ! git diff --quiet "$tag" -- "$@"; then
    echo "these files are frozen and differ from tag $tag:"
    git diff --stat "$tag" -- "$@"
    return 1
  fi
  local extra
  extra=$(git ls-files --others --exclude-standard -- "$@")
  [ -z "$extra" ] || { echo "new files under frozen paths:"; echo "$extra"; return 1; }
}

gofmt_clean() {
  local out
  out=$(gofmt -l cmd internal)
  [ -z "$out" ] || { echo "run gofmt on:"; echo "$out"; return 1; }
}

web_checks() (
  cd web
  bun install --frozen-lockfile
  bun test
  ./node_modules/.bin/tsc -b
  ./node_modules/.bin/oxlint -c .oxlintrc.json --tsconfig=tsconfig.json src
)

# web_changed: true when web/ differs from main's merge base, has uncommitted
# changes or new files, or when there is no main to compare with.
web_changed() {
  local base
  base=$(git merge-base HEAD main 2>/dev/null) || return 0
  ! git diff --quiet "$base" -- web || [ -n "$(git ls-files --others --exclude-standard -- web)" ]
}

demos() {
  local d
  for d in scripts/demo.sh scripts/demo-slice-2.sh scripts/demo-slice-3.sh scripts/demo-slice-4.sh scripts/demo-slice-7.sh scripts/demo-host-keys.sh scripts/demo-standards.sh scripts/demo-starter-pack.sh scripts/demo-home-servers.sh scripts/test-home-servers.sh; do
    echo "### $d"
    MANGEST_BIN="$PWD/bin/mangest" "$d" || { echo "FAILED: $d"; return 1; }
  done
}

step "frozen files (slice 1)" frozen slice-1-frozen docs/api.md scripts/check.sh scripts/demo.sh examples/sample-repo
step "frozen files (slice 2)" frozen slice-2-frozen docs/api-slice-2.md scripts/check-slice-2.sh scripts/demo-slice-2.sh examples/sample-repo-2
step "source size checker" python3 -B scripts/test_source_sizes.py
step "scanner tools" python3 -B tools/scanner/test_scanner_tools.py
step "runner installer (stubs)" bash deploy/host/test-runner.sh
# Keep advisory messages visible: step only prints a failing command's log.
review_base=$(git merge-base HEAD main 2>/dev/null || git rev-parse HEAD)
python3 -B scripts/source_sizes.py --base "$review_base"
step "gofmt" gofmt_clean
step "go vet" go vet ./...

if [ -n "$FAST" ]; then
  # No -count=1: Go reuses the result of a package whose inputs did not change.
  step "go test -p=2 (cached)${RACE:+ -race}" env GOFLAGS=-p=2 go test $RACE -timeout 20m ./...
  if web_changed; then
    step "web page: tests, types, lint" web_checks
  else
    printf 'skip  %-34s (web/ unchanged since main)\n' "web page"
  fi
  printf '\nALPHA FAST CHECK PASSED in %dm%02ds\n' $(((SECONDS - START) / 60)) $(((SECONDS - START) % 60))
  exit 0
fi

if [ -n "$RACE" ]; then
  pkg_list=$(go list ./...)
  api_pkgs=()
  other_pkgs=()
  while IFS= read -r pkg; do
    [ -n "$pkg" ] || continue
    if [ "$pkg" = "mangest/internal/api" ]; then
      api_pkgs+=("$pkg")
    else
      other_pkgs+=("$pkg")
    fi
  done <<EOF
$pkg_list
EOF
  if [ "${#api_pkgs[@]}" -ne 1 ] || [ "${#other_pkgs[@]}" -eq 0 ]; then
    echo "unexpected package split: api=${#api_pkgs[@]} other=${#other_pkgs[@]}" >&2
    exit 1
  fi
  # Split internal/api into two complementary top-level batches (no '/' so
  # subtests stay with their parent) so each stays well under -timeout 20m.
  API_SPLIT_RE='^(Test[A-M]|Example|Fuzz)'
  step "go test -p=2 -race (api 1/2)" env GOFLAGS=-p=2 go test -race -count=1 -timeout 20m -run "$API_SPLIT_RE" "${api_pkgs[@]}"
  step "go test -p=2 -race (api 2/2)" env GOFLAGS=-p=2 go test -race -count=1 -timeout 20m -skip "$API_SPLIT_RE" "${api_pkgs[@]}"
  step "go test -p=2 -race (other)" env GOFLAGS=-p=2 go test -race -count=1 -timeout 20m "${other_pkgs[@]}"
else
  step "go test -p=2" env GOFLAGS=-p=2 go test -count=1 -timeout 20m ./...
fi
step "web page: tests, types, lint" web_checks
step "build (version $(tr -d '[:space:]' <VERSION))" scripts/build.sh
step "bin/mangest --version" bash -c '[ "$(bin/mangest --version)" = "mangest $(tr -d "[:space:]" <VERSION)" ]'
step "demos" demos
step "data model" python3 docs/data-model/check.py

printf '\nALPHA CHECK PASSED in %dm%02ds\n' $(((SECONDS - START) / 60)) $(((SECONDS - START) % 60))

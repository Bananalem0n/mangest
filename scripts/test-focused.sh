#!/usr/bin/env bash
# The focused test loop: run only the Go tests you are working on, uncached,
# at low priority, and refuse a selection that would run no test at all.
# A developer's loop, not a gate: before a pull request, run
# scripts/check-alpha.sh --fast.
#
#   scripts/test-focused.sh [--race] [--dry-run] FILE_test.go... [-- GO_TEST_FLAGS...]
#       every top-level test defined in the files, which must be in one package
#   scripts/test-focused.sh [--race] [--dry-run] --run REGEXP PACKAGE [-- GO_TEST_FLAGS...]
#       every top-level test of PACKAGE (./internal/api) that go test -list matches
#
# Tests are selected by name with go test -list, so a file left out of this
# machine's build (a build tag, another OS) selects nothing. The run is
#   nice -n 15 env GOFLAGS=-p=2 go test -count=1 [-race] -timeout 20m -run '^(A|B)$' [GO_TEST_FLAGS] PACKAGE
# which also runs every subtest of A and B. GO_TEST_FLAGS may not hold -run.
#
# Exit status: go test's, or 2 for a usage mistake or an empty selection.
set -euo pipefail

usage() {
  echo "usage:" >&2
  sed -n '7,10p' "$0" | sed 's/^#//' >&2
  exit 2
}
die() {
  echo "test-focused: $*" >&2
  exit 2
}

HERE=$(pwd -P)
ROOT=$(cd "$(dirname "$0")/.." && pwd -P)

race=""
dry=""
regexp=""
byregexp=""
args=()
extra=()
while [ $# -gt 0 ]; do
  case $1 in
    --race) race="-race" ;;
    --dry-run) dry=1 ;;
    --run)
      [ $# -ge 2 ] || usage
      regexp=$2
      byregexp=1
      shift
      ;;
    --)
      shift
      extra=("$@")
      break
      ;;
    -h | --help) usage ;;
    -*) die "unknown option $1" ;;
    *) args+=("$1") ;;
  esac
  shift
done

for f in ${extra[@]+"${extra[@]}"}; do
  case $f in
    -run | -run=* | --run | --run=* | -test.run | -test.run=* | --test.run | --test.run=*)
      die "do not pass $f after --: the selection is the files or --run" ;;
  esac
done

golist() {
  # go test -list prints the names, then a line "ok  <package> <time>".
  local out
  if ! out=$(cd "$ROOT" && nice -n 15 env GOFLAGS=-p=2 go test -list "$1" "$2" 2>&1); then
    echo "$out" >&2
    echo "test-focused: go test -list failed in $2" >&2
    exit 1
  fi
  printf '%s\n' "$out" | grep -E '^Test' || true
}

names=()
if [ -n "$byregexp" ]; then
  [ ${#args[@]} -eq 1 ] || usage
  pkg=${args[0]}
  case $pkg in
    ./*) ;;
    *) die "give the package as a path from the repository root, like ./internal/api" ;;
  esac
  # An assignment, so a failed go test -list stops the script here.
  listed=$(golist "$regexp" "$pkg")
  while IFS= read -r n; do
    if [ -n "$n" ]; then names+=("$n"); fi
  done <<<"$listed"
  what="matching $regexp"
else
  [ ${#args[@]} -ge 1 ] || usage
  dir=""
  defined=()
  for f in "${args[@]}"; do
    case $f in /*) p=$f ;; *) p=$HERE/$f ;; esac
    [ -f "$p" ] || die "no such file: $f"
    case $p in *_test.go) ;; *) die "not a Go test file: $f" ;; esac
    d=$(cd "$(dirname "$p")" && pwd -P)
    case $d/ in "$ROOT"/*) ;; *) die "outside the repository: $f" ;; esac
    if [ -z "$dir" ]; then
      dir=$d
    elif [ "$dir" != "$d" ]; then
      die "give files of one package at a time: $f is not in ${dir#"$ROOT"/}"
    fi
    # A test is func TestXxx(t *testing.T), Xxx not starting with a
    # lowercase letter; TestMain takes *testing.M and is left out.
    while IFS= read -r n; do
      if [ -n "$n" ]; then defined+=("$n"); fi
    done < <(sed -nE 's/^func (Test([A-Z0-9_][A-Za-z0-9_]*)?)\([A-Za-z_][A-Za-z0-9_]* \*testing\.T\).*/\1/p' "$p")
  done
  if [ "$dir" = "$ROOT" ]; then pkg=. ; else pkg=./${dir#"$ROOT"/}; fi
  if [ ${#defined[@]} -gt 0 ]; then
    built=$(golist '^Test' "$pkg")
    for n in "${defined[@]}"; do
      if printf '%s\n' "$built" | grep -qxF -- "$n"; then
        case " ${names[*]-} " in *" $n "*) ;; *) names+=("$n") ;; esac
      fi
    done
  fi
  what="defined in ${args[*]}"
fi

if [ ${#names[@]} -eq 0 ]; then
  die "no test selected ($what, in $pkg): nothing would run. Check the file or pattern."
fi

sel=$(IFS='|'; echo "${names[*]}")
cmd=(nice -n 15 env GOFLAGS=-p=2 go test -count=1)
if [ -n "$race" ]; then cmd+=("$race"); fi
cmd+=(-timeout 20m -run "^($sel)\$" ${extra[@]+"${extra[@]}"} "$pkg")

echo "focused: ${#names[@]} tests in $pkg: ${names[*]}"
printf '+'
for a in "${cmd[@]}"; do
  case $a in
    *[!A-Za-z0-9_./=:-]*) printf " '%s'" "$a" ;;
    *) printf ' %s' "$a" ;;
  esac
done
printf '\n'
[ -z "$dry" ] || exit 0

cd "$ROOT"
start=$SECONDS
status=0
"${cmd[@]}" || status=$?
echo "focused: go test exited $status after $((SECONDS - start))s"
exit "$status"

#!/usr/bin/env bash
# Tests for scripts/test-focused.sh, the developer's focused test loop.
#
# Most checks run a copy of the script inside a throwaway Go module in a
# temporary folder, whose tests note their own names when they run, so a
# check can see exactly which tests ran. Nothing there touches this
# repository. The last check lists (does not run) one file's tests in this
# repository's internal/api, to show the selection on the real code.
#
# Not part of the gate. Run it after changing scripts/test-focused.sh:
#   scripts/test-focused_test.sh
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd -P)
ROOT=$(cd "$HERE/.." && pwd -P)
SCRIPT=$HERE/test-focused.sh

TMP=$(mktemp -d "${TMPDIR:-/tmp}/mangest-test-focused.XXXXXX")
trap 'rm -rf "$TMP"' EXIT

passed=0
failed=0
OUT=$TMP/out
RAN=$TMP/ran

fail() {
  echo "FAIL: $*"
  echo "----- output -----"
  cat "$OUT"
  echo "------------------"
  failed=$((failed + 1))
}

# run WANT_EXIT ARGS...: runs the fixture's copy of the script from the
# fixture's root, output in $OUT and the names of the tests that ran in
# $RAN. Fails the check unless it exits WANT_EXIT.
run() {
  local want=$1 got=0
  shift
  : >"$RAN"
  (cd "$FIX" && FOCUSED_RAN="$RAN" GOWORK=off scripts/test-focused.sh "$@") >"$OUT" 2>&1 || got=$?
  if [ "$got" -ne "$want" ]; then
    fail "test-focused.sh $* exited $got, want $want"
    return 1
  fi
}

# ran NAMES...: the tests that ran were exactly NAMES, in any order.
ran() {
  local want got
  want=$(printf '%s\n' "$@" | sort)
  got=$(sort "$RAN")
  if [ "$got" != "$want" ]; then
    fail "tests that ran: [$(echo $got)], want [$(echo $want)]"
    return 1
  fi
}

says() {
  grep -qF -- "$1" "$OUT" || { fail "output does not say: $1"; return 1; }
}

ok() { passed=$((passed + 1)); }

# The fixture: package a over two test files, a file built only under a tag
# never set, a test file with no tests, package b, and package c whose one
# test fails.
FIX=$TMP/repo
mkdir -p "$FIX/scripts" "$FIX/a" "$FIX/b" "$FIX/c"
cp "$SCRIPT" "$FIX/scripts/test-focused.sh" 2>/dev/null || {
  echo "FAIL: $SCRIPT is missing"
  exit 1
}
printf 'module focusedfixture\n\ngo 1.21\n' >"$FIX/go.mod"
printf 'package a\n\nfunc One() int { return 1 }\n' >"$FIX/a/a.go"
cat >"$FIX/a/a_test.go" <<'EOF'
package a

import (
	"os"
	"testing"
)

// note writes the test's name to FOCUSED_RAN, so the check sees it ran.
func note(t *testing.T) {
	f, err := os.OpenFile(os.Getenv("FOCUSED_RAN"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(t.Name() + "\n"); err != nil {
		t.Fatal(err)
	}
}

func TestMain(m *testing.M) { os.Exit(m.Run()) }

func TestAlpha(t *testing.T)     { note(t) }
func TestAlphaBeta(t *testing.T) { note(t) }
func Test_9Lives(t *testing.T)   { note(t) }

// Not tests: a helper and a benchmark. (A lowercase letter after Test is
// not a test either, but go vet refuses such a name in a test file.)
func helperTest(t *testing.T)     { note(t) }
func BenchmarkAlpha(b *testing.B) {}
func TestWithSubtests(t *testing.T) {
	t.Run("inner", func(t *testing.T) { note(t) })
}
EOF
cat >"$FIX/a/b_test.go" <<'EOF'
package a

import "testing"

func TestGamma(t *testing.T) { note(t) }
func TestDelta(t *testing.T) { note(t) }
EOF
cat >"$FIX/a/tagged_test.go" <<'EOF'
//go:build focused_never_set

package a

import "testing"

func TestNeverBuilt(t *testing.T) { note(t) }
EOF
printf 'package a\n' >"$FIX/a/none_test.go"
printf 'package b\n\nimport "testing"\n\nfunc TestB(t *testing.T) {}\n' >"$FIX/b/b_test.go"
printf 'package c\n\nimport "testing"\n\nfunc TestFails(t *testing.T) { t.Fatal("meant to fail") }\n' >"$FIX/c/c_test.go"
printf 'package a\n' >"$FIX/a/not_a_test_file.go"
OUTSIDE=$TMP/outside_test.go
printf 'package outside\n' >"$OUTSIDE"

# A file selects the tests it defines and runs exactly those, subtests
# included, and nothing that merely shares a prefix.
run 0 a/a_test.go && ran TestAlpha TestAlphaBeta Test_9Lives TestWithSubtests/inner &&
  says "focused: 4 tests in ./a" && ok
run 0 a/b_test.go && ran TestGamma TestDelta && ok
# Two files of one package together.
run 0 a/b_test.go a/a_test.go && ran TestGamma TestDelta TestAlpha TestAlphaBeta Test_9Lives TestWithSubtests/inner && ok
# A path from another folder works the same.
: >"$RAN"
if (cd "$FIX/a" && FOCUSED_RAN="$RAN" GOWORK=off ../scripts/test-focused.sh b_test.go) >"$OUT" 2>&1; then
  ran TestGamma TestDelta && ok
else
  fail "a path relative to a subfolder"
fi

# A pattern selects what go test -list matches in the package.
run 0 --run '^TestAlpha' ./a && ran TestAlpha TestAlphaBeta && says "focused: 2 tests in ./a" && ok

# An empty selection is refused with exit 2 and runs nothing.
run 2 a/none_test.go && ran && says "no test selected" && ok
run 2 a/tagged_test.go && ran && says "no test selected" && ok
run 2 --run '^TestNope$' ./a && ran && says "no test selected" && ok

# Usage mistakes are refused with exit 2 and run nothing.
run 2 && ran && says "usage" && ok
run 2 a/missing_test.go && ran && says "no such file" && ok
run 2 a/not_a_test_file.go && ran && says "not a Go test file" && ok
run 2 "$OUTSIDE" && ran && says "outside the repository" && ok
run 2 a/a_test.go b/b_test.go && ran && says "one package" && ok
run 2 --run '^TestAlpha' && ran && says "usage" && ok
run 2 a/a_test.go -- -run TestGamma && ran && says "-run" && ok
run 2 a/a_test.go -- -test.run=TestGamma && ran && says "-run" && ok

# --dry-run lists and prints the command, and runs nothing; --race and extra
# go test flags reach the command; the command is the slow-machine form.
run 0 --dry-run --race a/b_test.go -- -shuffle=on -v && ran &&
  says "nice -n 15 env GOFLAGS=-p=2 go test -count=1 -race -timeout 20m -run '^(TestGamma|TestDelta)\$' -shuffle=on -v ./a" && ok

# A failing test fails the script with go test's exit status.
run 1 c/c_test.go && says "meant to fail" && ok

# On this repository: one file's tests in internal/api, and none of the
# tests of other files whose names share words with them.
if (cd "$ROOT" && scripts/test-focused.sh --dry-run internal/api/first_approval_outcome_test.go) >"$OUT" 2>&1; then
  if says "TestFirstApprovalOutcomeTable" && says "TestWaitAllWaitsUntilARunsEndIsTakenIntoAccount" &&
    says "tests in ./internal/api" && ! grep -qE 'TestOutcomeTableAtStart|TestApproval' "$OUT"; then
    ok
  else
    fail "the repository's selection for first_approval_outcome_test.go"
  fi
else
  fail "dry run on internal/api/first_approval_outcome_test.go"
fi

echo "test-focused: $passed checks passed, $failed failed"
[ "$failed" -eq 0 ]

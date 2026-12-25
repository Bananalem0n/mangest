#!/usr/bin/env bash
# The judging steps of examples/home-servers on sample values, on this
# machine. Nothing connects to any other host, and no step uses sudo.
#
# Each file in scripts/testdata/home-servers/ is one case: the values the
# reading steps would have registered on a server, as Ansible extra
# variables, and comment lines that say what to expect:
#
#   # playbook: cis-check-start-up    the playbook, without .yml
#   # rc: 2                           ansible-playbook's exit code (2: a step failed)
#   # mode: check                     run as a dry run (--check), as mangest's dry run does
#   # expect: NOT MET: ...            text the output must hold
#   # absent: NOT MET                 text the output must not hold
#   # artifact: path contains text    artifact file must exist and contain text
#   # no-artifact: path               artifact path must not exist
#
# Only the steps tagged "judge" run (--tags judge): they read the samples
# and decide. The reading steps, the system check and every step that
# changes a server are left out, so this proves the wording and the
# decisions, not what a server answers.
#
# scripts/test-home-servers.sh [case ...]   runs the named cases only.
set -euo pipefail
cd "$(dirname "$0")/.."

command -v ansible-playbook >/dev/null || { echo "FAIL: ansible-playbook is not on PATH"; exit 1; }

PACK=examples/home-servers/playbooks
CASES=scripts/testdata/home-servers
OUT=$(mktemp "${TMPDIR:-/tmp}/mangest-test-home-servers.XXXXXX")
ARTIFACTS=""
trap 'rm -rf "$OUT" ${ARTIFACTS:+"$ARTIFACTS"}' EXIT

if [ $# -gt 0 ]; then
  files=()
  for c in "$@"; do files+=("$CASES/$c.yml"); done
else
  files=("$CASES"/*.yml)
fi

passed=0
failed=0
for case in "${files[@]}"; do
  name=$(basename "$case" .yml)
  playbook=$(sed -n 's/^# playbook: //p' "$case")
  want_rc=$(sed -n 's/^# rc: //p' "$case")
  check=()
  [ "$(sed -n 's/^# mode: //p' "$case")" != check ] || check=(--check)
  [ -n "$playbook" ] && [ -n "$want_rc" ] || { echo "FAIL $name: no playbook or rc line"; failed=$((failed + 1)); continue; }
  ARTIFACTS=$(mktemp -d "${TMPDIR:-/tmp}/mangest-test-artifacts.XXXXXX")
  rc=0
  ANSIBLE_LOCALHOST_WARNING=False ANSIBLE_NOCOLOR=1 ANSIBLE_RETRY_FILES_ENABLED=False \
    ansible-playbook -i localhost, -c local --tags judge ${check[@]+"${check[@]}"} -e "@$case" -e "mangest_artifacts_dir=$ARTIFACTS" "$PACK/$playbook.yml" >"$OUT" 2>&1 || rc=$?
  problems=()
  [ "$rc" = "$want_rc" ] || problems+=("exit code $rc, expected $want_rc")
  while IFS= read -r line; do
    grep -qF -- "$line" "$OUT" || problems+=("missing: $line")
  done < <(sed -n 's/^# expect: //p' "$case")
  while IFS= read -r line; do
    if grep -qF -- "$line" "$OUT"; then problems+=("present: $line"); fi
  done < <(sed -n 's/^# absent: //p' "$case")
  while IFS= read -r line; do
    relpath="${line%% contains *}"
    needle="${line#* contains }"
    if [ ! -f "$ARTIFACTS/$relpath" ]; then
      problems+=("missing artifact: $relpath")
    elif ! grep -qF -- "$needle" "$ARTIFACTS/$relpath"; then
      problems+=("artifact $relpath missing: $needle")
    fi
  done < <(sed -n 's/^# artifact: //p' "$case")
  while IFS= read -r line; do
    if [ -e "$ARTIFACTS/$line" ]; then problems+=("unexpected artifact: $line"); fi
  done < <(sed -n 's/^# no-artifact: //p' "$case")
  rm -rf "$ARTIFACTS"
  ARTIFACTS=""
  if [ ${#problems[@]} -eq 0 ]; then
    echo "ok   $name"
    passed=$((passed + 1))
  else
    echo "FAIL $name"
    printf '       %s\n' "${problems[@]}"
    grep -E '"(msg|NOT MET|met|not checked)|^fatal|ERROR|^\s+"(met|NOT|not)' "$OUT" | sed 's/^/       | /' | head -n 80
    failed=$((failed + 1))
  fi
done

printf '\n%d passed, %d failed\n' "$passed" "$failed"
[ "$failed" -eq 0 ] || exit 1
echo "HOME SERVERS LOGIC PASSED"

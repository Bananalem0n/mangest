#!/usr/bin/env bash
# The starter pack (examples/starter-pack), end to end on bin/mangest, on
# this machine. Nothing connects to any other host, and no step uses sudo.
#
#   every playbook passes ansible-playbook --syntax-check; the folder,
#   connected as a local repository with task files on, gives eight tasks,
#   none unreadable or skipped, each with its playbook present; on a Mac,
#   the two report tasks start through the task run call on a local server
#   and stop at their first step, which says the system is not supported.
#
# MANGEST_BIN=/path/to/mangest scripts/demo-starter-pack.sh   tests that
# binary instead of building one.
set -euo pipefail
cd "$(dirname "$0")/.."

for tool in git ansible-playbook curl python3; do
  command -v "$tool" >/dev/null || { echo "FAIL: $tool is not on PATH"; exit 1; }
done

TMP=${TMPDIR:-/tmp}
WORK=$(mktemp -d "${TMP%/}/mangest-demo-starter-pack.XXXXXX")
PID=""
cleanup() {
  status=$?
  if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  if [ "$status" -ne 0 ] && [ -f "$WORK/mangest.log" ]; then
    echo "--- last lines of the mangest log"
    tail -n 30 "$WORK/mangest.log" || true
  fi
  rm -rf "$WORK"
  exit "$status"
}
trap cleanup EXIT

STEP="startup"
say() { STEP=$1; printf '\n== %s\n' "$1"; }
fail() {
  echo "FAIL [$STEP]: $1" >&2
  [ -f "$WORK/resp.json" ] && { head -c 1500 "$WORK/resp.json"; echo; } >&2
  exit 1
}

# json EXPR: a Python expression over the last response, bound to d. Values
# reach EXPR only through the environment (E).
json() {
  python3 - "$WORK/resp.json" "$1" <<'PY'
import json, os, sys
try:
    with open(sys.argv[1]) as f:
        d = json.load(f)
    v = eval(sys.argv[2], {"d": d, "E": os.environ})
except Exception as e:
    v = "<%s: %s>" % (type(e).__name__, e)
print(("true" if v else "false") if isinstance(v, bool) else ("null" if v is None else v))
PY
}
check() { [ "$(json "$1")" = "true" ] || fail "$2"; }

call() {
  local method=$1 path=$2 want=$3 body=${4:-}
  local args=(-sS -o "$WORK/resp.json" -w '%{http_code}' -X "$method")
  [ -z "$body" ] || args+=(-H 'Content-Type: application/json' --data "$body")
  CODE=$(curl "${args[@]}" "$BASE$path") || fail "curl could not reach mangest for $method $path"
  [ "$CODE" = "$want" ] || fail "$method $path answered $CODE, expected $want"
}

PACK_SRC=examples/starter-pack
SLUGS="automatic-security-updates disk-space-report install-security-updates keep-clock-in-sync monitoring-agent restart-if-needed ssh-sign-in-rules who-can-sign-in"
export SLUGS

say "every playbook passes the syntax check"
for slug in $SLUGS; do
  ANSIBLE_LOCALHOST_WARNING=False ANSIBLE_NOCOLOR=1 \
    ansible-playbook --syntax-check -i localhost, "$PACK_SRC/playbooks/$slug.yml" >"$WORK/syntax.out" 2>&1 \
    || { cat "$WORK/syntax.out"; fail "playbooks/$slug.yml does not pass the syntax check"; }
  echo "ok $slug"
done

say "build"
if [ -n "${MANGEST_BIN:-}" ]; then
  BIN=$MANGEST_BIN
else
  BIN="$WORK/mangest"
  nice -n 15 go build -o "$BIN" ./cmd/mangest
fi
echo "using $BIN"

say "start mangest"
PORT=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
BASE="http://127.0.0.1:$PORT/api"
P=/projects/1
"$BIN" --listen "127.0.0.1:$PORT" --data "$WORK/data" >>"$WORK/mangest.log" 2>&1 &
PID=$!
for _ in $(seq 1 50); do
  curl -fsS -o /dev/null "$BASE/health" 2>/dev/null && break
  kill -0 "$PID" 2>/dev/null || fail "mangest exited during start"
  sleep 0.2
done
curl -fsS -o /dev/null "$BASE/health" || fail "mangest did not answer within 10 seconds"
echo "up on port $PORT"

say "the folder, copied into a git repository of its own, connected"
PACK="$WORK/pack"
cp -R "$PACK_SRC" "$PACK"
git -C "$PACK" init -q -b main
git -C "$PACK" add -A
git -C "$PACK" -c user.name=demo -c user.email=demo@example.invalid commit -q -m "the starter pack"
call POST "$P/repositories" 201 "{\"name\": \"starter-pack\", \"url\": \"$PACK\"}"
REPO=$(json 'd["id"]')
echo "repository $REPO"

say "task files on: eight tasks, none unreadable or skipped"
call PATCH "$P/repositories/$REPO" 200 '{"task_files": true}'
check 'd["task_changes"]["added"] == E["SLUGS"].split()' "added: $(json 'd["task_changes"]["added"]')"
check 'd["task_changes"]["unreadable"] == [] and d["task_changes"]["skipped"] == []' "unreadable or skipped: $(json 'd["task_changes"]')"
call GET "$P/tasks" 200
check 'sorted(t["slug"] for t in d["tasks"]) == E["SLUGS"].split()' "the project's tasks: $(json '[t["slug"] for t in d["tasks"]]')"
check 'all(t["origin"] == "file" and t["source_error"] == "" and t["playbook_status"] == "present" for t in d["tasks"])' "a task has a source error or a missing playbook: $(json '[(t["slug"], t["source_error"], t["playbook_status"]) for t in d["tasks"] if t["source_error"] or t["playbook_status"] != "present"]')"
check 'sorted(t["slug"] for t in d["tasks"] if not t["changes_servers"]) == ["disk-space-report", "who-can-sign-in"]' "the tasks that change nothing: $(json '[t["slug"] for t in d["tasks"] if not t["changes_servers"]]')"
check 'all(t["summary"] and t["guidance"] for t in d["tasks"])' "a task has no summary or guidance"
check 'all(f["help"] for t in d["tasks"] for f in t["fields"])' "a field has no help"
DISK=$(json '[t["id"] for t in d["tasks"] if t["slug"] == "disk-space-report"][0]')
WHO=$(json '[t["id"] for t in d["tasks"] if t["slug"] == "who-can-sign-in"][0]')
echo "8 tasks, every file read"

# The tasks are for Linux. On another system each refuses at its first
# step, before any step that would use sudo.
if [ "$(uname -s)" = Darwin ]; then
  say "on this Mac, the report tasks start and refuse the system by fact"
  call POST "$P/servers" 201 '{"name": "this-mac", "connection": "local"}'
  SERVER=$(json 'd["id"]')
  for task in "$DISK" "$WHO"; do
    call POST "$P/tasks/$task/runs" 202 "{\"values\": {}, \"server_ids\": [$SERVER], \"dry_run\": true, \"show_diff\": false, \"confirm_protected\": false, \"use_last_commit\": false}"
    RUN=$(json 'd["id"]')
    for _ in $(seq 1 240); do
      call GET "$P/runs/$RUN" 200
      [ "$(json 'd["status"]')" = running ] || break
      sleep 0.5
    done
    check 'd["status"] == "failed" and d["reason"] == "server_failed" and d["results"][0]["counts"]["changed"] == 0' "run $RUN: $(json '(d["status"], d["reason"], d["results"])')"
    curl -fsS "$BASE$P/runs/$RUN/output?format=text" >"$WORK/output.txt" || fail "no output for run $RUN"
    grep -q "This task is for Debian, Ubuntu and RHEL-family servers" "$WORK/output.txt" \
      || { tail -n 20 "$WORK/output.txt"; fail "run $RUN did not stop at the system check"; }
    echo "run $RUN: refused at the system check, nothing changed"
  done
else
  echo "(not a Mac: the runs on this machine are left out, since the next steps would use sudo)"
fi

say "no repository was written to"
[ -z "$(git -C "$PACK" status --porcelain)" ] || fail "$PACK has changes"
echo "ok"

kill "$PID" && wait "$PID" 2>/dev/null || true
PID=""
printf '\nDEMO STARTER PACK PASSED\n'

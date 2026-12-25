#!/usr/bin/env bash
# The home-servers pack (examples/home-servers), end to end on bin/mangest,
# on this machine. Nothing connects to any other host, and no step uses sudo.
#
#   every playbook passes ansible-playbook --syntax-check with the pack's
#   inventory; no file name is also in the starter pack; the
#   repository as the README describes it (this folder plus the starter
#   pack's playbooks and task files), connected with task files on, gives
#   thirty tasks, none unreadable or skipped, each with its playbook
#   present; on a Mac, the ten report tasks of this pack start through the
#   task run call on a local server and stop at their first step, which
#   says the system is not supported.
#
# MANGEST_BIN=/path/to/mangest scripts/demo-home-servers.sh   tests that
# binary instead of building one.
set -euo pipefail
cd "$(dirname "$0")/.."

for tool in git ansible-playbook curl python3; do
  command -v "$tool" >/dev/null || { echo "FAIL: $tool is not on PATH"; exit 1; }
done

TMP=${TMPDIR:-/tmp}
WORK=$(mktemp -d "${TMP%/}/mangest-demo-home-servers.XXXXXX")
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

PACK_SRC=examples/home-servers
STARTER=examples/starter-pack
REPORTS="cis-check-files-accounts cis-check-firewall cis-check-logs cis-check-network cis-check-services cis-check-sign-in cis-check-start-up failed-services old-packages-report updates-waiting"
HOME_SLUGS=$(find "$PACK_SRC/.mangest/tasks" -name '*.yml' -exec basename {} .yml \; | sort | tr '\n' ' ')
STARTER_SLUGS=$(find "$STARTER/.mangest/tasks" -name '*.yml' -exec basename {} .yml \; | sort | tr '\n' ' ')
export REPORTS HOME_SLUGS STARTER_SLUGS

say "every playbook passes the syntax check with the pack's inventory"
for playbook in "$PACK_SRC"/playbooks/*.yml; do
  ANSIBLE_NOCOLOR=1 ansible-playbook --syntax-check -i "$PACK_SRC/inventory/servers.yml" "$playbook" >"$WORK/syntax.out" 2>&1 \
    || { cat "$WORK/syntax.out"; fail "$playbook does not pass the syntax check"; }
  echo "ok $(basename "$playbook" .yml)"
done

say "twenty-two tasks, each with its playbook, none named as in the starter pack"
[ "$(echo "$HOME_SLUGS" | wc -w | tr -d ' ')" = 22 ] || fail "the pack has $(echo "$HOME_SLUGS" | wc -w) task files, expected 22"
for slug in $HOME_SLUGS; do
  [ -f "$PACK_SRC/playbooks/$slug.yml" ] || fail "no playbook for task file $slug"
done
CLASH=$( { (cd "$PACK_SRC" && find playbooks .mangest -type f) ; (cd "$STARTER" && find playbooks .mangest -type f) ; } | sort | uniq -d)
[ -z "$CLASH" ] || fail "these files are in both packs: $CLASH"
echo "ok"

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

say "the repository of the README: this folder plus the starter pack's playbooks and task files"
REPO_DIR="$WORK/home-servers"
cp -R "$PACK_SRC" "$REPO_DIR"
cp "$STARTER"/playbooks/*.yml "$REPO_DIR/playbooks/"
cp "$STARTER"/.mangest/tasks/*.yml "$REPO_DIR/.mangest/tasks/"
git -C "$REPO_DIR" init -q -b main
git -C "$REPO_DIR" add -A
git -C "$REPO_DIR" -c user.name=demo -c user.email=demo@example.invalid commit -q -m "the home servers"
call POST "$P/repositories" 201 "{\"name\": \"home-servers\", \"url\": \"$REPO_DIR\"}"
REPO=$(json 'd["id"]')
echo "repository $REPO"

say "task files on: thirty tasks, none unreadable or skipped"
call PATCH "$P/repositories/$REPO" 200 '{"task_files": true}'
check 'd["task_changes"]["added"] == sorted((E["HOME_SLUGS"] + " " + E["STARTER_SLUGS"]).split())' "added: $(json 'd["task_changes"]["added"]')"
check 'd["task_changes"]["unreadable"] == [] and d["task_changes"]["skipped"] == []' "unreadable or skipped: $(json 'd["task_changes"]')"
call GET "$P/tasks" 200
check 'len(d["tasks"]) == 30' "the project has $(json 'len(d["tasks"])') tasks, expected 30"
check 'all(t["origin"] == "file" and t["source_error"] == "" and t["playbook_status"] == "present" for t in d["tasks"])' "a task has a source error or a missing playbook: $(json '[(t["slug"], t["source_error"], t["playbook_status"]) for t in d["tasks"] if t["source_error"] or t["playbook_status"] != "present"]')"
check 'sorted(t["slug"] for t in d["tasks"] if not t["changes_servers"]) == sorted(E["REPORTS"].split() + ["disk-space-report", "who-can-sign-in"])' "the tasks that change nothing: $(json '[t["slug"] for t in d["tasks"] if not t["changes_servers"]]')"
check 'all(t["summary"] and t["guidance"] for t in d["tasks"])' "a task has no summary or guidance"
check 'all(f["help"] for t in d["tasks"] for f in t["fields"])' "a field has no help"
echo "30 tasks, every file read"

# The tasks are for Linux. On another system each refuses at its first
# step, before any step that would use sudo.
if [ "$(uname -s)" = Darwin ]; then
  say "on this Mac, the ten report tasks start and refuse the system by fact"
  call POST "$P/servers" 201 '{"name": "this-mac", "connection": "local"}'
  SERVER=$(json 'd["id"]')
  call GET "$P/tasks" 200
  cp "$WORK/resp.json" "$WORK/tasks.json"
  for slug in $REPORTS; do
    cp "$WORK/tasks.json" "$WORK/resp.json"
    TASK=$(SLUG=$slug json '[t["id"] for t in d["tasks"] if t["slug"] == E["SLUG"]][0]')
    call POST "$P/tasks/$TASK/runs" 202 "{\"values\": {}, \"server_ids\": [$SERVER], \"dry_run\": true, \"show_diff\": false, \"confirm_protected\": false, \"use_last_commit\": false}"
    RUN=$(json 'd["id"]')
    for _ in $(seq 1 240); do
      call GET "$P/runs/$RUN" 200
      [ "$(json 'd["status"]')" = running ] || break
      sleep 0.5
    done
    check 'd["status"] == "failed" and d["reason"] == "server_failed" and d["results"][0]["counts"]["changed"] == 0' "run $RUN ($slug): $(json '(d["status"], d["reason"], d["results"])')"
    curl -fsS "$BASE$P/runs/$RUN/output?format=text" >"$WORK/output.txt" || fail "no output for run $RUN"
    grep -q "This task is for Ubuntu and RHEL-family servers" "$WORK/output.txt" \
      || { tail -n 20 "$WORK/output.txt"; fail "run $RUN ($slug) did not stop at the system check"; }
    echo "run $RUN ($slug): refused at the system check, nothing changed"
  done
else
  echo "(not a Mac: the runs on this machine are left out, since the next steps would use sudo)"
fi

say "no repository was written to"
[ -z "$(git -C "$REPO_DIR" status --porcelain)" ] || fail "$REPO_DIR has changes"
echo "ok"

kill "$PID" && wait "$PID" 2>/dev/null || true
PID=""
printf '\nDEMO HOME SERVERS PASSED\n'

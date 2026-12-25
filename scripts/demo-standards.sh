#!/usr/bin/env bash
# Standards (docs/api-slice-8.md, "Standards"), end to end on bin/mangest,
# through the API, on this machine by local connection. Nothing connects to
# any other host.
#
#   a task with no pins cannot be a standard; marked once pinned, with no
#   new version; not checked, then a check (a dry run) that differs, a real
#   run, and a check that meets; the runs are the task's existing run call.
#
# MANGEST_BIN=/path/to/mangest scripts/demo-standards.sh   tests that binary
# instead of building one.
set -euo pipefail
cd "$(dirname "$0")/.."

for tool in git ansible-playbook curl python3; do
  command -v "$tool" >/dev/null || { echo "FAIL: $tool is not on PATH"; exit 1; }
done

TMP=${TMPDIR:-/tmp}
WORK=$(mktemp -d "${TMP%/}/mangest-demo-standards.XXXXXX")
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
refused() {
  call "$1" "$2" "$3" "${5:-}"
  [ "$(json 'd["error"]["code"]')" = "$4" ] || fail "$1 $2 answered $(json 'd["error"]["code"]'), expected $4"
}

# cell: the one cell of the grid, into resp.json.
cell() {
  call GET "$P/standards" 200
  check 'len(d["cells"]) == 1' "the grid has $(json 'len(d["cells"])') cells, expected 1"
}

# run DRY: the task's existing run call on this machine, waited for.
run() {
  call POST "$P/tasks/$TASK/runs" 202 "{\"values\": {}, \"server_ids\": [$SERVER], \"dry_run\": $1, \"show_diff\": false, \"confirm_protected\": false, \"use_last_commit\": false}"
  export RUN; RUN=$(json 'd["id"]')
  for _ in $(seq 1 240); do
    call GET "$P/runs/$RUN" 200
    [ "$(json 'd["status"]')" = running ] || break
    sleep 0.5
  done
  check 'd["status"] == "succeeded"' "run $RUN ended $(json 'd["status"]')"
}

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

say "a playbook that keeps one file, and this machine in the group web"
PACK="$WORK/pack"
mkdir -p "$PACK/playbooks"
cat >"$PACK/playbooks/marker.yml" <<'YML'
- name: Keep a marker file
  hosts: all
  gather_facts: false
  tasks:
    - name: Write the marker
      ansible.builtin.copy:
        content: "standard\n"
        dest: "{{ path }}"
        mode: "0600"
YML
git -C "$PACK" init -q -b main
git -C "$PACK" add -A
git -C "$PACK" -c user.name=demo -c user.email=demo@example.invalid commit -q -m "a play"
call POST "$P/repositories" 201 "{\"name\": \"pack\", \"url\": \"$PACK\"}"
call POST "$P/servers" 201 '{"name": "this-machine", "connection": "local", "groups": ["web"]}'
export SERVER; SERVER=$(json 'd["id"]')
MARKER="$WORK/marker"
call POST "$P/tasks" 201 "{\"repository_id\": 1, \"playbook\": \"playbooks/marker.yml\", \"name\": \"Marker file\", \"changes_servers\": true, \"fields\": [{\"variable\": \"path\", \"label\": \"Path\", \"kind\": \"text\", \"default\": \"$MARKER\"}]}"
export TASK; TASK=$(json 'd["id"]')
check 'd["standard"] == False' "a new task is a standard"
echo "task $TASK on server $SERVER"

say "a task with no pins cannot be a standard"
refused PUT "$P/tasks/$TASK/standard" 422 standard_needs_pins '{"standard": true}'
echo "refused: standard_needs_pins"

say "pinned, then marked: no new version"
call PUT "$P/tasks/$TASK/pins" 200 '{"pins": [{"environment_id": 1, "group_name": "web"}]}'
call PUT "$P/tasks/$TASK/standard" 200 '{"standard": true}'
check 'd["standard"] == True and d["version"] == 1' "marking gave standard $(json 'd["standard"]'), version $(json 'd["version"]')"
call GET "$P/events" 200
check 'any(e["action"] == "task.standard_updated" and e["changes"]["standard"] == [False, True] for e in d["events"])' "no task.standard_updated in the trail"
echo "standard, version 1, recorded in the trail"

say "not checked"
cell
check 'd["cells"][0]["state"] == "not_checked" and d["cells"][0]["run_id"] is None' "before any run: $(json 'd["cells"][0]')"
check 'd["standards"][0]["totals"]["not_checked"] == 1 and d["servers"][0]["name"] == "this-machine"' "totals or servers are wrong"
echo "not_checked"

say "check: a dry run that would change the file"
run true
[ ! -e "$MARKER" ] || fail "the dry run wrote the marker"
cell
check 'd["cells"][0]["state"] == "differs" and d["cells"][0]["changes"] == 1 and d["cells"][0]["dry_run"] and d["cells"][0]["run_id"] == int(E["RUN"])' "after the check: $(json 'd["cells"][0]')"
echo "differs, 1 change, run $RUN"

say "bring to standard: a real run"
run false
[ -f "$MARKER" ] || fail "the real run did not write the marker"
cell
check 'd["cells"][0]["state"] == "meets" and not d["cells"][0]["dry_run"]' "after the real run: $(json 'd["cells"][0]')"
echo "meets, from the real run"

say "check again: nothing to change"
run true
cell
check 'd["cells"][0]["state"] == "meets" and d["cells"][0]["changes"] == 0 and d["cells"][0]["dry_run"] and not d["cells"][0]["stale"]' "after the second check: $(json 'd["cells"][0]')"
echo "meets, checked by a dry run"

say "no repository was written to"
[ -z "$(git -C "$PACK" status --porcelain)" ] || fail "$PACK has changes"
echo "ok"

kill "$PID" && wait "$PID" 2>/dev/null || true
PID=""
printf '\nDEMO STANDARDS PASSED\n'

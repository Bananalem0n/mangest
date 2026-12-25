#!/usr/bin/env bash
# Slice 3, end to end, through the API only: a task made in mangest and its
# versions, running it with a form, filling from a past run, handing it to a
# group, task files read from a repository, the servers a playbook targets,
# and a run whose inventory file is in another repository of the project.
#
# scripts/demo-slice-3.sh [STAGE]   runs the stages up to and including
# STAGE: tasks, run, groups, files, targets, other. Default: other (all).
#
# MANGEST_BIN=/path/to/mangest scripts/demo-slice-3.sh   tests an existing
# binary instead of building one.
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT=$PWD

STAGES="tasks run groups files targets other"
LAST=${1:-other}
case " $STAGES " in
  *" $LAST "*) ;;
  *) echo "usage: $0 [tasks|run|groups|files|targets|other]"; exit 2 ;;
esac
want() {
  for s in $STAGES; do
    [ "$s" = "$1" ] && return 0
    [ "$s" = "$LAST" ] && return 1
  done
  return 1
}

for tool in git ansible-playbook ansible-inventory curl python3; do
  command -v "$tool" >/dev/null || { echo "FAIL: $tool is not on PATH"; exit 1; }
done

WORK=$(mktemp -d "${TMPDIR:-/tmp}/mangest-demo3.XXXXXX")
PID=""
cleanup() {
  status=$?
  if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  if [ "$status" -ne 0 ] && [ -f "$WORK/mangest.log" ]; then
    echo "--- last lines of the mangest log"
    tail -n 40 "$WORK/mangest.log" || true
  fi
  rm -rf "$WORK"
  exit "$status"
}
trap cleanup EXIT

say() { printf '\n== %s\n' "$1"; }
fail() { echo "FAIL: $1"; [ -f "$WORK/resp.json" ] && { cat "$WORK/resp.json"; echo; }; exit 1; }

# json EXPR: print the value of a Python expression over the parsed JSON of
# the last response, bound to the name d. Only ids taken with id_of and
# commit hashes from git are put into EXPR, so eval never runs text that
# came from a response.
json() {
  python3 - "$WORK/resp.json" "$1" <<'PY'
import json, sys
with open(sys.argv[1]) as f:
    d = json.load(f)
v = eval(sys.argv[2], {"d": d})
if isinstance(v, bool):
    print("true" if v else "false")
elif v is None:
    print("null")
else:
    print(v)
PY
}

id_of() {
  v=$(json "$1")
  case "$v" in
    ''|*[!0-9]*) fail "expected a numeric id, got: $v" ;;
  esac
  printf '%s\n' "$v"
}

# call METHOD PATH EXPECTED_STATUS [JSON_BODY]: the response body lands in
# $WORK/resp.json.
call() {
  method=$1; path=$2; expected=$3; body=${4:-}
  if [ -n "$body" ]; then
    code=$(curl -sS -o "$WORK/resp.json" -w '%{http_code}' -X "$method" \
      -H 'Content-Type: application/json' --data "$body" "$BASE$path")
  else
    code=$(curl -sS -o "$WORK/resp.json" -w '%{http_code}' -X "$method" "$BASE$path")
  fi
  if [ "$code" != "$expected" ]; then
    echo "FAIL: $method $path answered $code, expected $expected"
    cat "$WORK/resp.json" 2>/dev/null || true
    echo
    exit 1
  fi
}

check() {
  [ "$(json "$1")" = "true" ] || fail "$2"
}

refused() {
  call "$1" "$2" "$3" "${5:-}"
  [ "$(json 'd["error"]["code"]')" = "$4" ] || fail "$1 $2 was refused with another code than $4"
}

wait_run() {
  status=running
  for _ in $(seq 1 240); do
    call GET "$1/$2" 200
    status=$(json 'd["status"]')
    [ "$status" = "running" ] || break
    sleep 0.5
  done
  if [ "$status" != "$3" ]; then
    cat "$WORK/resp.json"; echo
    echo "--- run output"
    curl -sS "$BASE$1/$2/output?format=text" || true
    fail "run $2 ended as $status, expected $3"
  fi
}

download() {
  curl -fsS "$BASE$1/$2/artifacts/$3"
}

commit_all() {
  git -C "$1" add -A
  git -C "$1" -c user.name=demo -c user.email=demo@example.invalid commit -q -m "$2"
}

say "build"
if [ -n "${MANGEST_BIN:-}" ]; then
  BIN=$MANGEST_BIN
  echo "using $BIN"
else
  BIN="$WORK/mangest"
  go build -o "$BIN" ./cmd/mangest
  echo "built"
fi

say "prepare the sample repositories"
PACK="$WORK/sample-repo-3"
cp -R "$ROOT/examples/sample-repo-3" "$PACK"
git -C "$PACK" init -q -b main
commit_all "$PACK" "a task pack"
INV="$WORK/sample-repo-2"
cp -R "$ROOT/examples/sample-repo-2" "$INV"
git -C "$INV" init -q -b main
commit_all "$INV" "playbooks and an inventory"
echo "pack at $(git -C "$PACK" rev-parse HEAD), inventory at $(git -C "$INV" rev-parse HEAD)"

say "start mangest"
PORT=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
BASE="http://127.0.0.1:$PORT/api"
"$BIN" --listen "127.0.0.1:$PORT" --data "$WORK/data" >"$WORK/mangest.log" 2>&1 &
PID=$!
up=""
for _ in $(seq 1 50); do
  if curl -fsS -o "$WORK/resp.json" "$BASE/health" 2>/dev/null; then up=1; break; fi
  kill -0 "$PID" 2>/dev/null || fail "mangest exited during start"
  sleep 0.2
done
[ -n "$up" ] || fail "mangest did not answer on $BASE/health within 10 seconds"
echo "up on port $PORT"

P=/projects/1
call POST "$P/servers" 201 '{"name": "this-machine", "connection": "local", "groups": ["web"]}'
LOCAL_ID=$(id_of 'd["id"]')
call POST "$P/servers" 201 '{"name": "other-local", "connection": "local", "groups": ["db"]}'
OTHER_ID=$(id_of 'd["id"]')
call POST "$P/repositories" 201 "{\"name\": \"pack\", \"url\": \"$PACK\"}"
PACK_ID=$(id_of 'd["id"]')
check 'd["task_files"] is False' "a new repository should not use task files"

# ---------------------------------------------------------------- tasks
say "tasks: make a task in mangest"
TASK_BODY="{\"repository_id\": $PACK_ID, \"playbook\": \"playbooks/show-values.yml\", \"name\": \"Show values\", \"changes_servers\": false, \"timeout_seconds\": 600,
  \"fields\": [{\"variable\": \"message\", \"label\": \"Message\", \"kind\": \"text\", \"required\": true},
               {\"variable\": \"lines\", \"label\": \"Lines\", \"kind\": \"number\", \"default\": 500},
               {\"variable\": \"level\", \"label\": \"Level\", \"kind\": \"choice\", \"choices\": [\"info\", \"debug\"], \"default\": \"info\"}]}"
call POST "$P/tasks" 201 "$TASK_BODY"
TASK_ID=$(id_of 'd["id"]')
check 'd["slug"] == "show-values" and d["version"] == 1 and d["origin"] == "app" and d["playbook_status"] == "present" and d["playbook_hosts"] == ["all"]' "the new task is not version 1 of an app task with its playbook present"
check 'd["may_run"] is True and d["run_access"] == "operators" and d["groups"] == []' "the owner may not run the new task"
refused POST "$P/tasks" 409 slug_taken "$TASK_BODY"
refused POST "$P/tasks" 422 playbook_not_found "{\"repository_id\": $PACK_ID, \"playbook\": \"playbooks/nope.yml\", \"name\": \"Nope\"}"
refused POST "$P/tasks" 422 validation_error "{\"repository_id\": $PACK_ID, \"playbook\": \"playbooks/show-values.yml\", \"name\": \"Bad\", \"fields\": [{\"variable\": \"ansible_user\", \"label\": \"x\", \"kind\": \"text\"}]}"
check 'd["error"]["details"]["field"] == "fields.0.variable"' "the refused field is not named"
echo "task $TASK_ID"

say "tasks: edit, a conflicting edit, and restore"
call PATCH "$P/tasks/$TASK_ID" 200 '{"base_version": 1, "name": "Show the values", "note": "clearer name"}'
check 'd["version"] == 2 and d["name"] == "Show the values"' "the edit did not make version 2"
refused PATCH "$P/tasks/$TASK_ID" 409 task_changed '{"base_version": 1, "summary": "late edit"}'
check 'd["error"]["details"]["version"] == 2' "task_changed does not give the current version"
call GET "$P/tasks/$TASK_ID/versions/2" 200
check 'd["changes"] == {"name": ["Show values", "Show the values"]} and d["note"] == "clearer name" and d["saved_by"] == "admin"' "version 2 does not show what changed"
call POST "$P/tasks/$TASK_ID/versions/1/restore" 200 '{"base_version": 2}'
check 'd["version"] == 3 and d["name"] == "Show values"' "restore did not make version 3 with version 1's name"
call GET "$P/tasks/$TASK_ID/versions" 200
check '[(v["version"], v["note"]) for v in d["versions"]] == [(3, "Restored version 1"), (2, "clearer name"), (1, "")]' "the versions are not newest first with their notes"
call GET "$P/events?limit=500" 200
check '[e["action"] for e in d["events"] if e["subject_type"] == "task"][:3] == ["task.restored", "task.updated", "task.created"]' "the task's changes are not in the trail"
echo "three versions, none rewritten"

# ---------------------------------------------------------------- run
if want run; then
  say "run: run the task with a value, the defaults fill the rest"
  RUN_BODY="{\"values\": {\"message\": \"hello\"}, \"server_ids\": [$LOCAL_ID]}"
  call POST "$P/tasks/$TASK_ID/runs" 202 "$RUN_BODY"
  RUN_ID=$(id_of 'd["id"]')
  wait_run "$P/runs" "$RUN_ID" succeeded
  check "d[\"task_id\"] == $TASK_ID and d[\"task_name\"] == \"Show values\" and d[\"task_version\"] == 3 and d[\"timeout_seconds\"] == 600" "the run does not record the task and its version"
  check 'd["arguments"] == {"message": "hello", "lines": 500, "level": "info"}' "the run's arguments are not the values with defaults filled in"
  [ "$(download "$P/runs" "$RUN_ID" this-machine.txt)" = "hello|500|info" ] || fail "the playbook did not get the values"
  refused POST "$P/tasks/$TASK_ID/runs" 422 validation_error "{\"values\": {\"message\": \"x\", \"level\": \"loud\"}, \"server_ids\": [$LOCAL_ID]}"
  check 'd["error"]["details"]["field"] == "values.level"' "the bad choice is not named"
  refused POST "$P/tasks/$TASK_ID/runs" 422 validation_error "{\"values\": {\"other\": 1, \"message\": \"x\"}, \"server_ids\": [$LOCAL_ID]}"
  refused POST "$P/tasks/$TASK_ID/runs" 422 validation_error "{\"values\": {}, \"server_ids\": [$LOCAL_ID]}"
  check 'd["error"]["details"]["field"] == "values.message"' "the missing required value is not named"
  echo "run $RUN_ID got hello|500|info"

  say "run: a task that only reads needs no confirmation on a protected environment"
  call GET "$P/environments" 200
  ENV1=$(id_of 'd["environments"][0]["id"]')
  call PATCH "$P/environments/$ENV1" 200 '{"protected": true}'
  call POST "$P/tasks/$TASK_ID/runs" 202 "{\"values\": {\"message\": \"read only\"}, \"server_ids\": [$LOCAL_ID]}"
  wait_run "$P/runs" "$(json 'd["id"]')" succeeded
  call PATCH "$P/tasks/$TASK_ID" 200 '{"base_version": 3, "changes_servers": true}'
  refused POST "$P/tasks/$TASK_ID/runs" 422 confirmation_needed "{\"values\": {\"message\": \"x\"}, \"server_ids\": [$LOCAL_ID]}"
  call PATCH "$P/environments/$ENV1" 200 '{"protected": false}'
  echo "ok"

  say "run: fill the dialog from the past week's runs"
  call GET "$P/tasks/$TASK_ID/recent-runs" 200
  check "len(d[\"runs\"]) == 2 and d[\"runs\"][0][\"values\"] == {\"message\": \"read only\", \"lines\": 500, \"level\": \"info\"} and d[\"runs\"][1][\"run_id\"] == $RUN_ID" "the recent runs are not the two runs, newest first"
  check "d[\"runs\"][0][\"server_ids\"] == [$LOCAL_ID] and d[\"runs\"][0][\"dropped_servers\"] == [] and d[\"runs\"][0][\"dropped_values\"] == []" "the recent run does not give its servers"
  call GET "$P/runs?task_id=$TASK_ID" 200
  check 'len(d["runs"]) == 2' "the run list does not filter by task"
  echo "two runs to fill from"

  say "run: archive the task, and it cannot run"
  call POST "$P/tasks/$TASK_ID/archive" 200
  check 'd["archived_at"] is not None' "the task was not archived"
  refused POST "$P/tasks/$TASK_ID/runs" 409 task_archived "$RUN_BODY"
  call GET "$P/tasks" 200
  check "not any(t[\"id\"] == $TASK_ID for t in d[\"tasks\"])" "an archived task is still listed"
  call POST "$P/tasks/$TASK_ID/unarchive" 200
  echo "ok"
fi

# ---------------------------------------------------------------- groups
if want groups; then
  say "groups: keep the task for a group"
  call POST /groups 201 '{"name": "Support desk"}'
  GROUP_ID=$(id_of 'd["id"]')
  refused PUT "$P/tasks/$TASK_ID/access" 422 group_not_in_project "{\"run_access\": \"groups\", \"group_ids\": [$GROUP_ID]}"
  call PUT "$P/groups/$GROUP_ID" 200 '{"role": "viewer"}'
  call PUT "$P/tasks/$TASK_ID/access" 200 "{\"run_access\": \"groups\", \"group_ids\": [$GROUP_ID]}"
  check "d[\"run_access\"] == \"groups\" and [g[\"id\"] for g in d[\"groups\"]] == [$GROUP_ID] and d[\"version\"] == 4" "the task is not kept for the group, or access made a version"
  call GET "$P/events?limit=500" 200
  check "any(e[\"action\"] == \"task.access_changed\" and e[\"changes\"] == {\"run_access\": [\"operators\", \"groups\"], \"groups\": [[], [$GROUP_ID]]} for e in d[\"events\"])" "the access change is not in the trail"
  call DELETE "$P/groups/$GROUP_ID" 204
  call GET "$P/tasks/$TASK_ID" 200
  check 'd["groups"] == []' "taking the group out of the project did not take the task from it"
  call PUT "$P/tasks/$TASK_ID/access" 200 '{"run_access": "operators", "group_ids": []}'
  echo "ok"
fi

# ---------------------------------------------------------------- files
if want files; then
  say "files: switch task files on for the pack"
  call PATCH "$P/repositories/$PACK_ID" 200 '{"task_files": true}'
  check 'd["task_files"] is True and d["task_changes"]["skipped"][0]["path"] == ".mangest/tasks/show-values.yml" and d["task_changes"]["added"] == []' "the file whose slug an app task has was not skipped"
  python3 - "$PACK/.mangest/tasks" <<'PY'
import os, sys
d = sys.argv[1]
os.rename(os.path.join(d, "show-values.yml"), os.path.join(d, "values-from-file.yml"))
PY
  commit_all "$PACK" "rename the task file"
  call POST "$P/repositories/$PACK_ID/sync" 200
  check 'd["task_changes"]["added"] == ["values-from-file"]' "the renamed file did not add a task"
  call GET "$P/tasks" 200
  FILE_TASK=$(id_of '[t["id"] for t in d["tasks"] if t["slug"] == "values-from-file"][0]')
  call GET "$P/tasks/$FILE_TASK" 200
  check 'd["origin"] == "file" and d["source_path"] == ".mangest/tasks/values-from-file.yml" and d["version"] == 1 and d["created_by_user_id"] is None' "the file task is not shown as read from its file"
  refused PATCH "$P/tasks/$FILE_TASK" 409 task_from_file '{"base_version": 1, "name": "x"}'

  say "files: change the file, sync, a new version"
  python3 - "$PACK/.mangest/tasks/values-from-file.yml" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()
open(p, "w").write(s.replace("timeout_seconds: 600", "timeout_seconds: 900"))
PY
  commit_all "$PACK" "longer time limit"
  PACK_HEAD=$(git -C "$PACK" rev-parse HEAD)
  call POST "$P/repositories/$PACK_ID/sync" 200
  check 'd["task_changes"]["updated"] == ["values-from-file"]' "the changed file did not update its task"
  call GET "$P/tasks/$FILE_TASK/versions" 200
  # Read by mangest, saved by the person whose sync read it (D12, F4 of the
  # second review, docs/api-slice-7.md "Who saved the version").
  check "d[\"versions\"][0][\"version\"] == 2 and d[\"versions\"][0][\"source_commit\"] == \"$PACK_HEAD\" and d[\"versions\"][0][\"saved_by\"] == \"admin\"" "version 2 does not record the commit, or who synced it"

  say "files: break the file, the last good version stays"
  printf 'name: Broken\nnmae: typo\nplaybook: playbooks/show-values.yml\n' > "$PACK/.mangest/tasks/values-from-file.yml"
  commit_all "$PACK" "a typo"
  call POST "$P/repositories/$PACK_ID/sync" 200
  check 'd["task_changes"]["unreadable"][0]["path"] == ".mangest/tasks/values-from-file.yml"' "the broken file is not reported"
  call GET "$P/tasks/$FILE_TASK" 200
  check 'd["version"] == 2 and d["timeout_seconds"] == 900 and "nmae" in d["source_error"]' "the broken file changed the task, or its error does not name the key"

  say "files: copy the file task into mangest, then remove the file"
  call POST "$P/tasks/$FILE_TASK/copy" 201 '{}'
  check 'd["origin"] == "app" and d["slug"] == "values-from-file-copy" and d["version"] == 1' "the copy is not a new app task"
  git -C "$PACK" rm -q .mangest/tasks/values-from-file.yml
  git -C "$PACK" -c user.name=demo -c user.email=demo@example.invalid commit -q -m "no more task file"
  call POST "$P/repositories/$PACK_ID/sync" 200
  check 'd["task_changes"]["archived"] == ["values-from-file"]' "removing the file did not archive its task"
  call GET "$P/tasks/$FILE_TASK/file" 200
  echo "the file task came, changed, broke and went"
fi

# ---------------------------------------------------------------- targets
if want targets; then
  say "targets: which servers a playbook targets"
  call POST "$P/repositories" 201 "{\"name\": \"inventory\", \"url\": \"$INV\"}"
  INV_ID=$(id_of 'd["id"]')
  call POST "$P/inventory-sources" 201 "{\"repository_id\": $INV_ID, \"path\": \"inventories/lab.ini\", \"environment_id\": 1}"
  call GET "$P/servers?origin=inventory" 200
  WEB1=$(id_of '[s["id"] for s in d["servers"] if s["name"] == "web-1"][0]')
  DB1=$(id_of '[s["id"] for s in d["servers"] if s["name"] == "db-1"][0]')
  call POST "$P/tasks" 201 "{\"repository_id\": $PACK_ID, \"playbook\": \"playbooks/web-only.yml\", \"name\": \"Check web\"}"
  WEB_TASK=$(id_of 'd["id"]')
  call GET "$P/tasks/$WEB_TASK/targets" 200
  check "{s[\"name\"]: s[\"targeted\"] for s in d[\"servers\"]} == {\"this-machine\": True, \"other-local\": False, \"web-1\": True, \"web-2\": True, \"db-1\": False}" "the targeted servers are not the web servers"
  check 'd["notes"] == []' "there are notes for a playbook mangest can read"
  call POST "$P/tasks" 201 "{\"repository_id\": $PACK_ID, \"playbook\": \"playbooks/by-variable.yml\", \"name\": \"By variable\"}"
  call GET "$P/tasks/$(id_of 'd["id"]')/targets" 200
  check 'all(s["targeted"] is None for s in d["servers"]) and len(d["notes"]) >= 1' "a variable hosts line should leave every server unknown, with a note"
  echo "ok"
fi

# ---------------------------------------------------------------- other
if want other; then
  say "other: a pack playbook on servers from the other repository's file"
  call POST "$P/tasks" 201 "{\"repository_id\": $PACK_ID, \"playbook\": \"playbooks/show-greeting.yml\", \"name\": \"Greeting\", \"changes_servers\": false}"
  GREET=$(id_of 'd["id"]')
  call POST "$P/tasks/$GREET/runs" 202 "{\"server_ids\": [$WEB1, $DB1]}"
  RUN_ID=$(id_of 'd["id"]')
  wait_run "$P/runs" "$RUN_ID" succeeded
  check "d[\"inventory_repository_id\"] == $INV_ID and d[\"inventory_commit\"] == \"$(git -C "$INV" rev-parse HEAD)\" and d[\"inventory_path\"] == \"inventories/lab.ini\"" "the run does not record the other repository and its commit"
  [ "$(download "$P/runs" "$RUN_ID" web-1.txt)" = "from-the-repo-group-vars" ] || fail "web-1 did not get the group_vars beside the other repository's file"
  [ "$(download "$P/runs" "$RUN_ID" db-1.txt)" = "none" ] || fail "db-1 got a variable of the web group"
  echo "run $RUN_ID used the inventory of repository $INV_ID"
fi

say "no repository was written to"
for r in "$PACK" "$INV"; do
  [ -z "$(git -C "$r" status --porcelain)" ] || fail "$r has changes"
  [ "$(git -C "$r" for-each-ref | wc -l | tr -d ' ')" = "1" ] || fail "$r has new refs"
done
echo "ok"

printf '\nDEMO 3 PASSED (%s)\n' "$LAST"

#!/usr/bin/env bash
# Slice 2, end to end, through the API only: a dry run that says what it
# really did, projects and their wall, servers that follow an inventory
# file, runs that use that file, and access through a group.
# Frozen. Building agents run this script and may not change it.
#
# scripts/demo-slice-2.sh [STAGE]   runs the stages up to and including
# STAGE: dry, projects, follow, run, access. Default: access (all of them).
#
# MANGEST_BIN=/path/to/mangest scripts/demo-slice-2.sh   tests an existing
# binary instead of building one.
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT=$PWD

STAGES="dry projects follow run access"
LAST=${1:-access}
case " $STAGES " in
  *" $LAST "*) ;;
  *) echo "usage: $0 [dry|projects|follow|run|access]"; exit 2 ;;
esac
# want STAGE: true when STAGE is at or before the last stage asked for.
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

WORK=$(mktemp -d "${TMPDIR:-/tmp}/mangest-demo2.XXXXXX")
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
# the last response, bound to the name d. Booleans print as true/false.
# EXPR is written in this script. The only values put into it are ids taken
# with id_of, which accepts digits only, and a commit hash from git, so eval
# never runs text that came from a response.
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

# id_of EXPR: like json, for an id. Fails unless the value is a whole number.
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

# check EXPR MESSAGE: fail with MESSAGE unless EXPR is true for the last
# response.
check() {
  [ "$(json "$1")" = "true" ] || fail "$2"
}

# refused METHOD PATH STATUS CODE [JSON_BODY]: the call must be refused with
# that HTTP status and that error code.
refused() {
  call "$1" "$2" "$3" "${5:-}"
  [ "$(json 'd["error"]["code"]')" = "$4" ] || fail "$1 $2 was refused with another code than $4"
}

# wait_run RUNS_PATH ID EXPECTED: wait for the run to end, and fail unless
# it ended as EXPECTED. The run object is the last response afterwards.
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

# download RUNS_PATH ID NAME: print an artifact's contents.
download() {
  curl -fsS "$BASE$1/$2/artifacts/$3"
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

say "prepare the sample repository"
SRC="$WORK/sample-repo-2"
cp -R "$ROOT/examples/sample-repo-2" "$SRC"
git -C "$SRC" init -q -b main
git -C "$SRC" add -A
git -C "$SRC" -c user.name=demo -c user.email=demo@example.invalid commit -q -m "sample playbooks and inventory"
REPO_HEAD=$(git -C "$SRC" rev-parse HEAD)
echo "repository at $REPO_HEAD"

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

# ---------------------------------------------------------------- dry
say "dry: a server added by hand and the repository, through the slice-1 paths"
call POST /servers 201 '{"name": "this-machine", "connection": "local", "groups": ["demo"]}'
MANUAL_ID=$(id_of 'd["id"]')
check 'd["test"]["status"] == "passed"' "the connection test did not pass"
call POST /repositories 201 "{\"name\": \"sample\", \"url\": \"$SRC\"}"
REPO_ID=$(id_of 'd["id"]')
echo "server $MANUAL_ID, repository $REPO_ID"

say "dry: a dry run of a playbook that switches dry-run mode off"
call POST /runs 202 "{\"repository_id\": $REPO_ID, \"playbook\": \"playbooks/not-so-dry.yml\", \"server_ids\": [$MANUAL_ID], \"dry_run\": true}"
RUN_ID=$(id_of 'd["id"]')
wait_run /runs "$RUN_ID" succeeded
check 'd["ran_for_real"] == ["Write a file even in a dry run"]' "ran_for_real does not name the one task that ran for real"
check 'any(n.startswith("Not a full dry run:") for n in d["notes"])' "no note starts with: Not a full dry run:"
check 'not any("nothing was changed" in n for n in d["notes"])' "a note still says nothing was changed"
call GET "/runs/$RUN_ID/artifacts" 200
check '[a["path"] for a in d["artifacts"]] == ["forced.txt"]' "expected exactly the artifact forced.txt"
echo "run $RUN_ID: the note and ran_for_real say one task ran for real"

say "dry: a dry run of a playbook that stays dry"
call POST /runs 202 "{\"repository_id\": $REPO_ID, \"playbook\": \"playbooks/show-greeting.yml\", \"server_ids\": [$MANUAL_ID], \"dry_run\": true}"
RUN_ID=$(id_of 'd["id"]')
wait_run /runs "$RUN_ID" succeeded
check 'd["ran_for_real"] == []' "ran_for_real is not empty for a dry playbook"
check 'd["notes"][0].startswith("Dry run: every task ran in dry-run mode.")' "the dry-run note is not the one in the contract"
call GET "/runs/$RUN_ID/artifacts" 200
check 'd["artifacts"] == []' "a dry run of a dry playbook left an artifact"
echo "run $RUN_ID: nothing ran for real"

# ---------------------------------------------------------------- projects
if want projects; then
  say "projects: who is asking, and the default project"
  call GET /me 200
  check 'd["user"]["id"] == 1 and d["user"]["is_owner"] is True' "the acting person is not the owner"
  check 'd["projects"][0]["slug"] == "default" and d["projects"][0]["role"] == "admin"' "the default project is not listed for the owner"
  call GET /projects/1/environments 200
  check '[(e["name"], e["protected"]) for e in d["environments"]] == [("default", False)]' "project 1 should have one unprotected environment, default"
  ENV1=$(id_of 'd["environments"][0]["id"]')
  call GET "/projects/1/servers/$MANUAL_ID" 200
  check 'd["origin"] == "manual" and d["environment"]["name"] == "default" and d["status"] == "ready" and d["in_inventory"] is True' "the slice-1 server is not shown as a ready, manual server in default"

  say "projects: a second project, and the wall between the two"
  call POST /projects 201 '{"name": "Second site"}'
  P2=$(id_of 'd["id"]')
  check 'd["slug"] == "second-site" and d["role"] == "admin"' "the new project has the wrong slug or role"
  call GET "/projects/$P2/environments" 200
  check '[(e["name"], e["protected"]) for e in d["environments"]] == [("default", False)]' "a new project should start with one unprotected environment, default"
  check_env='{"name": "  Client A, live (EU) ", "protected": true}'
  call POST "/projects/$P2/environments" 201 "$check_env"
  ENV2=$(id_of 'd["id"]')
  check 'd["name"] == "Client A, live (EU)" and d["protected"] is True' "an environment could not be given a free name"
  refused POST "/projects/$P2/environments" 409 name_taken '{"name": "client a, LIVE (eu)"}'
  call POST /projects/1/environments 201 '{"name": "Client A, live (EU)"}'
  call DELETE "/projects/1/environments/$(id_of 'd["id"]')" 204
  call DELETE "/projects/$P2/environments/$ENV2" 204
  call GET "/projects/$P2/servers" 200
  check 'd["servers"] == []' "the new project lists servers of another project"
  refused GET "/projects/$P2/servers/$MANUAL_ID" 404 server_not_found
  refused GET "/projects/$P2/repositories/$REPO_ID" 404 repository_not_found
  refused GET /projects/999999 404 project_not_found
  echo "project $P2 sees nothing of project 1"
fi

# ---------------------------------------------------------------- follow
if want follow; then
  say "follow: what the inventory file would give"
  call GET "/projects/1/repositories/$REPO_ID/inventory?path=inventories/lab.ini" 200
  check 'sorted(h["name"] for h in d["hosts"]) == ["db-1", "web-1", "web-2"]' "the preview does not list the file's three hosts"

  say "follow: follow the file"
  call POST /projects/1/inventory-sources 201 "{\"repository_id\": $REPO_ID, \"path\": \"inventories/lab.ini\", \"environment_id\": $ENV1}"
  SOURCE_ID=$(id_of 'd["id"]')
  check 'd["status"] == "read" and d["server_count"] == 3 and d["skipped"] == []' "the file was not read as three servers"
  refused POST /projects/1/inventory-sources 409 inventory_followed "{\"repository_id\": $REPO_ID, \"path\": \"inventories/lab.ini\", \"environment_id\": $ENV1}"
  tested=""
  for _ in $(seq 1 180); do
    call GET "/projects/1/servers?origin=inventory" 200
    if [ "$(json 'all(s["status"] != "not_tested" for s in d["servers"])')" = "true" ]; then tested=1; break; fi
    sleep 0.5
  done
  [ -n "$tested" ] || fail "the servers from the file were not tested within 90 seconds"
  check 'sorted(s["name"] for s in d["servers"]) == ["db-1", "web-1", "web-2"]' "the project does not have the file's three servers"
  check 'all(s["status"] == "ready" and s["connection"] == "local" and s["inventory_source_id"] is not None for s in d["servers"])' "a server from the file is not ready"
  check '[s["groups"] for s in d["servers"] if s["name"] == "web-1"] == [["lab", "web"]]' "web-1 does not have the groups lab and web"
  WEB1=$(id_of '[s["id"] for s in d["servers"] if s["name"] == "web-1"][0]')
  WEB2=$(id_of '[s["id"] for s in d["servers"] if s["name"] == "web-2"][0]')
  DB1=$(id_of '[s["id"] for s in d["servers"] if s["name"] == "db-1"][0]')
  refused DELETE "/projects/1/servers/$WEB1" 409 server_from_inventory
  echo "three servers, all ready"

  say "follow: change the file, sync, and the list follows"
  python3 - "$SRC/inventories/lab.ini" <<'PY'
import sys
p = sys.argv[1]
s = open(p).read()
assert s.count("web-2\n") == 1
open(p, "w").write(s.replace("web-2\n", "web-3\n"))
PY
  git -C "$SRC" -c user.name=demo -c user.email=demo@example.invalid commit -q -am "web-2 out, web-3 in"
  REPO_HEAD=$(git -C "$SRC" rev-parse HEAD)
  call POST "/projects/1/repositories/$REPO_ID/sync" 200
  check "d[\"commit\"] == \"$REPO_HEAD\"" "the sync did not reach the new commit"
  check 'len(d["inventory_changes"]) == 1 and d["inventory_changes"][0]["added"] == ["web-3"] and d["inventory_changes"][0]["removed"] == ["web-2"] and d["inventory_changes"][0]["updated"] == []' "the sync did not report web-3 added and web-2 removed"
  call GET "/projects/1/servers?in_inventory=false" 200
  check '[s["name"] for s in d["servers"]] == ["web-2"] and d["servers"][0]["left_inventory_at"] is not None' "web-2 is not marked as no longer in the file"
  call GET "/projects/1/inventory-sources/$SOURCE_ID" 200
  check "d[\"server_count\"] == 3 and d[\"read_commit\"] == \"$REPO_HEAD\"" "the followed file does not count three servers at the new commit"
  call GET "/projects/1/events?limit=500" 200
  check 'any(e["action"] == "server.left_inventory" and e["subject_name"] == "web-2" and e["actor"] == "mangest" and e["actor_user_id"] is None for e in d["events"])' "no event records that web-2 left the file"
  echo "web-3 was added, web-2 is kept but out of the file"
fi

# ---------------------------------------------------------------- run
if want run; then
  RUNS=/projects/1/runs
  say "run: on two servers from the file, with the repository's own group_vars"
  call POST "$RUNS" 202 "{\"repository_id\": $REPO_ID, \"playbook\": \"playbooks/show-greeting.yml\", \"server_ids\": [$WEB1, $DB1]}"
  RUN_ID=$(id_of 'd["id"]')
  wait_run "$RUNS" "$RUN_ID" succeeded
  check 'd["inventory_path"] == "inventories/lab.ini" and d["project_id"] == 1 and d["started_by_user_id"] == 1' "the run does not record the file it used"
  check '[(r["server_name"], r["environment"]) for r in d["results"]] == [("web-1", "default"), ("db-1", "default")]' "the results do not name the two servers and their environment"
  call GET "$RUNS/$RUN_ID/artifacts" 200
  check '[a["path"] for a in d["artifacts"]] == ["db-1.txt", "web-1.txt"]' "expected one artifact for each of the two chosen servers, and none for web-3"
  [ "$(download "$RUNS" "$RUN_ID" web-1.txt)" = "from-the-repo-group-vars" ] || fail "web-1 did not get the variable from the group_vars beside the inventory file"
  [ "$(download "$RUNS" "$RUN_ID" db-1.txt)" = "none" ] || fail "db-1 got a variable that belongs to the web group"
  echo "run $RUN_ID: web-1 got its group's variable, db-1 did not, web-3 was left alone"

  say "run: servers that cannot be picked"
  refused POST "$RUNS" 422 server_not_in_inventory "{\"repository_id\": $REPO_ID, \"playbook\": \"playbooks/ping.yml\", \"server_ids\": [$WEB2]}"
  refused POST "$RUNS" 422 mixed_servers "{\"repository_id\": $REPO_ID, \"playbook\": \"playbooks/ping.yml\", \"server_ids\": [$WEB1, $MANUAL_ID]}"
  echo "refused: a server that left the file, and a mix of file and hand-added servers"

  say "run: a protected environment needs the confirmation"
  call PATCH "/projects/1/environments/$ENV1" 200 '{"protected": true}'
  refused POST "$RUNS" 422 confirmation_needed "{\"repository_id\": $REPO_ID, \"playbook\": \"playbooks/ping.yml\", \"server_ids\": [$WEB1]}"
  check 'd["error"]["details"]["environments"] == ["default"]' "the refusal does not name the protected environment"
  call POST "$RUNS" 202 "{\"repository_id\": $REPO_ID, \"playbook\": \"playbooks/ping.yml\", \"server_ids\": [$WEB1], \"dry_run\": true}"
  wait_run "$RUNS" "$(json 'd["id"]')" succeeded
  call POST "$RUNS" 202 "{\"repository_id\": $REPO_ID, \"playbook\": \"playbooks/ping.yml\", \"server_ids\": [$WEB1], \"confirm_protected\": true}"
  wait_run "$RUNS" "$(json 'd["id"]')" succeeded
  check 'd["confirmed_protected"] is True' "the run does not record the confirmation"
  call PATCH "/projects/1/environments/$ENV1" 200 '{"protected": false}'
  echo "refused without the confirmation, allowed as a dry run, allowed with it"
fi

# ---------------------------------------------------------------- access
if want access; then
  say "access: a person, a group, and the group's role in a project"
  call POST /users 201 '{"email": "Sari@Example.test", "display_name": "Sari Dewi"}'
  USER_ID=$(id_of 'd["id"]')
  check 'd["email"] == "sari@example.test" and d["is_owner"] is False' "the new user is not stored as expected"
  call POST /groups 201 '{"name": "Field technicians"}'
  GROUP_ID=$(id_of 'd["id"]')
  check 'd["slug"] == "field-technicians" and d["members"] == [] and d["projects"] == []' "the new group is not empty"
  call PUT "/groups/$GROUP_ID/members/$USER_ID" 204
  call PUT "/groups/$GROUP_ID/members/$USER_ID" 204
  refused PUT "/projects/1/groups/$GROUP_ID" 422 validation_error '{"role": "root"}'
  call PUT "/projects/1/groups/$GROUP_ID" 200 '{"role": "viewer"}'
  check "[(p[\"role\"], p[\"own_role\"], [g[\"id\"] for g in p[\"groups\"]]) for p in d[\"people\"] if p[\"user\"][\"id\"] == $USER_ID] == [(\"viewer\", None, [$GROUP_ID])]" "the person is not a viewer through the group"
  check "[(g[\"role\"], g[\"member_count\"]) for g in d[\"groups\"] if g[\"id\"] == $GROUP_ID] == [(\"viewer\", 1)]" "the group is not listed in the project as viewers"
  call GET "/groups/$GROUP_ID" 200
  check '[(p["id"], p["role"]) for p in d["projects"]] == [(1, "viewer")]' "the group does not show its project"
  echo "user $USER_ID is a viewer in project 1 through group $GROUP_ID"

  say "access: the highest role counts, and removing the group takes its role away"
  call PUT "/projects/1/members/$USER_ID" 200 '{"role": "operator"}'
  check "[(p[\"role\"], p[\"own_role\"]) for p in d[\"people\"] if p[\"user\"][\"id\"] == $USER_ID] == [(\"operator\", \"operator\")]" "the person's own role did not win over the group's lower one"
  call DELETE "/projects/1/groups/$GROUP_ID" 204
  call GET /projects/1/access 200
  check "[(p[\"role\"], p[\"groups\"]) for p in d[\"people\"] if p[\"user\"][\"id\"] == $USER_ID] == [(\"operator\", [])]" "the group's role was not taken away"
  call DELETE "/projects/1/members/$USER_ID" 204
  call GET /projects/1/access 200
  check "not any(p[\"user\"][\"id\"] == $USER_ID for p in d[\"people\"])" "the person still has a role in the project"
  check '[p["user"]["id"] for p in d["people"]] == [1]' "the owner should be the only person left"
  call GET "/projects/1/events?limit=500" 200
  check 'any(e["action"] == "group.added" and e["changes"] == {"role": [None, "viewer"]} for e in d["events"]) and any(e["action"] == "group.removed" for e in d["events"])' "the group's coming and going was not recorded"
  call DELETE "/groups/$GROUP_ID" 204
  refused GET "/groups/$GROUP_ID" 404 group_not_found
  echo "ok"

  say "access: the owner lets a project's admins keep groups of their own"
  call GET /projects/1 200
  check 'd["admins_manage_groups"] is False' "delegation should be off until the owner turns it on"
  call PATCH /projects/1 200 '{"admins_manage_groups": true}'
  check 'd["admins_manage_groups"] is True' "delegation was not turned on"
  call POST /groups 201 '{"name": "Night shift", "project_id": 1}'
  OWN_ID=$(id_of 'd["id"]')
  check 'd["project_id"] == 1' "the group does not belong to project 1"
  call PUT "/groups/$OWN_ID/members/$USER_ID" 204
  call PUT "/projects/1/groups/$OWN_ID" 200 '{"role": "operator"}'
  check "[p[\"role\"] for p in d[\"people\"] if p[\"user\"][\"id\"] == $USER_ID] == [\"operator\"]" "the person is not an operator through the project's own group"
  refused PUT "/projects/$P2/groups/$OWN_ID" 404 group_not_found '{"role": "viewer"}'
  call GET "/groups?project_id=1" 200
  check "[g[\"id\"] for g in d[\"groups\"]] == [$OWN_ID]" "the project's own groups are not listed alone"
  call PATCH /projects/1 200 '{"admins_manage_groups": false}'
  call GET /projects/1/access 200
  check "[g[\"role\"] for g in d[\"groups\"] if g[\"id\"] == $OWN_ID] == [\"operator\"]" "turning delegation off should keep the project's groups and their roles"
  echo "project 1 has a group of its own, which project $P2 cannot use"
fi

say "the repository was not written to"
[ "$(git -C "$SRC" rev-parse HEAD)" = "$REPO_HEAD" ] || fail "the repository's HEAD moved"
[ -z "$(git -C "$SRC" status --porcelain)" ] || fail "the repository has changes"
[ "$(git -C "$SRC" for-each-ref | wc -l | tr -d ' ')" = "1" ] || fail "the repository has new refs"
echo "ok"

printf '\nDEMO 2 PASSED (%s)\n' "$LAST"

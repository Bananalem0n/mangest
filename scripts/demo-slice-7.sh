#!/usr/bin/env bash
# Slice 7, end to end, through the API only, on this machine: two-person
# approval, schedules and webhooks, as docs/api-slice-7.md says they behave.
# It includes the two ways around approval found on 2026-12-11, as steps that
# must be REFUSED: a custom run (F1) and a schedule (F2), and the routes the
# security review after that found, as ruled on 2026-12-12: the task's editor
# approving their own edit (D6), changes_servers false (D7), the commit on the
# approval (D9) and the notices when the rule is loosened (D10); and the
# rulings after the second review of that day: every dry run into the
# environment needs approval (D11, which replaces D8's scan), and the person
# who saved a task version never approves it (D12).
#
# scripts/demo-slice-7.sh [STAGE...]   runs the named stages in this order:
# approvals, schedules, webhooks. Default: all three. Each stage stands on
# its own: a step that is wrong is reported and the stage goes on; a step the
# rest of the stage needs stops that stage, and the next stage still runs.
# Every wrong step is listed at the end.
#
# MANGEST_BIN=/path/to/mangest scripts/demo-slice-7.sh   tests an existing
# binary instead of building one.
#
# The schedules stage waits for real cron minutes, about three minutes. A
# start missed while mangest was down (Q4) needs hours of real time and is
# left to the unit tests.
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT=$PWD

ALL="approvals schedules webhooks"
[ $# -gt 0 ] || set -- $ALL
for s in "$@"; do
  case " $ALL " in
    *" $s "*) ;;
    *) echo "usage: $0 [approvals] [schedules] [webhooks]"; exit 2 ;;
  esac
done
STAGES=" $* "

for tool in git ansible-playbook ansible-inventory curl python3; do
  command -v "$tool" >/dev/null || { echo "FAIL: $tool is not on PATH"; exit 1; }
done

WORK=$(mktemp -d "${TMPDIR:-/tmp}/mangest-demo7.XXXXXX")
FAILED="$WORK/failed.txt"
: >"$FAILED"
PID=""
RPID=""
LISTED=""
cleanup() {
  status=$?
  for p in "$PID" "$RPID"; do
    if [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then
      kill "$p" 2>/dev/null || true
      wait "$p" 2>/dev/null || true
    fi
  done
  if [ "$status" -ne 0 ] && [ -f "$WORK/mangest.log" ]; then
    echo "--- last lines of the mangest log"
    tail -n 30 "$WORK/mangest.log" || true
  fi
  if [ "$status" -ne 0 ] && [ -z "$LISTED" ] && [ -s "$FAILED" ]; then
    printf '\nDEMO 7 STOPPED. Wrong so far:\n'
    sed 's/^/  - /' "$FAILED"
  fi
  rm -rf "$WORK"
  exit "$status"
}
trap cleanup EXIT

STEP="startup"
say() { STEP=$1; printf '\n== %s\n' "$1"; }
show_resp() { [ -f "$WORK/resp.json" ] && { head -c 1500 "$WORK/resp.json"; echo; } || true; }
# fail: the rest of the stage needs this step, so the stage stops here. It
# writes to stderr because it may run inside $(...).
fail() {
  echo "FAIL [$STEP]: $1" >&2
  show_resp >&2
  echo "$STEP: $1 (the stage stopped here)" >>"$FAILED"
  exit 1
}
# miss: this step is wrong; the stage goes on. OK says how the last soft
# step went, for the steps that only make sense after it.
OK=1
miss() {
  OK=0
  echo "FAIL [$STEP]: $1"
  show_resp
  echo "$STEP: $1" >>"$FAILED"
}

# json EXPR [FILE]: print a Python expression over the parsed JSON of the
# last response, bound to d. Ids reach EXPR only through the environment
# (E), so eval never runs text that came from a response.
json() {
  python3 - "${2:-$WORK/resp.json}" "$1" <<'PY'
import json, os, sys
from datetime import datetime, timedelta
def one(items, id):
    return next(x for x in items if x["id"] == int(id))
def ts(s):
    return datetime.fromisoformat(s.replace("Z", "+00:00"))
try:
    with open(sys.argv[1]) as f:
        d = json.load(f)
    v = eval(sys.argv[2], {"d": d, "E": os.environ, "one": one, "ts": ts, "timedelta": timedelta})
except Exception as e:
    v = "<%s: %s>" % (type(e).__name__, e)
if isinstance(v, bool):
    print("true" if v else "false")
elif v is None:
    print("null")
else:
    print(v)
PY
}

# hooks EXPR: the same over what the receiver got, as the list H of
# {"path", "headers" (lower-case names), "body"}, oldest first.
hooks() {
  python3 - "$WORK/hooks.jsonl" "$1" <<'PY'
import hashlib, hmac, json, os, sys
H = []
if os.path.exists(sys.argv[1]):
    with open(sys.argv[1]) as f:
        H = [json.loads(line) for line in f if line.strip()]
try:
    v = eval(sys.argv[2], {"H": H, "E": os.environ, "json": json, "hmac": hmac, "hashlib": hashlib})
except Exception as e:
    v = "<%s: %s>" % (type(e).__name__, e)
print(("true" if v else "false") if isinstance(v, bool) else v)
PY
}

id_of() {
  local v
  v=$(json "$1")
  case "$v" in
    ''|*[!0-9]*) fail "expected a numeric id from $1, got: $v" ;;
  esac
  printf '%s\n' "$v"
}

# answer JAR METHOD PATH [BODY]: CODE is the status, the body is in resp.json.
answer() {
  local jar=$1 method=$2 path=$3 body=${4:-}
  local args=(-sS -o "$WORK/resp.json" -w '%{http_code}' -X "$method")
  [ "$jar" = none ] || args+=(-b "$jar" -c "$jar")
  [ -z "$body" ] || args+=(-H 'Content-Type: application/json' --data "$body")
  CODE=$(curl "${args[@]}" "$BASE$path") || fail "curl could not reach mangest for $method $path"
}

# call: a step the rest needs. expect and refused: a step that is checked.
call() {
  answer "$1" "$2" "$3" "${5:-}"
  [ "$CODE" = "$4" ] || fail "$2 $3 answered $CODE, expected $4"
}
expect() {
  OK=1
  answer "$1" "$2" "$3" "${5:-}"
  [ "$CODE" = "$4" ] || miss "$2 $3 answered $CODE, expected $4"
}
refused() {
  OK=1
  answer "$1" "$2" "$3" "${6:-}"
  local got
  got=$(json 'd["error"]["code"]')
  if [ "$CODE" != "$4" ] || [ "$got" != "$5" ]; then
    miss "$2 $3 answered $CODE $got, expected $4 $5"
  fi
}
check() {
  OK=1
  [ "$(json "$1")" = "true" ] || miss "$2"
}
# reviewed JAR APPROVAL [NOTE]: the approve body with the token of the review
# JAR opens first (docs/api-execution.md, 8.1 and 8.2): approve never goes
# without one. The unknown part, when there is one, is accepted.
reviewed() {
  answer "$1" GET "$P/approvals/$2/review"
  [ "$CODE" = 200 ] || fail "GET $P/approvals/$2/review answered $CODE, expected 200"
  NOTE="${3:-}" python3 - "$WORK/resp.json" <<'PY'
import json, os, sys
with open(sys.argv[1]) as f:
    d = json.load(f)
body = {"review_token": d["review_token"], "accept_unknown": True}
if os.environ.get("NOTE"):
    body["note"] = os.environ["NOTE"]
print(json.dumps(body))
PY
}
need() {
  [ "$(json "$1")" = "true" ] || fail "$2"
}

wait_run() {
  local id=$1 expected=$2 status=running
  for _ in $(seq 1 240); do
    call "$OWNER" GET "$P/runs/$id" 200
    status=$(json 'd["status"]')
    [ "$status" = "running" ] || break
    sleep 0.5
  done
  [ "$status" = "$expected" ] || miss "run $id ended as $status, expected $expected"
}

# settle: wait until no run of the project is running, so a run that should
# not have started does not make the next step's servers busy.
settle() {
  for _ in $(seq 1 240); do
    call "$OWNER" GET "$P/runs?status=running" 200
    [ "$(json 'd["runs"] == []')" = "true" ] && return 0
    sleep 0.5
  done
  fail "runs were still running after two minutes"
}

# max_run_id: the newest run id of the project, 0 when none.
max_run_id() {
  call "$OWNER" GET "$P/runs" 200
  json 'max([r["id"] for r in d["runs"]] + [0])'
}

# wait_for_start: sleep until 25 seconds after the next whole minute. Cron
# starts are on the minute and mangest looks for due starts every 15 s.
wait_for_start() {
  local now s
  now=$(date +%s)
  s=$(( 60 - now % 60 + 25 ))
  echo "waiting ${s}s for the scheduler"
  sleep "$s"
}

# wait_hooks N: wait up to 30 s until the receiver has had N requests.
wait_hooks() {
  for _ in $(seq 1 60); do
    [ "$(hooks "len(H) >= $1")" = "true" ] && return 0
    sleep 0.5
  done
  return 1
}

artifact() {
  curl -fsS -b "$OWNER" "$BASE$P/runs/$1/artifacts/$2" || true
}

commit_all() {
  git -C "$1" add -A
  git -C "$1" -c user.name=demo -c user.email=demo@example.invalid commit -q -m "$2"
}

# ---------------------------------------------------------------- setup
say "build"
if [ -n "${MANGEST_BIN:-}" ]; then
  BIN=$MANGEST_BIN
  echo "using $BIN"
else
  BIN="$WORK/mangest"
  nice -n 15 go build -o "$BIN" ./cmd/mangest
  echo "built"
fi

say "prepare the sample repository"
PACK="$WORK/sample-repo-3"
cp -R "$ROOT/examples/sample-repo-3" "$PACK"
git -C "$PACK" init -q -b main
commit_all "$PACK" "a task pack"
echo "pack at $(git -C "$PACK" rev-parse HEAD)"

say "start a webhook receiver on this machine"
cat >"$WORK/receiver.py" <<'PY'
# Records every POST as one JSON line. /flaky answers 500 the first time it
# is called and 200 after; /redirect answers 302 to /hook?redirected=1.
import json, sys, threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

log_path, port_path = sys.argv[1], sys.argv[2]
lock = threading.Lock()
seen = {"flaky": 0}

class H(BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(n).decode("utf-8", "replace")
        with lock:
            with open(log_path, "a") as f:
                f.write(json.dumps({"path": self.path, "headers": {k.lower(): v for k, v in self.headers.items()}, "body": body}) + "\n")
            if self.path.startswith("/flaky"):
                seen["flaky"] += 1
                code = 500 if seen["flaky"] == 1 else 200
            elif self.path.startswith("/redirect"):
                code = 302
            else:
                code = 200
        self.send_response(code)
        if code == 302:
            self.send_header("Location", "http://127.0.0.1:%d/hook?redirected=1" % self.server.server_address[1])
        self.send_header("Content-Length", "0")
        self.end_headers()
    def log_message(self, *args):
        pass

srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
with open(port_path, "w") as f:
    f.write(str(srv.server_address[1]))
srv.serve_forever()
PY
python3 "$WORK/receiver.py" "$WORK/hooks.jsonl" "$WORK/receiver.port" >/dev/null 2>&1 &
RPID=$!
for _ in $(seq 1 50); do [ -s "$WORK/receiver.port" ] && break; sleep 0.1; done
[ -s "$WORK/receiver.port" ] || fail "the receiver did not start"
RPORT=$(cat "$WORK/receiver.port")
echo "receiver on 127.0.0.1:$RPORT"

say "start mangest"
PORT=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
BASE="http://127.0.0.1:$PORT/api"
PUBLIC="http://127.0.0.1:$PORT"
HOOK_FLAG=""
# Read the help first: with pipefail, grep -q stopping early kills the
# binary with SIGPIPE and the test would read as false.
HELP_TEXT=$("$BIN" --help 2>&1 || true)
if grep -q 'allow-loopback-webhooks' <<<"$HELP_TEXT"; then
  HOOK_FLAG="--allow-loopback-webhooks"
else
  echo "note: this build has no --allow-loopback-webhooks (docs/api-slice-7.md, \"The address\"), so no webhook can reach the receiver"
fi
"$BIN" --listen "127.0.0.1:$PORT" --data "$WORK/data" --public-url "$PUBLIC" $HOOK_FLAG >"$WORK/mangest.log" 2>&1 &
PID=$!
up=""
for _ in $(seq 1 50); do
  if curl -fsS -o "$WORK/resp.json" "$BASE/health" 2>/dev/null; then up=1; break; fi
  kill -0 "$PID" 2>/dev/null || fail "mangest exited during start"
  sleep 0.2
done
[ -n "$up" ] || fail "mangest did not answer on $BASE/health within 10 seconds"
echo "up on port $PORT"

say "three people: an owner, an operator, a viewer"
OWNER="$WORK/owner.jar"
SARI="$WORK/sari.jar"
BUDI="$WORK/budi.jar"
# --public-url requires sign-in (finding S7-5), so the owner account is
# claimed with the one-time setup token mangest printed at start.
SETUP_TOKEN=$(sed -n 's/.*setup_token=\([A-Za-z0-9_-]*\).*/\1/p' "$WORK/mangest.log")
[ -n "$SETUP_TOKEN" ] || fail "mangest started with --public-url printed no setup token"
refused none POST /auth/setup 403 invalid_setup_token '{"email": "rina@example.test", "display_name": "Rina Halim", "password": "owner-demo-password-7"}'
call "$OWNER" POST /auth/setup 200 "{\"email\": \"rina@example.test\", \"display_name\": \"Rina Halim\", \"password\": \"owner-demo-password-7\", \"setup_token\": \"$SETUP_TOKEN\"}"
export OWNER_ID; OWNER_ID=$(id_of 'd["user"]["id"]')
call "$OWNER" POST /users 201 '{"email": "sari@example.test", "display_name": "Sari Dewi", "is_owner": false, "password": "operator-demo-password-7"}'
export SARI_ID; SARI_ID=$(id_of 'd["id"]')
call "$OWNER" POST /users 201 '{"email": "budi@example.test", "display_name": "Budi Santoso", "is_owner": false, "password": "viewer-demo-password-7"}'
export BUDI_ID; BUDI_ID=$(id_of 'd["id"]')
P=/projects/1
call "$OWNER" PUT "$P/members/$SARI_ID" 200 '{"role": "operator"}'
call "$OWNER" PUT "$P/members/$BUDI_ID" 200 '{"role": "viewer"}'
call "$SARI" POST /auth/login 200 '{"email": "sari@example.test", "password": "operator-demo-password-7"}'
call "$BUDI" POST /auth/login 200 '{"email": "budi@example.test", "password": "viewer-demo-password-7"}'
echo "owner $OWNER_ID, operator $SARI_ID, viewer $BUDI_ID"

say "a server, a repository and a task that changes servers"
call "$OWNER" POST "$P/servers" 201 '{"name": "this-machine", "connection": "local"}'
export LOCAL_ID; LOCAL_ID=$(id_of 'd["id"]')
call "$OWNER" POST "$P/repositories" 201 "{\"name\": \"pack\", \"url\": \"$PACK\"}"
export PACK_ID; PACK_ID=$(id_of 'd["id"]')
call "$OWNER" POST "$P/tasks" 201 "{\"repository_id\": $PACK_ID, \"playbook\": \"playbooks/show-values.yml\", \"name\": \"Show values\", \"changes_servers\": true,
  \"fields\": [{\"variable\": \"message\", \"label\": \"Message\", \"kind\": \"text\", \"required\": true},
               {\"variable\": \"lines\", \"label\": \"Lines\", \"kind\": \"number\", \"default\": 500},
               {\"variable\": \"level\", \"label\": \"Level\", \"kind\": \"choice\", \"choices\": [\"info\", \"debug\"], \"default\": \"info\"}]}"
export TASK_ID; TASK_ID=$(id_of 'd["id"]')
echo "server $LOCAL_ID, repository $PACK_ID, task $TASK_ID"

say "the environment requires a second person"
call "$OWNER" GET "$P/environments" 200
export ENV1; ENV1=$(id_of 'd["environments"][0]["id"]')
check 'd["environments"][0].get("require_approval") is False' "an environment does not say require_approval false (it must always be present)"
call "$OWNER" PATCH "$P/environments/$ENV1" 200 '{"protected": true, "require_approval": true}'
need 'd["protected"] is True and d["require_approval"] is True' "the environment does not require approval"
refused "$OWNER" POST "$P/environments" 422 validation_error '{"name": "Staging", "require_approval": true}'
check 'd["error"]["details"]["field"] == "require_approval"' "an unprotected environment requiring approval is not refused on require_approval"
refused "$BUDI" PATCH "$P/environments/$ENV1" 403 forbidden '{"require_approval": false}'
echo "default is protected and requires approval"

ASK_BODY="{\"values\": {\"message\": \"approve me\"}, \"server_ids\": [$LOCAL_ID], \"confirm_protected\": true}"

# ---------------------------------------------------------------- approvals
stage_approvals() {
  say "approvals: a task run into the environment asks a second person"
  refused "$SARI" POST "$P/tasks/$TASK_ID/runs" 422 confirmation_needed "{\"values\": {\"message\": \"approve me\"}, \"server_ids\": [$LOCAL_ID]}"
  call "$SARI" POST "$P/tasks/$TASK_ID/runs" 409 "$ASK_BODY"
  need 'd["error"]["code"] == "approval_required"' "the run was not refused with approval_required"
  export APP1; APP1=$(id_of 'd["error"]["details"]["approval_id"]')
  check 'd["error"]["details"]["environments"] == ["default"]' "approval_required does not name the environment"
  call "$OWNER" GET "$P/tasks/$TASK_ID" 200
  export V1; V1=$(id_of 'd["version"]')
  echo "request $APP1 for task version $V1"

  say "approvals: the request holds what was asked, the version, and when it expires (F8, D3)"
  call "$SARI" GET "$P/approvals?status=pending" 200
  check 'one(d["approvals"], E["APP1"])["server_ids"] == [int(E["LOCAL_ID"])] and one(d["approvals"], E["APP1"])["values"] == {"message": "approve me"} and one(d["approvals"], E["APP1"])["requested_by"] == int(E["SARI_ID"])' "the request does not hold the servers, values and asker"
  check 'one(d["approvals"], E["APP1"])["kind"] == "run" and one(d["approvals"], E["APP1"])["task_version"] == int(E["V1"])' "the request does not pin the task version (F8)"
  check 'ts(one(d["approvals"], E["APP1"])["expires_at"]) - ts(one(d["approvals"], E["APP1"])["created_at"]) == timedelta(hours=24)' "the request does not expire 24 hours after it was made (D3)"
  call "$SARI" POST "$P/tasks/$TASK_ID/runs" 409 "$ASK_BODY"
  check 'd["error"]["details"]["approval_id"] == int(E["APP1"])' "asking again for the same run made a second request"

  say "approvals: may_decide says who could approve it now"
  call "$SARI" GET "$P/approvals?status=pending" 200
  check 'one(d["approvals"], E["APP1"])["may_decide"] is False' "the asker is told they may decide their own request"
  call "$BUDI" GET "$P/approvals?status=pending" 200
  check 'one(d["approvals"], E["APP1"])["may_decide"] is False' "a viewer is told they may decide"
  # The owner saved the task's version 1, which the request is for (D12).
  call "$OWNER" GET "$P/approvals?status=pending" 200
  check 'one(d["approvals"], E["APP1"])["may_decide"] is False' "the owner, who saved the version, is told they may decide (D12)"

  say "approvals: F1 bypass: a custom run of the same playbook must be REFUSED"
  refused "$SARI" POST "$P/runs" 409 approval_required "{\"repository_id\": $PACK_ID, \"playbook\": \"playbooks/show-values.yml\", \"server_ids\": [$LOCAL_ID], \"arguments\": {\"message\": \"bypass\"}, \"confirm_protected\": true}"
  [ "$OK" = 0 ] || check 'd["error"]["details"]["approval_id"] is None' "a custom run made an approval request"
  settle

  say "approvals: who may not approve (Q5, F15)"
  refused "$BUDI" POST "$P/approvals/$APP1/approve" 403 forbidden '{}'
  [ "$OK" = 0 ] || check 'd["error"]["details"]["needs"] == "operator"' "forbidden does not say it needs operator"
  refused "$SARI" POST "$P/approvals/$APP1/approve" 409 self_approval_forbidden '{}'

  say "approvals: F8: approving after the task changed must be REFUSED"
  call "$OWNER" PATCH "$P/tasks/$TASK_ID" 200 "{\"base_version\": $V1, \"summary\": \"edited while a request waits\"}"
  export V2; V2=$(id_of 'd["version"]')
  # The owner saved version V1, which APP1 is for, so another admin tries
  # (D12 would refuse the owner first).
  call "$OWNER" PUT "$P/members/$BUDI_ID" 200 '{"role": "admin"}'
  refused "$BUDI" POST "$P/approvals/$APP1/approve" 409 task_changed '{}'
  [ "$OK" = 0 ] || check 'd["error"]["details"]["version"] == int(E["V2"])' "task_changed does not give the version now"
  call "$OWNER" PUT "$P/members/$BUDI_ID" 200 '{"role": "viewer"}'
  settle

  say "approvals: D12: the person who saved the task version cannot approve a run of it"
  # The owner saved version V2 just now, so a run of it asked by the operator
  # is the owner's change: someone else has to approve it.
  call "$SARI" POST "$P/tasks/$TASK_ID/runs" 409 "$ASK_BODY"
  export APPX; APPX=$(id_of 'd["error"]["details"]["approval_id"]')
  call "$OWNER" GET "$P/approvals?status=pending" 200
  check 'one(d["approvals"], E["APPX"])["may_decide"] is False' "the saver of the version is told they may decide (D12)"
  refused "$OWNER" POST "$P/approvals/$APPX/approve" 409 self_approval_forbidden '{}'
  [ "$OK" = 0 ] || check '"start the run themselves" in d["error"]["message"]' "the refusal does not say the saver can start the run themselves (D12)"
  call "$SARI" POST "$P/approvals/$APPX/reject" 200 '{}'

  say "approvals: the saver asks, the other approves; the approved run is the asker's (F7, D12)"
  call "$OWNER" POST "$P/tasks/$TASK_ID/runs" 409 "$ASK_BODY"
  export APP2; APP2=$(id_of 'd["error"]["details"]["approval_id"]')
  # docs/api-execution.md, 8.2: approve without the approver's own review decides nothing.
  refused "$SARI" POST "$P/approvals/$APP2/approve" 422 validation_error '{"note": "checked the servers"}'
  [ "$OK" = 0 ] || check 'd["error"]["details"]["field"] == "review_token"' "an approve with no review token is not refused on review_token"
  BODY=$(reviewed "$SARI" "$APP2" "checked the servers")
  call "$SARI" POST "$P/approvals/$APP2/approve" 202 "$BODY"
  export RUN2; RUN2=$(id_of 'd["run"]["id"]')
  check 'd["approval"]["status"] == "approved" and d["approval"]["decided_by"] == int(E["SARI_ID"]) and d["approval"]["note"] == "checked the servers" and d["approval"]["run_id"] == int(E["RUN2"])' "the approval does not record who approved, the note and the run"
  check 'd["run"]["started_by_user_id"] == int(E["OWNER_ID"])' "the approved run is recorded as started by the approver, not the asker (F7)"
  wait_run "$RUN2" succeeded
  [ "$(artifact "$RUN2" this-machine.txt)" = "approve me|500|info" ] || miss "the approved run did not get the values that were asked"
  refused "$SARI" POST "$P/approvals/$APP2/approve" 409 approval_not_pending '{}'
  check 'd["error"]["details"]["status"] == "approved"' "approval_not_pending does not give the status now"
  echo "run $RUN2"

  say "evidence: who started the approved run, whom it ran as, and what reached Ansible (docs/api-execution.md, 21)"
  expect "$BUDI" GET "$P/runs/$RUN2/evidence" 200
  [ "$OK" = 0 ] || check 'd["recorded"] and d["manifest"]["trigger"]["kind"] == "approval" and d["manifest"]["trigger"]["by"]["user_id"] == int(E["SARI_ID"])' "the evidence does not say the approver started the run"
  [ "$OK" = 0 ] || check 'd["manifest"]["runs_as"]["user_id"] == int(E["OWNER_ID"]) and d["manifest"]["approval"]["requested_by"]["user_id"] == int(E["OWNER_ID"]) and d["manifest"]["approval"]["approved_by"]["user_id"] == int(E["SARI_ID"]) and d["manifest"]["approval"]["independent"]' "the evidence does not name the asker, the approver and a second person"
  [ "$OK" = 0 ] || check 'd["manifest"]["revision"]["bound"] and d["manifest"]["revision"]["source"] == "approved_snapshot" and d["execution"] is not None and d["execution"]["isolation"]["sandbox"] == "none"' "the evidence does not say the run ran the approved files and reached Ansible, with no sandbox"
  [ "$OK" = 0 ] || check '"approve me" not in str(d) and d["limits"]["reproducible"] == "partial"' "the evidence holds a value, or claims more than a partial reproduction"

  say "approvals: the asker withdraws one, another person refuses one"
  call "$SARI" POST "$P/tasks/$TASK_ID/runs" 409 "$ASK_BODY"
  export APP3; APP3=$(id_of 'd["error"]["details"]["approval_id"]')
  call "$SARI" POST "$P/approvals/$APP3/reject" 200 '{}'
  check 'd["status"] == "cancelled" and d["decided_by"] == int(E["SARI_ID"])' "withdrawing did not make the request cancelled"
  call "$SARI" POST "$P/tasks/$TASK_ID/runs" 409 "$ASK_BODY"
  export APP4; APP4=$(id_of 'd["error"]["details"]["approval_id"]')
  refused "$BUDI" POST "$P/approvals/$APP4/reject" 403 forbidden '{}'
  call "$OWNER" POST "$P/approvals/$APP4/reject" 200 '{"note": "not today"}'
  check 'd["status"] == "rejected" and d["decided_by"] == int(E["OWNER_ID"]) and d["note"] == "not today"' "refusing did not make the request rejected"
  expect "$SARI" GET "$P/approvals?status=expired" 200

  say "approvals: D7: changes_servers false exempts nothing in the environment"
  call "$OWNER" POST "$P/tasks" 201 "{\"repository_id\": $PACK_ID, \"playbook\": \"playbooks/show-values.yml\", \"name\": \"Show values, said safe\", \"changes_servers\": false,
    \"fields\": [{\"variable\": \"message\", \"label\": \"Message\", \"kind\": \"text\", \"required\": true}]}"
  export SAFE_ID; SAFE_ID=$(id_of 'd["id"]')
  refused "$SARI" POST "$P/tasks/$SAFE_ID/runs" 409 approval_required "{\"values\": {\"message\": \"said safe\"}, \"server_ids\": [$LOCAL_ID], \"confirm_protected\": true}"
  [ "$OK" = 0 ] || check 'd["error"]["details"]["approval_id"] is not None' "the run of a task with changes_servers false made no request (D7)"
  settle

  say "approvals: D11: a dry run into the environment needs approval too"
  refused "$SARI" POST "$P/runs" 409 approval_required "{\"repository_id\": $PACK_ID, \"playbook\": \"playbooks/show-values.yml\", \"server_ids\": [$LOCAL_ID], \"arguments\": {\"message\": \"dry?\"}, \"dry_run\": true}"
  [ "$OK" = 0 ] || check 'd["error"]["details"]["approval_id"] is None and d["error"]["details"]["dry_run"] is True and "detail" not in d["error"]["details"] and "task" in d["error"]["message"]' "the refused custom dry run does not say to run it as a task, or still carries a scan's detail (D11)"
  export PACK_HEAD; PACK_HEAD=$(git -C "$PACK" rev-parse HEAD)
  # The owner saved the task's version, so the owner asks and the operator
  # approves (D12).
  refused "$OWNER" POST "$P/tasks/$TASK_ID/runs" 409 approval_required "{\"values\": {\"message\": \"dry?\"}, \"server_ids\": [$LOCAL_ID], \"dry_run\": true}"
  if [ "$OK" = 1 ]; then
    check 'd["error"]["details"]["approval_id"] is not None and d["error"]["details"]["dry_run"] is True' "the task dry run made no request (D11)"
    export APPW; APPW=$(id_of 'd["error"]["details"]["approval_id"]')

    say "approvals: D9: the request carries the commit mangest had"
    call "$OWNER" GET "$P/approvals?status=pending" 200
    check 'one(d["approvals"], E["APPW"])["dry_run"] is True and one(d["approvals"], E["APPW"])["commit"] == E["PACK_HEAD"]' "the dry-run request does not carry dry_run and the commit (D11, D9)"
    BODY=$(reviewed "$SARI" "$APPW")
    call "$SARI" POST "$P/approvals/$APPW/approve" 202 "$BODY"
    wait_run "$(id_of 'd["run"]["id"]')" succeeded
  fi
  settle

  say "approvals: the trail"
  call "$OWNER" GET "$P/events?limit=500" 200
  check '{"task.run_approval_requested", "task.run_approved", "task.run_rejected", "task.run_approval_cancelled"} <= {e["action"] for e in d["events"]}' "the approval events are not in the trail"
  check 'any(e["action"] == "task.run_approved" and e["actor_user_id"] == int(E["SARI_ID"]) for e in d["events"])' "the approval event does not name the approver"
}

# ---------------------------------------------------------------- schedules
stage_schedules() {
  say "schedules: a viewer cannot make one"
  refused "$BUDI" POST "$P/tasks/$TASK_ID/schedules" 403 forbidden "{\"name\": \"x\", \"cron_expr\": \"@daily\", \"server_ids\": [$LOCAL_ID]}"

  say "schedules: a schedule into the environment waits for a second person (D2)"
  # Taken before the schedule exists, so a start in the same minute as its
  # creation still counts against the F2 check below.
  export BEFORE_SCH; BEFORE_SCH=$(max_run_id)
  call "$OWNER" POST "$P/tasks/$TASK_ID/schedules" 201 "{\"name\": \"Every minute\", \"cron_expr\": \"* * * * *\", \"server_ids\": [$LOCAL_ID], \"values\": {\"message\": \"scheduled\"}}"
  export SCH; SCH=$(id_of 'd["id"]')
  check 'd["approval"]["status"] == "pending" and d["next_run_at"] is None' "the schedule does not wait for approval (D2)"
  check 'd["run_as_user_id"] == int(E["OWNER_ID"])' "the schedule does not say whom it runs as"
  call "$OWNER" GET "$P/approvals?status=pending" 200
  check 'any(a["kind"] == "schedule" and a["schedule_id"] == int(E["SCH"]) for a in d["approvals"])' "no approval request for the schedule"

  say "schedules: a schedule whose maker loses the right (Q3)"
  call "$OWNER" PUT "$P/members/$BUDI_ID" 200 '{"role": "admin"}'
  call "$BUDI" POST "$P/tasks/$TASK_ID/schedules" 201 "{\"name\": \"Budi's dry run\", \"cron_expr\": \"* * * * *\", \"server_ids\": [$LOCAL_ID], \"values\": {\"message\": \"budi\"}, \"dry_run\": true}"
  export SCHB; SCHB=$(id_of 'd["id"]')
  check 'd["approval"]["status"] == "pending" and d["next_run_at"] is None' "a dry-run schedule does not wait for approval (D11)"
  export APPB; APPB=$(id_of 'd["approval"]["approval_id"]')
  BODY=$(reviewed "$SARI" "$APPB")
  call "$SARI" POST "$P/approvals/$APPB/approve" 200 "$BODY"
  call "$OWNER" PUT "$P/members/$BUDI_ID" 200 '{"role": "viewer"}'
  # Budi's runs count only from here: while he was admin his dry-run
  # schedule was allowed to start.
  export BEFORE; BEFORE=$(max_run_id)

  say "schedules: F2 bypass: the schedule must not start before approval"
  wait_for_start
  call "$OWNER" GET "$P/runs?task_id=$TASK_ID" 200
  check 'not [r["id"] for r in d["runs"] if r["id"] > int(E["BEFORE_SCH"]) and r["started_by_user_id"] == int(E["OWNER_ID"])]' "the schedule started a run while its approval was pending (F2)"
  check 'not [r["id"] for r in d["runs"] if r["id"] > int(E["BEFORE"]) and r["started_by_user_id"] == int(E["BUDI_ID"])]' "a schedule ran for a maker who lost the right"
  call "$OWNER" GET "$P/tasks/$TASK_ID/schedules" 200
  check 'one(d["schedules"], E["SCHB"])["enabled"] is False and one(d["schedules"], E["SCHB"])["paused_reason"] != ""' "the schedule of a maker who lost the right did not pause with a reason (Q3, F5)"
  call "$OWNER" GET "$P/events?limit=500" 200
  check 'any(e["action"] == "task.schedule_paused" and e["actor_user_id"] is None for e in d["events"])' "the pause is not in the trail as done by mangest"
  settle

  say "schedules: a second person approves the schedule once"
  call "$OWNER" GET "$P/tasks/$TASK_ID/schedules" 200
  export APPS; APPS=$(id_of 'one(d["schedules"], E["SCH"])["approval"]["approval_id"]')
  BODY=$(reviewed "$SARI" "$APPS")
  call "$SARI" POST "$P/approvals/$APPS/approve" 200 "$BODY"
  check 'd["approval"]["kind"] == "schedule" and d["schedule"]["approval"]["status"] == "approved" and d["schedule"]["next_run_at"] is not None' "approving did not let the schedule start"
  export BEFORE; BEFORE=$(max_run_id)

  say "schedules: the approved schedule starts, as the person it runs as"
  wait_for_start
  RUNS=""
  for _ in $(seq 1 30); do
    call "$OWNER" GET "$P/runs?task_id=$TASK_ID" 200
    RUNS=$(json '[r["id"] for r in d["runs"] if r["id"] > int(E["BEFORE"]) and r["started_by_user_id"] == int(E["OWNER_ID"])]')
    [ "$RUNS" = "[]" ] || break
    sleep 1
  done
  [ "$RUNS" != "[]" ] || fail "the approved schedule did not start"
  export RUNS; RUNS=$(json 'min([r["id"] for r in d["runs"] if r["id"] > int(E["BEFORE"]) and r["started_by_user_id"] == int(E["OWNER_ID"])])')
  wait_run "$RUNS" succeeded
  [ "$(artifact "$RUNS" this-machine.txt)" = "scheduled|500|info" ] || miss "the scheduled run did not get the schedule's values"
  call "$OWNER" GET "$P/tasks/$TASK_ID/schedules" 200
  check 'one(d["schedules"], E["SCH"])["last_run_id"] is not None and one(d["schedules"], E["SCH"])["last_error"] == ""' "the schedule does not record its run"
  echo "run $RUNS"

  # Test the server change before Budi saves the task: D12 would otherwise answer first.
  say "schedules: an admin who changes a server the schedule runs on cannot approve the fresh request (docs/api-execution.md, 23)"
  call "$OWNER" PUT "$P/members/$BUDI_ID" 200 '{"role": "admin"}'
  call "$BUDI" PATCH "$P/servers/$LOCAL_ID" 200 '{"groups": ["changed_by_budi"]}'
  wait_for_start
  call "$OWNER" GET "$P/tasks/$TASK_ID/schedules" 200
  need 'one(d["schedules"], E["SCH"])["hold_reason"] == "inputs_changed"' "the server change did not hold the schedule"
  export APPT; APPT=$(id_of 'one(d["schedules"], E["SCH"])["approval"]["approval_id"]')
  call "$OWNER" GET "$P/approvals?status=pending" 200
  check 'one(d["approvals"], E["APPT"])["requested_by"] == int(E["OWNER_ID"])' "the fresh request is not asked by the person the schedule runs as (D6)"
  BODY=$(reviewed "$BUDI" "$APPT")
  refused "$BUDI" POST "$P/approvals/$APPT/approve" 409 changed_target_forbidden "$BODY"
  call "$OWNER" PUT "$P/members/$BUDI_ID" 200 '{"role": "viewer"}'
  BODY=$(reviewed "$SARI" "$APPT")
  call "$SARI" POST "$P/approvals/$APPT/approve" 200 "$BODY"
  settle

  say "schedules: D6: an admin who edits the task cannot approve the request the edit causes"
  call "$OWNER" PUT "$P/members/$BUDI_ID" 200 '{"role": "admin"}'
  call "$OWNER" GET "$P/tasks/$TASK_ID" 200
  export VB; VB=$(id_of 'd["version"]')
  call "$BUDI" PATCH "$P/tasks/$TASK_ID" 200 "{\"base_version\": $VB, \"summary\": \"edited by Budi\"}"
  export BEFORE; BEFORE=$(max_run_id)
  wait_for_start
  call "$OWNER" GET "$P/runs?task_id=$TASK_ID" 200
  # docs/api-execution.md, 6.2 (owner ruling 4C): the approved version keeps
  # running; the edit never runs until a second person approves it.
  check 'not [r["id"] for r in d["runs"] if r["id"] > int(E["BEFORE"]) and r["started_by_user_id"] == int(E["OWNER_ID"]) and r["task_version"] != int(E["VB"])]' "the schedule ran the edited task without a new approval"
  call "$OWNER" GET "$P/tasks/$TASK_ID/schedules" 200
  need 'one(d["schedules"], E["SCH"])["approval"]["status"] == "approved" and one(d["schedules"], E["SCH"])["revision"]["candidate"]["status"] == "pending"' "the edit does not wait as a candidate for review"
  export APPE; APPE=$(id_of 'one(d["schedules"], E["SCH"])["revision"]["candidate"]["approval_id"]')
  # docs/api-execution.md, 8.1 (stage S3): the candidate's review compares it with
  # the approved revision in force: the task's summary changed (by name, as the
  # task section says), no file did, and nothing is unknown. It shows no value,
  # fingerprint or internal field, and claims no evaluation of the playbook.
  call "$SARI" GET "$P/approvals/$APPE/review" 200
  check 'd["baseline"]["in_force"] is True and d["comparison"]["compared"] is True and "no_file_changes" in d["comparison"]["labels"]' "the candidate's review does not compare it with the approved revision"
  check 'any(r["what"] == "summary" for s in d["sections"] if s["kind"] == "task" for r in s["rows"]) and d["unknown"] == []' "the candidate's review does not show the task's summary changed"
  check '"did not run Ansible" in d["not_evaluated"] and "does not undo" in d["not_undone"]' "the review claims more than mangest checked"
  if grep -Eq '[0-9a-f]{64}|binding_key|impact_key|digest' "$WORK/resp.json"; then
    miss "the review shows a fingerprint or an internal field"
  fi
  call "$OWNER" GET "$P/approvals?status=pending" 200
  check 'one(d["approvals"], E["APPE"])["requested_by"] == int(E["BUDI_ID"])' "the request is not asked by the admin who edited the task (D6)"
  refused "$BUDI" POST "$P/approvals/$APPE/approve" 409 self_approval_forbidden '{}'

  say "schedules: D12: the editor still cannot approve when the maker re-saves the schedule"
  call "$OWNER" PATCH "$P/schedules/$SCH" 200 '{"cron_expr": "*/1 * * * *"}'
  export APPC; APPC=$(id_of 'd["approval"]["approval_id"]')
  call "$OWNER" GET "$P/approvals?status=pending" 200
  check 'one(d["approvals"], E["APPC"])["requested_by"] == int(E["OWNER_ID"])' "the re-saved schedule's request is not the owner's"
  refused "$BUDI" POST "$P/approvals/$APPC/approve" 409 self_approval_forbidden '{}'
  call "$OWNER" PUT "$P/members/$BUDI_ID" 200 '{"role": "viewer"}'
  BODY=$(reviewed "$SARI" "$APPC")
  call "$SARI" POST "$P/approvals/$APPC/approve" 200 "$BODY"
  settle

  say "schedules: renaming keeps the approval; any other edit needs it again (D2)"
  call "$OWNER" PATCH "$P/schedules/$SCH" 200 '{"name": "Every minute, renamed"}'
  check 'd["approval"]["status"] == "approved"' "renaming lost the approval"
  call "$OWNER" PATCH "$P/schedules/$SCH" 200 '{"values": {"message": "changed"}}'
  check 'd["approval"]["status"] == "pending" and d["approval"]["approval_id"] != int(E["APPS"]) and d["next_run_at"] is None' "changing the values did not ask for approval again"
  settle

  say "schedules: pause, then delete"
  call "$OWNER" PATCH "$P/schedules/$SCH" 200 '{"enabled": false}'
  check 'd["enabled"] is False and d["next_run_at"] is None and d["next_runs"] == []' "a paused schedule still has a next start"
  call "$OWNER" DELETE "$P/schedules/$SCH" 204
  refused "$OWNER" DELETE "$P/schedules/$SCH" 404 schedule_not_found
  refused "$OWNER" PATCH "$P/schedules/$SCH" 404 schedule_not_found '{"name": "x"}'
  call "$OWNER" GET "$P/approvals" 200
  check 'all(a["status"] != "pending" for a in d["approvals"] if a.get("schedule_id") == int(E["SCH"]))' "deleting the schedule left its request pending"

  say "schedules: a time zone and the next three starts (F14)"
  expect "$OWNER" POST "$P/tasks/$TASK_ID/schedules" 201 "{\"name\": \"Nightly in WIB\", \"cron_expr\": \"0 2 * * *\", \"time_zone\": \"Asia/Jakarta\", \"server_ids\": [$LOCAL_ID], \"values\": {\"message\": \"night\"}, \"dry_run\": true}"
  if [ "$OK" = 1 ]; then
    export SCHZ; SCHZ=$(id_of 'd["id"]')
    # A dry run waits for approval too (D11); approved, it gets its starts.
    APPZ=$(id_of 'd["approval"]["approval_id"]')
    BODY=$(reviewed "$SARI" "$APPZ")
    call "$SARI" POST "$P/approvals/$APPZ/approve" 200 "$BODY"
    check 'd["schedule"]["next_run_at"].endswith("T19:00:00Z") and len(d["schedule"]["next_runs"]) == 3 and all(ts(b) - ts(a) == timedelta(days=1) for a, b in zip(d["schedule"]["next_runs"], d["schedule"]["next_runs"][1:]))' "02:00 in Asia/Jakarta is not 19:00 UTC, or the next three starts are wrong"
    call "$OWNER" DELETE "$P/schedules/$SCHZ" 204
  fi
  refused "$OWNER" POST "$P/tasks/$TASK_ID/schedules" 422 validation_error "{\"name\": \"Mars\", \"cron_expr\": \"@daily\", \"time_zone\": \"Mars/Olympus\", \"server_ids\": [$LOCAL_ID], \"values\": {\"message\": \"x\"}, \"dry_run\": true}"
  check 'd["error"]["details"]["field"] == "time_zone"' "an unknown time zone is not refused on time_zone"
}

# ---------------------------------------------------------------- webhooks
stage_webhooks() {
  export HOOK_MARK; HOOK_MARK="mark$(python3 -c 'import secrets; print(secrets.token_hex(8))')"
  export SIGN_SECRET; SIGN_SECRET="signing-$HOOK_MARK"
  # The runs here go to a server outside the environment that needs a second
  # person: there every run waits for approval, a dry run too (D11).
  call "$OWNER" POST "$P/environments" 201 '{"name": "Lab"}'
  LAB=$(id_of 'd["id"]')
  call "$OWNER" POST "$P/servers" 201 "{\"name\": \"lab-machine\", \"connection\": \"local\", \"environment_id\": $LAB}"
  export FREE_ID; FREE_ID=$(id_of 'd["id"]')

  say "webhooks: an address mangest must never call is refused when saved (F3)"
  call "$OWNER" POST "$P/credentials" 201 '{"name": "metadata-url", "kind": "secret", "value": "http://169.254.169.254/latest/meta-data"}'
  BAD=$(id_of 'd["id"]')
  refused "$OWNER" POST "$P/webhooks" 422 validation_error "{\"name\": \"Bad\", \"url_credential_id\": $BAD}"
  check 'd["error"]["details"]["field"] == "url_credential_id"' "the bad address is not refused on url_credential_id"

  say "webhooks: a webhook to the receiver on this machine"
  call "$OWNER" POST "$P/credentials" 201 "{\"name\": \"hook-url\", \"kind\": \"secret\", \"value\": \"http://127.0.0.1:$RPORT/hook/$HOOK_MARK\"}"
  HOOK_URL=$(id_of 'd["id"]')
  call "$OWNER" POST "$P/credentials" 201 "{\"name\": \"hook-signing\", \"kind\": \"secret\", \"value\": \"$SIGN_SECRET\"}"
  HOOK_SIG=$(id_of 'd["id"]')
  call "$OWNER" POST "$P/webhooks" 201 "{\"name\": \"Team chat\", \"kind\": \"generic\", \"url_credential_id\": $HOOK_URL, \"signing_credential_id\": $HOOK_SIG, \"on_succeeded\": true}"
  export WH; WH=$(id_of 'd["id"]')
  check 'd["on_succeeded"] is True and d["on_failed"] is True and d["on_cancelled"] is True and d["enabled"] is True' "the webhook's switches are not as sent and defaulted"

  say "webhooks: a viewer sees it and cannot change it"
  call "$OWNER" PUT "$P/members/$BUDI_ID" 200 '{"role": "viewer"}'
  call "$BUDI" GET "$P/webhooks" 200
  check '[w["id"] for w in d["webhooks"]] == [int(E["WH"])]' "the viewer does not see the webhook"
  refused "$BUDI" PATCH "$P/webhooks/$WH" 403 forbidden '{"enabled": false}'

  say "webhooks: a finished run sends its link and result, nothing else (D4)"
  call "$SARI" POST "$P/tasks/$TASK_ID/runs" 202 "{\"values\": {\"message\": \"tell the team\"}, \"server_ids\": [$FREE_ID], \"dry_run\": true}"
  export RUNW; RUNW=$(id_of 'd["id"]')
  wait_run "$RUNW" succeeded
  if wait_hooks 1; then
    export PUBLIC
    [ "$(hooks 'json.loads(H[-1]["body"]) == {"event": "run.finished", "result": "succeeded", "link": E["PUBLIC"] + "/projects/1/runs/" + E["RUNW"]}')" = "true" ] ||
      miss "the body is not only the event, the result and the link (D4): $(hooks 'H[-1]["body"]')"
    [ "$(hooks 'H[-1]["path"] == "/hook/" + E["HOOK_MARK"] and H[-1]["headers"].get("x-mangest-event") == "run.finished" and H[-1]["headers"].get("x-mangest-delivery", "") != ""')" = "true" ] ||
      miss "the request does not carry the event and delivery id headers"
    [ "$(hooks 'H[-1]["headers"].get("x-mangest-signature-256") == "sha256=" + hmac.new(E["SIGN_SECRET"].encode(), H[-1]["body"].encode(), hashlib.sha256).hexdigest()')" = "true" ] ||
      miss "the signature does not match the body"
  else
    miss "the receiver got nothing within 30 seconds"
  fi

  say "webhooks: what was sent is listed, and no secret is shown"
  call "$OWNER" GET "$P/webhooks" 200
  if grep -q -e "$HOOK_MARK" "$WORK/resp.json"; then miss "GET webhooks shows the address or the signing secret"; fi
  check 'd["webhooks"][0]["attempts"][0]["run_id"] == int(E["RUNW"]) and d["webhooks"][0]["attempts"][0]["status_code"] == 200 and d["webhooks"][0]["attempts"][0]["attempt"] == 1' "the attempt is not listed (F9)"
  call "$OWNER" GET "$P/events?limit=500" 200
  if grep -q -e "$HOOK_MARK" "$WORK/resp.json"; then miss "the trail shows the address or the signing secret"; fi
  if grep -q -e "$HOOK_MARK" "$WORK/mangest.log"; then miss "the log shows the address or the signing secret"; fi

  say "webhooks: a failed delivery is tried again, with the same delivery id (F9)"
  call "$OWNER" POST "$P/credentials" 201 "{\"name\": \"flaky-url\", \"kind\": \"secret\", \"value\": \"http://127.0.0.1:$RPORT/flaky/$HOOK_MARK\"}"
  FLAKY=$(id_of 'd["id"]')
  call "$OWNER" PATCH "$P/webhooks/$WH" 200 "{\"url_credential_id\": $FLAKY}"
  export N0; N0=$(hooks 'len(H)')
  call "$SARI" POST "$P/tasks/$TASK_ID/runs" 202 "{\"values\": {\"message\": \"again\"}, \"server_ids\": [$FREE_ID], \"dry_run\": true}"
  wait_run "$(id_of 'd["id"]')" succeeded
  if wait_hooks $((N0 + 2)); then
    [ "$(hooks 'H[-1]["path"].startswith("/flaky") and H[-2]["path"].startswith("/flaky") and H[-1]["headers"].get("x-mangest-delivery") == H[-2]["headers"].get("x-mangest-delivery")')" = "true" ] ||
      miss "the retry is not the same delivery"
    call "$OWNER" GET "$P/webhooks" 200
    check '[(a["attempt"], a["status_code"]) for a in d["webhooks"][0]["attempts"][:2]] == [(2, 200), (1, 500)]' "the failed attempt and its retry are not listed"
  else
    miss "the failed delivery was not tried again within 30 seconds"
  fi

  say "webhooks: a redirect is not followed (F3)"
  call "$OWNER" POST "$P/credentials" 201 "{\"name\": \"redirect-url\", \"kind\": \"secret\", \"value\": \"http://127.0.0.1:$RPORT/redirect/$HOOK_MARK\"}"
  REDIR=$(id_of 'd["id"]')
  call "$OWNER" PATCH "$P/webhooks/$WH" 200 "{\"url_credential_id\": $REDIR}"
  export N0; N0=$(hooks 'len(H)')
  call "$SARI" POST "$P/tasks/$TASK_ID/runs" 202 "{\"values\": {\"message\": \"moved\"}, \"server_ids\": [$FREE_ID], \"dry_run\": true}"
  wait_run "$(id_of 'd["id"]')" succeeded
  if wait_hooks $((N0 + 1)); then
    sleep 3
    [ "$(hooks 'not any("redirected" in h["path"] for h in H)')" = "true" ] || miss "the redirect was followed"
    call "$OWNER" GET "$P/webhooks" 200
    check 'd["webhooks"][0]["attempts"][0]["status_code"] == 302 and d["webhooks"][0]["attempts"][0]["error"] != ""' "a 3xx answer is not a failed attempt"
  else
    miss "the receiver got nothing within 30 seconds"
  fi

  say "webhooks: send a test, admin only, one attempt with no run"
  call "$OWNER" PATCH "$P/webhooks/$WH" 200 "{\"url_credential_id\": $HOOK_URL}"
  refused "$BUDI" POST "$P/webhooks/$WH/test" 403 forbidden '{}'
  refused "$SARI" POST "$P/webhooks/$WH/test" 403 forbidden '{}'
  export N0; N0=$(hooks 'len(H)')
  call "$OWNER" POST "$P/webhooks/$WH/test" 200 '{}'
  check 'd["status_code"] == 200 and d["error"] == "" and d["run_id"] is None and d["attempt"] == 1' "the test answer is not a good attempt with no run"
  if grep -q -e "$HOOK_MARK" "$WORK/resp.json"; then miss "the test answer shows the address"; fi
  if wait_hooks $((N0 + 1)); then
    [ "$(hooks 'json.loads(H[-1]["body"]) == {"event": "test", "result": "succeeded", "link": E["PUBLIC"] + "/projects/1/settings/webhooks"} and H[-1]["headers"].get("x-mangest-event") == "test"')" = "true" ] ||
      miss "the test body is not the event, the result and the link: $(hooks 'H[-1]["body"]')"
  else
    miss "the receiver got no test"
  fi
  call "$OWNER" GET "$P/webhooks" 200
  check 'd["webhooks"][0]["attempts"][0]["run_id"] is None and d["webhooks"][0]["attempts"][0]["status_code"] == 200' "the test is not in the attempts"
  call "$OWNER" GET "$P/events?limit=500" 200
  check 'any(e["action"] == "project.webhook_tested" for e in d["events"])' "the test is not in the trail"

  say "webhooks: D10: switching the rule off sends a notice"
  export N0; N0=$(hooks 'len(H)')
  call "$OWNER" PATCH "$P/environments/$ENV1" 200 '{"require_approval": false}'
  if wait_hooks $((N0 + 1)); then
    [ "$(hooks 'json.loads(H[-1]["body"]) == {"event": "approval.switched_off", "link": E["PUBLIC"] + "/projects/1/history"} and H[-1]["headers"].get("x-mangest-event") == "approval.switched_off"')" = "true" ] ||
      miss "the notice is not the event and the link: $(hooks 'H[-1]["body"]')"
  else
    miss "no notice when require_approval was switched off (D10)"
  fi
  call "$OWNER" PATCH "$P/environments/$ENV1" 200 '{"require_approval": true}'
  call "$OWNER" GET "$P/events?limit=500" 200
  check 'any(e["action"] == "environment.updated" and e["changes"].get("require_approval") == [True, False] for e in d["events"])' "switching the rule off is not in the trail"

  say "webhooks: D10: a server leaving the environment sends a notice"
  call "$OWNER" POST "$P/environments" 201 '{"name": "Staging"}'
  export ENV2; ENV2=$(id_of 'd["id"]')
  call "$OWNER" POST "$P/servers" 201 '{"name": "spare", "connection": "local"}'
  export SPARE; SPARE=$(id_of 'd["id"]')
  export N0; N0=$(hooks 'len(H)')
  call "$OWNER" PATCH "$P/servers/$SPARE" 200 "{\"environment_id\": $ENV2}"
  if wait_hooks $((N0 + 1)); then
    [ "$(hooks 'json.loads(H[-1]["body"]) == {"event": "approval.server_left", "link": E["PUBLIC"] + "/projects/1/history"}')" = "true" ] ||
      miss "the notice is not the event and the link: $(hooks 'H[-1]["body"]')"
  else
    miss "no notice when a server left the environment (D10)"
  fi
  call "$OWNER" DELETE "$P/servers/$SPARE" 204

  say "webhooks: turn off, then delete"
  call "$OWNER" PATCH "$P/webhooks/$WH" 200 '{"enabled": false}'
  check 'd["enabled"] is False' "the webhook did not turn off"
  call "$OWNER" DELETE "$P/webhooks/$WH" 204
  refused "$OWNER" DELETE "$P/webhooks/$WH" 404 webhook_not_found
}

# ---------------------------------------------------------------- run them
# Each stage runs in a subshell, so one that stops does not stop the next.
# Afterwards its schedules and webhooks are removed and its runs left to end.
tidy() {
  call "$OWNER" GET "$P/schedules" 200
  for id in $(json '" ".join(str(s["id"]) for s in d["schedules"])'); do
    call "$OWNER" DELETE "$P/schedules/$id" 204
  done
  call "$OWNER" GET "$P/webhooks" 200
  for id in $(json '" ".join(str(w["id"]) for w in d["webhooks"])'); do
    call "$OWNER" DELETE "$P/webhooks/$id" 204
  done
  settle
}

for stage in $ALL; do
  case "$STAGES" in *" $stage "*) ;; *) continue ;; esac
  set +e
  ( set -e; "stage_$stage" )
  set -e
  STEP="after $stage"
  tidy
done

say "no repository was written to"
[ -z "$(git -C "$PACK" status --porcelain)" ] || fail "$PACK has changes"
[ "$(git -C "$PACK" for-each-ref | wc -l | tr -d ' ')" = "1" ] || fail "$PACK has new refs"
echo "ok"

if [ -s "$FAILED" ]; then
  LISTED=1
  printf '\nDEMO 7 FAILED (%s steps):\n' "$(wc -l <"$FAILED" | tr -d ' ')"
  sed 's/^/  - /' "$FAILED"
  exit 1
fi
printf '\nDEMO 7 PASSED (%s)\n' "$(echo $STAGES)"

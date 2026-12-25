#!/usr/bin/env bash
# Slice 4, end to end, through the API and CLI only: first-run setup, local
# sign-in, CSRF and origin checks, own password change, disabling a user,
# rate limiting, offline CLI password reset, ?since= run filtering, and
# refusing a non-loopback --listen without --allow-remote.
#
# MANGEST_BIN=/path/to/mangest scripts/demo-slice-4.sh   tests an existing
# binary instead of building one with scripts/build.sh.
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT=$PWD

for tool in git ansible-playbook ansible-inventory curl python3; do
  command -v "$tool" >/dev/null || { echo "FAIL: $tool is not on PATH"; exit 1; }
done

WORK=$(mktemp -d "${TMPDIR:-/tmp}/mangest-demo4.XXXXXX")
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

STEP="startup"
say() { STEP=$1; printf '\n== %s\n' "$1"; }
fail() {
  echo "FAIL [$STEP]: $1"
  [ -f "$WORK/resp.json" ] && { cat "$WORK/resp.json"; echo; }
  exit 1
}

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

check() {
  [ "$(json "$1")" = "true" ] || fail "$2"
}

# call_jar JAR METHOD PATH EXPECTED [JSON_BODY] [EXTRA_CURL_ARGS...]
call_jar() {
  local jar=$1 method=$2 path=$3 expected=$4 body=${5:-}
  shift $(( $# >= 5 ? 5 : $# ))
  : >"$WORK/headers.txt"
  local args=(-sS -D "$WORK/headers.txt" -o "$WORK/resp.json" -w '%{http_code}' -X "$method")
  if [ "$jar" != "none" ]; then
    args+=(-b "$jar" -c "$jar")
  fi
  if [ -n "$body" ]; then
    args+=(-H 'Content-Type: application/json' --data "$body")
  fi
  local code
  code=$(curl "${args[@]}" "$@" "$BASE$path")
  if [ "$code" != "$expected" ]; then
    fail "$method $path answered $code, expected $expected"
  fi
}

refused_jar() {
  local jar=$1 method=$2 path=$3 expected=$4 code_want=$5 body=${6:-}
  shift $(( $# >= 6 ? 6 : $# ))
  call_jar "$jar" "$method" "$path" "$expected" "$body" "$@"
  [ "$(json 'd["error"]["code"]')" = "$code_want" ] || fail "$method $path answered with code $(json 'd["error"]["code"]'), expected $code_want"
}

start_server() {
  PORT=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
  BASE="http://127.0.0.1:$PORT/api"
  "$BIN" --listen "127.0.0.1:$PORT" --data "$WORK/data" >"$WORK/mangest.log" 2>&1 &
  PID=$!
  local up=""
  for _ in $(seq 1 50); do
    if curl -fsS -o "$WORK/resp.json" "$BASE/health" 2>/dev/null; then up=1; break; fi
    kill -0 "$PID" 2>/dev/null || fail "mangest exited during start"
    sleep 0.2
  done
  [ -n "$up" ] || fail "mangest did not answer on $BASE/health within 10 seconds"
}

stop_server() {
  if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  PID=""
}

wait_run() {
  local path=$1 id=$2 expected=$3 status=running
  for _ in $(seq 1 240); do
    call_jar "$OWNER_JAR" GET "$path/$id" 200
    status=$(json 'd["status"]')
    [ "$status" = "running" ] || break
    sleep 0.5
  done
  [ "$status" = "$expected" ] || fail "run $id ended as $status, expected $expected"
}

say "build"
if [ -n "${MANGEST_BIN:-}" ]; then
  BIN=$MANGEST_BIN
  echo "using $BIN"
else
  if command -v /opt/homebrew/bin/bun >/dev/null 2>&1; then
    export PATH="/opt/homebrew/bin:$PATH"
  fi
  "$ROOT/scripts/build.sh" >/dev/null
  BIN="$ROOT/bin/mangest"
  echo "built $BIN via scripts/build.sh"
fi

say "prepare sample repository"
PACK="$WORK/sample-repo-3"
cp -R "$ROOT/examples/sample-repo-3" "$PACK"
git -C "$PACK" init -q -b main
git -C "$PACK" add -A
git -C "$PACK" -c user.name=demo -c user.email=demo@example.invalid commit -q -m "sample pack"

say "start mangest"
start_server
echo "up on port $PORT"

OWNER_JAR="$WORK/owner.cookies"
OWNER_OTHER_JAR="$WORK/owner2.cookies"
OP_JAR="$WORK/op.cookies"

# 1. GET /api/auth/status
say "1. auth status before setup"
call_jar none GET /auth/status 200
check 'd["auth_enabled"] is False and d["needs_setup"] is True' "expected auth_enabled=false and needs_setup=true before setup"
echo "auth_enabled=false, needs_setup=true"

# 2. POST /api/auth/setup claims owner; second setup refused
say "2. claim owner and reject second setup"
OWNER_PW="owner-secret-password-1"
call_jar "$OWNER_JAR" POST /auth/setup 200 "{\"email\":\"rina@example.test\",\"display_name\":\"Rina Halim\",\"password\":\"$OWNER_PW\"}"
check 'd["user"]["email"] == "rina@example.test" and d["user"]["is_owner"] is True' "setup did not return owner record"
refused_jar "$OWNER_JAR" POST /auth/setup 409 already_configured '{"password":"another-password-1"}'
echo "owner claimed; second setup returned already_configured"

# 3. GET /api/me without cookie is 401; with cookie is 200
say "3. sign-in enforcement on /api/me"
refused_jar none GET /me 401 unauthenticated
call_jar "$OWNER_JAR" GET /me 200
check 'd["user"]["email"] == "rina@example.test"' "/api/me did not identify owner"
echo "unauthenticated 401, authenticated 200"

# 4a. Second person created and signs in
say "4. second person signs in"
OP_PW="operator-secret-1"
call_jar "$OWNER_JAR" POST /users 201 "{\"email\":\"sari@example.test\",\"display_name\":\"Sari Dewi\",\"is_owner\":false,\"password\":\"$OP_PW\"}"
OP_ID=$(id_of 'd["id"]')
call_jar "$OP_JAR" POST /auth/login 200 "{\"email\":\"sari@example.test\",\"password\":\"$OP_PW\"}"
check 'd["user"]["email"] == "sari@example.test"' "operator sign-in did not return operator record"
echo "operator $OP_ID created and signed in"

# 5. Origin and CSRF checks
say "5. origin and CSRF checks"
refused_jar none POST /auth/login 404 not_found '{"email":"rina@example.test","password":"x"}' -H 'Origin: http://evil.test'
refused_jar "$OWNER_JAR" POST /projects 403 csrf_rejected '{"name":"Evil","description":""}' -H 'Sec-Fetch-Site: cross-site'
: >"$WORK/headers.txt"
code=$(curl -sS -D "$WORK/headers.txt" -o "$WORK/resp.json" -w '%{http_code}' -X POST \
  -b "$OWNER_JAR" -H 'Content-Type: text/plain' --data 'name=Evil' "$BASE/projects")
[ "$code" = "403" ] || fail "text/plain CSRF check answered $code, expected 403"
[ "$(json 'd["error"]["code"]')" = "csrf_rejected" ] || fail "text/plain did not return csrf_rejected"
echo "evil origin 404; Sec-Fetch-Site and text/plain 403 csrf_rejected"

# 6. Owner opens second session, changes password (first ends second, new password works)
say "6. change own password ends other session"
call_jar "$OWNER_OTHER_JAR" POST /auth/login 200 "{\"email\":\"rina@example.test\",\"password\":\"$OWNER_PW\"}"
NEW_OWNER_PW="owner-secret-password-2"
call_jar "$OWNER_JAR" POST /auth/password 204 "{\"current_password\":\"$OWNER_PW\",\"new_password\":\"$NEW_OWNER_PW\"}"
call_jar "$OWNER_JAR" GET /me 200
refused_jar "$OWNER_OTHER_JAR" GET /me 401 unauthenticated
call_jar "$OWNER_OTHER_JAR" POST /auth/login 200 "{\"email\":\"rina@example.test\",\"password\":\"$NEW_OWNER_PW\"}"
echo "other session ended; new password signed in"

# 7. Disabling second person ends their session
say "7. disable second person ends session"
call_jar "$OWNER_JAR" PATCH "/users/$OP_ID" 200 '{"disabled":true}'
refused_jar "$OP_JAR" GET /me 401 unauthenticated
echo "disabled operator immediately rejected"

# 4b. Eleven wrong passwords trigger 429 rate_limited with Retry-After (run right before restart)
say "4b. rate limit after 10 failed sign-ins"
for _ in $(seq 1 10); do
  refused_jar none POST /auth/login 401 invalid_credentials '{"email":"sari@example.test","password":"wrong-password"}'
done
refused_jar none POST /auth/login 429 rate_limited '{"email":"sari@example.test","password":"wrong-password"}'
grep -qi '^Retry-After:[[:space:]]*[0-9]' "$WORK/headers.txt" || fail "429 response missing Retry-After header"
echo "11th wrong password answered 429 rate_limited with Retry-After"

# 8. CLI set-password resets password on stopped data folder and new password signs in
say "8. CLI mangest set-password"
stop_server
RESET_PW="owner-reset-via-cli-3"
printf '%s\n' "$RESET_PW" | "$BIN" set-password --data "$WORK/data" --email rina@example.test >/dev/null
start_server
rm -f "$OWNER_JAR"
call_jar "$OWNER_JAR" POST /auth/login 200 "{\"email\":\"rina@example.test\",\"password\":\"$RESET_PW\"}"
echo "CLI set-password reset signed in on restarted server"

# 9. Runs ?since= filter against real sample-repo-3 run
say "9. GET runs ?since= filter"
call_jar "$OWNER_JAR" POST /projects/1/servers 201 '{"name":"local-1","connection":"local"}'
LOCAL_ID=$(id_of 'd["id"]')
call_jar "$OWNER_JAR" POST /projects/1/repositories 201 "{\"name\":\"pack\",\"url\":\"$PACK\"}"
REPO_ID=$(id_of 'd["id"]')
call_jar "$OWNER_JAR" POST /projects/1/runs 202 "{\"repository_id\":$REPO_ID,\"playbook\":\"playbooks/show-values.yml\",\"server_ids\":[$LOCAL_ID]}"
RUN_ID=$(id_of 'd["id"]')
wait_run /projects/1/runs "$RUN_ID" succeeded
call_jar "$OWNER_JAR" GET "/projects/1/runs?since=2099-01-01T00:00:00Z" 200
check 'd["runs"] == []' "future ?since= should return no runs"
refused_jar "$OWNER_JAR" GET "/projects/1/runs?since=not-a-date" 422 validation_error
check 'd["error"]["details"]["field"] == "since"' "bad ?since= did not name field since"
echo "?since= future empty, invalid 422 on since"

# 10. Non-loopback --listen without --allow-remote exits 2
say "10. 0.0.0.0 without --allow-remote exits 2"
stop_server
BAD_PORT=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
set +e
"$BIN" --listen "0.0.0.0:$BAD_PORT" --data "$WORK/data-remote" >"$WORK/remote.log" 2>&1
RC=$?
set -e
[ "$RC" -eq 2 ] || fail "--listen 0.0.0.0:$BAD_PORT without --allow-remote exited $RC, expected 2"
echo "exited 2 as required"

printf '\nDEMO PASSED\n'

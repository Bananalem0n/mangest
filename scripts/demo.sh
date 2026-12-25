#!/usr/bin/env bash
# The motivating case, end to end, through the API only:
# add this machine as a server, connect the sample repository, run the
# playbook that fetches a file, and download that file.
# Exits 0 only if the downloaded file is identical to the original.
# Frozen. Building agents run this script and may not change it.
#
# MANGEST_BIN=/path/to/mangest scripts/demo.sh   tests an existing binary
# instead of building one.
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT=$PWD

for tool in git ansible-playbook curl python3; do
  command -v "$tool" >/dev/null || { echo "FAIL: $tool is not on PATH"; exit 1; }
done

WORK=$(mktemp -d "${TMPDIR:-/tmp}/mangest-demo.XXXXXX")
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
fail() { echo "FAIL: $1"; exit 1; }

# json FILE EXPR: print the value of a Python expression over the parsed
# JSON in FILE, bound to the name d. Booleans print as true/false.
# EXPR is always a literal written in this script, never data from a
# response, so eval only ever runs code that is already in this file.
json() {
  python3 - "$1" "$2" <<'PY'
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

say "build"
if [ -n "${MANGEST_BIN:-}" ]; then
  BIN=$MANGEST_BIN
  echo "using $BIN"
else
  BIN="$WORK/mangest"
  go build -o "$BIN" ./cmd/mangest
  echo "built"
fi

say "prepare a sample repository and a file to fetch"
cp -R "$ROOT/examples/sample-repo" "$WORK/sample-repo"
git -C "$WORK/sample-repo" init -q -b main
git -C "$WORK/sample-repo" add -A
git -C "$WORK/sample-repo" -c user.name=demo -c user.email=demo@example.invalid \
  commit -q -m "sample playbooks"
REPO_HEAD=$(git -C "$WORK/sample-repo" rev-parse HEAD)
mkdir -p "$WORK/remote"
python3 - "$WORK/remote/report.txt" <<'PY'
import secrets, sys
with open(sys.argv[1], "w") as f:
    f.write("mangest demo report\n")
    f.write(secrets.token_hex(32) + "\n")
PY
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
[ "$(json "$WORK/resp.json" 'd["ansible_version"] is not None and d["git_version"] is not None')" = "true" ] \
  || fail "health does not report git and Ansible versions"
echo "up on port $PORT"

say "add this machine as a server"
call POST /servers 201 '{"name": "this-machine", "connection": "local", "groups": ["demo"]}'
SERVER_ID=$(json "$WORK/resp.json" 'd["id"]')
[ "$(json "$WORK/resp.json" 'd["test"]["status"]')" = "passed" ] \
  || { cat "$WORK/resp.json"; echo; fail "the connection test did not pass"; }
echo "server $SERVER_ID, connection test passed"

say "connect the repository"
call POST /repositories 201 "{\"name\": \"sample\", \"url\": \"$WORK/sample-repo\"}"
REPO_ID=$(json "$WORK/resp.json" 'd["id"]')
[ "$(json "$WORK/resp.json" 'd["commit"]')" = "$REPO_HEAD" ] || fail "the repository object has the wrong commit"
[ "$(json "$WORK/resp.json" 'd["writable"]')" = "false" ] || fail "the repository must not be writable"
call GET "/repositories/$REPO_ID/scan" 200
[ "$(json "$WORK/resp.json" '"playbooks/fetch-file.yml" in [p["path"] for p in d["playbooks"]]')" = "true" ] \
  || fail "the scan did not find playbooks/fetch-file.yml"
echo "repository $REPO_ID, scan found the playbook"

say "run the playbook"
call POST /runs 202 "{\"repository_id\": $REPO_ID, \"playbook\": \"playbooks/fetch-file.yml\", \"server_ids\": [$SERVER_ID], \"arguments\": {\"source_path\": \"$WORK/remote/report.txt\"}}"
RUN_ID=$(json "$WORK/resp.json" 'd["id"]')
STATUS=running
for _ in $(seq 1 240); do
  call GET "/runs/$RUN_ID" 200
  STATUS=$(json "$WORK/resp.json" 'd["status"]')
  [ "$STATUS" = "running" ] || break
  sleep 0.5
done
if [ "$STATUS" != "succeeded" ]; then
  cat "$WORK/resp.json"; echo
  echo "--- run output"
  curl -sS "$BASE/runs/$RUN_ID/output?format=text" || true
  fail "run $RUN_ID ended as $STATUS, expected succeeded"
fi
[ "$(json "$WORK/resp.json" 'd["commit"]')" = "$REPO_HEAD" ] || fail "the run recorded the wrong commit"
RESULT=$(json "$WORK/resp.json" 'd["results"][0]["status"]')
case "$RESULT" in
  ok|changed) ;;
  *) fail "the server's result is $RESULT, expected ok or changed" ;;
esac
echo "run $RUN_ID succeeded, server result: $RESULT"

say "download the fetched file"
call GET "/runs/$RUN_ID/artifacts" 200
[ "$(json "$WORK/resp.json" '[a["path"] for a in d["artifacts"]] == ["report.txt"]')" = "true" ] \
  || { cat "$WORK/resp.json"; echo; fail "expected exactly one artifact named report.txt"; }
code=$(curl -sS -o "$WORK/downloaded.txt" -w '%{http_code}' "$BASE/runs/$RUN_ID/artifacts/report.txt")
[ "$code" = "200" ] || fail "the download answered $code"
cmp -s "$WORK/remote/report.txt" "$WORK/downloaded.txt" || fail "the downloaded file differs from the original"
echo "downloaded file is identical to the original"

say "the repository was not written to"
[ "$(git -C "$WORK/sample-repo" rev-parse HEAD)" = "$REPO_HEAD" ] || fail "the repository's HEAD moved"
[ -z "$(git -C "$WORK/sample-repo" status --porcelain)" ] || fail "the repository has changes"
[ "$(git -C "$WORK/sample-repo" for-each-ref | wc -l | tr -d ' ')" = "1" ] || fail "the repository has new refs"
echo "ok"

printf '\nDEMO PASSED\n'

#!/usr/bin/env bash
# Remakes this folder's fixture with the slice-1 program: builds branch
# slice-1, lets it make a data folder on this machine (three servers and two
# repositories, the newest of each deleted again, and two runs), saves what
# its API answers, and keeps its database file as it wrote it, its write-ahead
# log folded in. Nothing runs over SSH. Work happens in a temporary folder,
# whose path is the sample repository's url in the fixture. In the saved files
# the parts of that path that named the machine are zeros.
#
# Branch slice-1 is not in this repository, so the script only records how the
# fixture was made.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(git -C "$HERE" rev-parse --show-toplevel)
W=$(mktemp -d "${TMPDIR:-/tmp}/mangest-slice1.XXXXXX")
W=$(cd "$W" && pwd -P)
trap 'rm -rf "$W"' EXIT
mkdir -p "$W/src"

git -C "$REPO" archive slice-1 | tar -x -C "$W/src"
(cd "$W/src" && go build -o "$W/mangest" ./cmd/mangest)

cp -R "$W/src/examples/sample-repo" "$W/sample"
git -C "$W/sample" init -q -b main
git -C "$W/sample" add -A
GIT_AUTHOR_DATE=2026-12-06T00:00:00Z GIT_COMMITTER_DATE=2026-12-06T00:00:00Z \
  git -C "$W/sample" -c user.name=demo -c user.email=demo@example.invalid commit -q -m "sample playbooks"

PORT=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
BASE="http://127.0.0.1:$PORT/api"
"$W/mangest" --listen "127.0.0.1:$PORT" --data "$W/data" >"$W/mangest.log" 2>&1 &
PID=$!
trap 'kill $PID 2>/dev/null || true; rm -rf "$W"' EXIT
for _ in $(seq 1 50); do curl -fsS -o /dev/null "$BASE/health" 2>/dev/null && break; sleep 0.2; done

call() {
  method=$1 path=$2 expected=$3 body=${4:-}
  args=(-sS -o "$W/resp.json" -w '%{http_code}' -X "$method")
  [ -n "$body" ] && args+=(-H 'Content-Type: application/json' --data "$body")
  code=$(curl "${args[@]}" "$BASE$path")
  [ "$code" = "$expected" ] || { echo "$method $path answered $code" >&2; cat "$W/resp.json" >&2; exit 1; }
}
wait_run() {
  for _ in $(seq 1 240); do
    call GET "/runs/$1" 200
    grep -q '"status":"running"' "$W/resp.json" || return 0
    sleep 0.5
  done
  echo "run $1 did not end" >&2; exit 1
}

# The deleted server and repository are the newest, so only the id counter
# remembers that ids 3 and 2 were given out.
call POST /servers 201 '{"name": "this-machine", "connection": "local", "groups": ["web", "prod"]}'
call POST /servers 201 '{"name": "spare", "connection": "local", "groups": ["db"]}'
call POST /servers 201 '{"name": "gone", "connection": "local"}'
call DELETE /servers/3 204
call POST /repositories 201 "{\"name\": \"sample\", \"url\": \"$W/sample\"}"
call POST /repositories 201 "{\"name\": \"gone-repo\", \"url\": \"$W/sample\"}"
call DELETE /repositories/2 204
call POST /runs 202 '{"repository_id": 1, "playbook": "playbooks/ping.yml", "server_ids": [1, 2]}'
wait_run 1
call POST /runs 202 '{"repository_id": 1, "playbook": "playbooks/web-only.yml", "server_ids": [2], "tags": ["a"], "timeout_seconds": 600}'
wait_run 2

rm -rf "$HERE/answers" "$HERE/mangest.db"
mkdir -p "$HERE/answers"
for p in servers servers/1 servers/2 repositories repositories/1 runs runs/1 runs/2; do
  call GET "/$p" 200
  cp "$W/resp.json" "$HERE/answers/$(echo "$p" | tr / -).json"
done
kill -TERM $PID
wait $PID || true
sqlite3 "$W/data/mangest.db" 'PRAGMA wal_checkpoint(TRUNCATE);' >/dev/null
cp "$W/data/mangest.db" "$HERE/mangest.db"

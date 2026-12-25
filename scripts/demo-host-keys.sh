#!/usr/bin/env bash
# Host keys (docs/api-slice-7.md, "Host keys"; ruling D13), end to end on
# bin/mangest, through the API. Nothing connects to any host: a stand-in
# ssh-keyscan prints made-up key lines, and a stand-in ssh notes how it was
# called and refuses, so the demo can see which known-hosts file a run read.
#
#   scan, confirm (refused without a fingerprint and with a wrong one),
#   one file per server, port 22 and 2222 on one host, a run and a test
#   refused for a server not confirmed, a run's own known-hosts file, an
#   address change losing the confirmation, and the upgrade of servers from
#   before migration 0027.
#
# MANGEST_BIN=/path/to/mangest scripts/demo-host-keys.sh   tests that binary
# instead of building one.
set -euo pipefail
cd "$(dirname "$0")/.."

for tool in git ansible-playbook curl python3; do
  command -v "$tool" >/dev/null || { echo "FAIL: $tool is not on PATH"; exit 1; }
done

TMP=${TMPDIR:-/tmp}
WORK=$(mktemp -d "${TMP%/}/mangest-demo-hostkeys.XXXXXX")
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

# Made-up keys: base64 of any bytes, and the SHA256 fingerprint of those.
key() { printf 'made-up host key %s' "$1" | base64 | tr -d '\n'; }
fp() { printf 'SHA256:%s' "$(printf 'made-up host key %s' "$1" | openssl dgst -sha256 -binary | base64 | tr -d '=\n')"; }
scan() { printf '%s\n' "$@" >"$WORK/keys"; }

start() {
  "$BIN" --listen "127.0.0.1:$PORT" --data "$WORK/data" >>"$WORK/mangest.log" 2>&1 &
  PID=$!
  for _ in $(seq 1 50); do
    curl -fsS -o /dev/null "$BASE/health" 2>/dev/null && return 0
    kill -0 "$PID" 2>/dev/null || fail "mangest exited during start"
    sleep 0.2
  done
  fail "mangest did not answer within 10 seconds"
}
stop() {
  kill "$PID" && wait "$PID" 2>/dev/null || true
  PID=""
}

say "build"
if [ -n "${MANGEST_BIN:-}" ]; then
  BIN=$MANGEST_BIN
else
  BIN="$WORK/mangest"
  nice -n 15 go build -o "$BIN" ./cmd/mangest
fi
echo "using $BIN"

say "stand-ins for ssh-keyscan and ssh, first on PATH"
mkdir "$WORK/bin"
cat >"$WORK/bin/ssh-keyscan" <<EOF
#!/bin/sh
printf '%s\n' "\$*" >> '$WORK/keyscan-calls'
cat '$WORK/keys'
EOF
cat >"$WORK/bin/ssh" <<EOF
#!/bin/sh
printf '%s\n' "\$*" >> '$WORK/ssh-calls'
echo "ssh: stand-in, refusing" >&2
exit 255
EOF
chmod 755 "$WORK/bin/ssh-keyscan" "$WORK/bin/ssh"
export PATH="$WORK/bin:$PATH"
export ANSIBLE_SSH_EXECUTABLE="$WORK/bin/ssh"
scan "x ssh-ed25519 $(key ed)" "x ssh-rsa $(key rsa)" "x ecdsa-sha2-nistp256 $(key ecdsa)"
echo "ok"

say "start mangest"
PORT=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
BASE="http://127.0.0.1:$PORT/api"
P=/projects/1
start
echo "up on port $PORT"

say "an ssh server is added without connecting"
call POST "$P/servers" 201 '{"name": "web-1", "connection": "ssh", "address": "192.0.2.10", "ssh_user": "deploy", "ssh_key_path": "/k"}'
export WEB1; WEB1=$(json 'd["id"]')
check 'd["status"] == "not_tested" and d["host_key_state"] == "none" and d["test"]["checks"] == []' "a new ssh server was tested or has a key"
echo "web-1 is $WEB1, not tested, host_key_state none"

say "a scan only looks"
call POST "$P/servers/$WEB1/host-key-probe" 200
check 'len(d["keys"]) == 3 and d["port"] == 22 and d["confirmed_fingerprint"] == ""' "the scan answered $(cat "$WORK/resp.json")"
[ ! -e "$WORK/data/projects/1/known_hosts.d" ] || fail "a scan wrote a file"
echo "three keys, nothing written"

say "confirming needs the fingerprint, and the right one"
refused POST "$P/servers/$WEB1/trust-host-key" 422 validation_error '{}'
refused POST "$P/servers/$WEB1/trust-host-key" 409 host_key_mismatch "{\"fingerprint\": \"$(fp nobody)\"}"
[ ! -e "$WORK/data/projects/1/known_hosts.d/$WEB1" ] || fail "a refused confirm wrote a file"
call POST "$P/servers/$WEB1/trust-host-key" 200 "{\"fingerprint\": \"$(fp rsa)\"}"
FILE="$WORK/data/projects/1/known_hosts.d/$WEB1"
[ "$(cat "$FILE")" = "192.0.2.10 ssh-rsa $(key rsa)" ] || fail "web-1's file holds: $(cat "$FILE")"
# BSD and GNU stat interpret -f differently. Compare only the permission bits.
MODE=$(python3 -c 'import os, stat, sys; print("%o" % stat.S_IMODE(os.stat(sys.argv[1]).st_mode))' "$FILE")
[ "$MODE" = "600" ] || fail "web-1's file is mode $MODE, not 600"
call GET "$P/servers/$WEB1" 200
check 'd["host_key_state"] == "confirmed" and d["host_key_type"] == "ssh-rsa"' "web-1 is not confirmed"
echo "one line, the rsa key, mode 600"

say "port 2222 on the same host keeps a key of its own"
call POST "$P/servers" 201 '{"name": "web-2", "connection": "ssh", "address": "192.0.2.10", "ssh_port": 2222, "ssh_user": "deploy", "ssh_key_path": "/k"}'
export WEB2; WEB2=$(json 'd["id"]')
scan "x ssh-ed25519 $(key other)"
call POST "$P/servers/$WEB2/trust-host-key" 200 "{\"fingerprint\": \"$(fp other)\"}"
[ "$(cat "$WORK/data/projects/1/known_hosts.d/$WEB2")" = "[192.0.2.10]:2222 ssh-ed25519 $(key other)" ] || fail "web-2's file is wrong"
[ "$(cat "$FILE")" = "192.0.2.10 ssh-rsa $(key rsa)" ] || fail "confirming web-2 changed web-1's file"
echo "web-1 untouched"

say "a run and a test of a server not confirmed are refused"
# A play that logs in to its hosts, so ssh (the stand-in) is really called.
PACK="$WORK/pack"
mkdir -p "$PACK/playbooks"
printf '%s\n' '- hosts: all' '  gather_facts: false' '  tasks:' '    - ansible.builtin.ping:' >"$PACK/playbooks/ping.yml"
git -C "$PACK" init -q -b main
git -C "$PACK" add -A
git -C "$PACK" -c user.name=demo -c user.email=demo@example.invalid commit -q -m "a play"
call POST "$P/repositories" 201 "{\"name\": \"pack\", \"url\": \"$PACK\"}"
export REPO; REPO=$(json 'd["id"]')
call POST "$P/servers" 201 '{"name": "web-3", "connection": "ssh", "address": "192.0.2.13", "ssh_user": "deploy", "ssh_key_path": "/k"}'
export WEB3; WEB3=$(json 'd["id"]')
refused POST "$P/runs" 409 host_key_untrusted "{\"repository_id\": $REPO, \"playbook\": \"playbooks/ping.yml\", \"server_ids\": [$WEB3]}"
check 'd["error"]["details"]["servers"] == [{"id": int(E["WEB3"]), "name": "web-3"}]' "details do not name web-3"
refused POST "$P/servers/$WEB3/test" 409 host_key_untrusted
call GET "$P/runs" 200
check 'd["runs"] == []' "a refused run was recorded"
echo "refused, nothing recorded"

say "a run's ssh reads a file of its own, with its servers' keys only"
call POST "$P/runs" 202 "{\"repository_id\": $REPO, \"playbook\": \"playbooks/ping.yml\", \"server_ids\": [$WEB2]}"
export RUN; RUN=$(json 'd["id"]')
for _ in $(seq 1 240); do
  call GET "$P/runs/$RUN" 200
  [ "$(json 'd["status"]')" = running ] || break
  sleep 0.5
done
RUNFILE="$WORK/data/runs/$RUN/known_hosts"
[ "$(cat "$RUNFILE")" = "[192.0.2.10]:2222 ssh-ed25519 $(key other)" ] || fail "the run's file holds: $(cat "$RUNFILE")"
grep -q "UserKnownHostsFile=\"*$RUNFILE" "$WORK/ssh-calls" || fail "the stand-in ssh was not given the run's file: $(cat "$WORK/ssh-calls")"
grep -q 'StrictHostKeyChecking=yes' "$WORK/ssh-calls" || fail "ssh was not strict"
echo "the run's file holds web-2's line alone; ssh read it, strictly (and the stand-in refused)"

say "changing the address loses the confirmation"
call PATCH "$P/servers/$WEB1" 200 '{"address": "192.0.2.11"}'
check 'd["host_key_state"] == "none" and d["host_key_fingerprint"] == ""' "web-1 kept its key"
[ ! -e "$FILE" ] || fail "web-1's file is still there"
call GET "$P/events" 200
check 'any(e["action"] == "server.host_key_invalidated" and e["changes"]["reason"] == [None, "address_changed"] for e in d["events"])' "no server.host_key_invalidated with reason address_changed"
echo "gone, with server.host_key_invalidated"

say "the upgrade of servers from before host keys"
stop
mkdir -p "$WORK/data/projects/1"
printf '%s\n' "192.0.2.11 ssh-ed25519 $(key old)" "192.0.2.13 ssh-ed25519 $(key seen)" >"$WORK/data/projects/1/known_hosts"
python3 - "$WORK/data/mangest.db" "$WEB1" "$WEB3" "$(fp old)" <<'PY'
import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
# As migration 0027 leaves a server that was there before it: web-1 trusted
# by the old call with the key the old file has, web-3 never trusted.
db.execute("UPDATE servers SET host_key_upgrade = 1, host_key_trusted = 1, host_key_fingerprint = ?, host_key_address = '', host_key_port = 0 WHERE id = ?", (sys.argv[4], int(sys.argv[2])))
db.execute("UPDATE servers SET host_key_upgrade = 1 WHERE id = ?", (int(sys.argv[3]),))
db.commit()
PY
start
call GET "$P/servers/$WEB1" 200
check 'd["host_key_state"] == "confirmed"' "web-1, trusted with the old file's key, is not confirmed"
call GET "$P/servers/$WEB3" 200
check 'd["host_key_state"] == "seen" and not d["host_key_trusted"]' "web-3, never trusted, is not seen"
grep -q 'host keys: 1 of 2 servers from before need their host key confirmed' "$WORK/mangest.log" || fail "no log line saying how many need confirming"
[ "$(cat "$WORK/data/projects/1/known_hosts")" = "$(printf '%s\n' "192.0.2.11 ssh-ed25519 $(key old)" "192.0.2.13 ssh-ed25519 $(key seen)")" ] || fail "the upgrade wrote the old file"
echo "web-1 confirmed with its one line, web-3 seen, old file untouched"

say "no repository was written to; the only ssh called was the stand-in"
[ -z "$(git -C "$PACK" status --porcelain)" ] || fail "$PACK has changes"
[ "$(wc -l <"$WORK/ssh-calls" | tr -d ' ')" -ge 1 ] || fail "the run never reached the stand-in ssh"
echo "ok"

stop
printf '\nDEMO HOST KEYS PASSED\n'

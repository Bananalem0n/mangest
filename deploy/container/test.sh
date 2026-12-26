#!/usr/bin/env bash
# Builds the container image and checks that a container made from it works:
# it runs as its own user, finds git and Ansible, forces sign-in, keeps its
# data in the volume across a restart and stops cleanly. Everything it makes
# (image tag, container, volume) is removed at the end.
#
# Needs docker or podman, and network access for the build. It is not part of
# scripts/check-alpha.sh for that reason.
#
# deploy/container/test.sh
#
# Set MANGEST_IMAGE to check an image that is already built, and
# CONTAINER_TOOL to choose the program (default: docker, else podman).
set -euo pipefail
cd "$(dirname "$0")/../.."

tool=${CONTAINER_TOOL:-}
if [ -z "$tool" ]; then
  if command -v docker >/dev/null 2>&1; then
    tool=docker
  elif command -v podman >/dev/null 2>&1; then
    tool=podman
  else
    echo "FAIL: neither docker nor podman is installed." >&2
    exit 1
  fi
fi

id=mangest-test-$$
image=${MANGEST_IMAGE:-}
built=0
cleanup() {
  "$tool" rm -f "$id" >/dev/null 2>&1 || true
  "$tool" volume rm "$id" >/dev/null 2>&1 || true
  if [ "$built" = 1 ]; then "$tool" rmi "$image" >/dev/null 2>&1 || true; fi
}
trap cleanup EXIT

fail() {
  echo "FAIL: $1" >&2
  echo "--- container log" >&2
  # The setup token is a credential, so it is not copied into a CI log.
  "$tool" logs "$id" 2>&1 | sed -E 's/setup_token=[^ ]+/setup_token=[hidden]/' >&2 || true
  exit 1
}
step() { printf '\n== %s\n' "$1"; }

version=$(tr -d '[:space:]' <VERSION)

if [ -z "$image" ]; then
  image=mangest:test-$$
  step "build the image"
  # --load: with a buildx builder that runs in a container, the result
  # otherwise stays in the build cache. podman has no such flag and needs none.
  load=()
  if "$tool" build --help 2>/dev/null | grep -q -- '--load'; then load=(--load); fi
  "$tool" build ${load[@]+"${load[@]}"} -f deploy/container/Dockerfile -t "$image" .
  built=1
fi

step "the binary says its version"
got=$("$tool" run --rm "$image" --version)
[ "$got" = "mangest $version" ] || fail "--version says '$got', want 'mangest $version'"

step "the image runs as its own user, not root"
uid=$("$tool" run --rm --entrypoint id "$image" -u)
[ "$uid" = 10001 ] || fail "the image runs as uid $uid, want 10001"

start() {
  "$tool" run -d --name "$id" -p 127.0.0.1::8080 -v "$id:/var/lib/mangest" "$image" >/dev/null
  port=$("$tool" port "$id" 8080/tcp | head -n 1 | sed 's/.*://')
  [ -n "$port" ] || fail "the container has no published port"
  base=http://127.0.0.1:$port
  for _ in $(seq 1 60); do
    if curl -fsS -m 2 "$base/api/health" >/dev/null 2>&1; then return 0; fi
    sleep 0.5
  done
  fail "/api/health did not answer within 30 seconds"
}

step "start a container with a new volume"
start
health=$(curl -fsS -m 5 "$base/api/health")
echo "$health"

step "health: the version, git and Ansible"
python3 - "$health" "$version" <<'PY' || fail "the health reply is not what a working container gives"
import json, sys
h = json.loads(sys.argv[1])
want = sys.argv[2]
problems = []
if h.get("status") != "ok": problems.append("status is %r" % h.get("status"))
if h.get("version") != want: problems.append("version is %r, want %r" % (h.get("version"), want))
if not h.get("git_version"): problems.append("git was not found")
if not h.get("ansible_version"): problems.append("ansible was not found")
if h.get("ansible_playbook_present") is not True: problems.append("ansible-playbook was not found")
for p in problems: print("  " + p)
sys.exit(1 if problems else 0)
PY

step "the other programs a run needs are on PATH"
# shellcheck disable=SC2016  # $p is for the shell inside the container
"$tool" exec "$id" sh -c 'for p in ansible-inventory ssh ssh-keyscan; do command -v "$p" >/dev/null || { echo "missing: $p"; exit 1; }; done' ||
  fail "a program is missing from the image"

step "Ansible runs as that user, with its home in the volume"
# Kept in a variable, not piped into grep -q: grep would stop reading at the
# first match, and with pipefail the writer's broken pipe would fail the step.
out=$("$tool" exec "$id" ansible localhost -m ansible.builtin.ping 2>&1) ||
  fail "ansible could not run a module inside the container: $out"
case "$out" in
  *'"ping": "pong"'*) ;;
  *) fail "ansible did not answer the ping: $out" ;;
esac

step "sign-in is forced: an API call without a session is refused"
code=$(curl -s -m 5 -o /dev/null -w '%{http_code}' "$base/api/projects")
[ "$code" = 401 ] || fail "GET /api/projects without a session answered $code, want 401"

step "the page is served"
code=$(curl -s -m 5 -o /dev/null -w '%{http_code}' "$base/")
[ "$code" = 200 ] || fail "GET / answered $code, want 200"

step "the log offers a one-time setup token"
logs=$("$tool" logs "$id" 2>&1)
case "$logs" in
  *setup_token=*) ;;
  *) fail "no setup_token in the log of a new install" ;;
esac

step "the image's own health command passes"
"$tool" exec "$id" python3 -c "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8080/api/health', timeout=4)" ||
  fail "the health command failed inside the container"

step "the data and the master key are in the volume, readable by mangest only"
mode=$("$tool" exec "$id" stat -c '%a %U' /var/lib/mangest/data/master.key)
[ "$mode" = "600 mangest" ] || fail "master.key is '$mode', want '600 mangest'"
key_before=$("$tool" exec "$id" sha256sum /var/lib/mangest/data/master.key | cut -d' ' -f1)

step "it stops cleanly on SIGTERM"
"$tool" stop -t 20 "$id" >/dev/null
code=$("$tool" inspect -f '{{.State.ExitCode}}' "$id")
[ "$code" = 0 ] || fail "the container ended with exit code $code after SIGTERM, want 0"
"$tool" rm "$id" >/dev/null

step "a new container on the same volume keeps the master key"
start
key_after=$("$tool" exec "$id" sha256sum /var/lib/mangest/data/master.key | cut -d' ' -f1)
[ "$key_before" = "$key_after" ] || fail "the master key changed across a restart: the data is not in the volume"

printf '\nCONTAINER TEST PASSED (%s, %s)\n' "$tool" "$image"

#!/usr/bin/env bash
# Builds the container image and checks that a container made from it works:
# it runs as its own user, finds git and Ansible, forces sign-in, runs a
# playbook, keeps its data in the volume across a restart and stops cleanly.
# Then it does the same run in the container compose.yaml makes. Everything it
# makes (image tag, containers, volumes, network) is removed at the end.
#
# Needs docker or podman, and network access for the build. It is not part of
# scripts/check-alpha.sh for that reason; CI runs it as its own job.
#
# deploy/container/test.sh
#
# Set MANGEST_IMAGE to check an image that is already built, CONTAINER_TOOL to
# choose the program (default: docker, else podman), and MANGEST_TEST_NAME to
# change how the names of what it makes begin (default: mangest-test).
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

id=${MANGEST_TEST_NAME:-mangest-test}-$$
image=${MANGEST_IMAGE:-}
built=0
# The container that fail shows the log of.
current=$id
compose=()
compose_up=0
cleanup() {
  if [ "$compose_up" = 1 ]; then "${compose[@]}" down -v >/dev/null 2>&1 || true; fi
  "$tool" rm -f "$id" >/dev/null 2>&1 || true
  "$tool" volume rm "$id" >/dev/null 2>&1 || true
  if [ "$built" = 1 ]; then "$tool" rmi "$image" >/dev/null 2>&1 || true; fi
}
trap cleanup EXIT

fail() {
  echo "FAIL: $1" >&2
  echo "--- container log" >&2
  # The setup token is a credential, so it is not copied into a CI log.
  "$tool" logs "$current" 2>&1 | sed -E 's/setup_token=[^ ]+/setup_token=[hidden]/' >&2 || true
  exit 1
}
step() { printf '\n== %s\n' "$1"; }

version=$(tr -d '[:space:]' <VERSION)

if [ -z "$image" ]; then
  image=$id
  step "build the image"
  # --load: with a buildx builder that runs in a container, the result
  # otherwise stays in the build cache. podman has no such flag and needs none.
  load=()
  case "$("$tool" build --help 2>/dev/null)" in *--load*) load=(--load) ;; esac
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

# real_run CONTAINER BASE: claims the owner account with the setup token, as a
# person would, then connects examples/sample-repo and runs its playbook that
# fetches a file, against the container itself.
real_run() {
  local token
  COPYFILE_DISABLE=1 tar -C examples -cf - sample-repo |
    "$tool" exec -i "$1" tar -xf - -C /var/lib/mangest || fail "the sample repository could not be copied in"
  "$tool" exec "$1" sh -c 'cd /var/lib/mangest/sample-repo && git init -q -b main && git add -A &&
    git -c user.name=test -c user.email=test@example.invalid commit -q -m "sample playbooks"' ||
    fail "git could not make the sample repository"
  # In the environment, not an argument, so that no process list shows it.
  token=$("$tool" logs "$1" 2>&1 | sed -n 's/.*setup_token=\([A-Za-z0-9_-]*\).*/\1/p' | tail -n 1)
  SETUP_TOKEN=$token WANT=$("$tool" exec "$1" cat /etc/os-release) python3 - "$2" <<'PY' || fail "a playbook could not be run through mangest"
import http.cookiejar, json, os, secrets, sys, time, urllib.error, urllib.request

base = sys.argv[1] + "/api"
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

def call(path, body=None):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(base + path, data, {"Content-Type": "application/json"} if data else {})
    try:
        with opener.open(req, timeout=90) as r:
            return r.read().decode()
    except urllib.error.HTTPError as e:
        sys.exit("  %s answered %d: %s" % (path, e.code, e.read().decode()))

call("/auth/setup", {"email": "owner@example.test", "display_name": "Owner",
                     "password": secrets.token_urlsafe(16), "setup_token": os.environ["SETUP_TOKEN"]})
server = json.loads(call("/projects/1/servers", {"name": "this-container", "connection": "local"}))
if server["test"]["status"] != "passed":
    sys.exit("  the connection test did not pass: %s" % server["test"])
repo = json.loads(call("/projects/1/repositories", {"name": "sample", "url": "/var/lib/mangest/sample-repo"}))
run = json.loads(call("/projects/1/runs", {
    "repository_id": repo["id"], "playbook": "playbooks/fetch-file.yml",
    "server_ids": [server["id"]], "arguments": {"source_path": "/etc/os-release"}}))
path = "/projects/1/runs/%d" % run["id"]
end = time.monotonic() + 120
while run["status"] == "running" and time.monotonic() < end:
    time.sleep(0.5)
    run = json.loads(call(path))
output = call(path + "/output?format=text")
print(output)
if run["status"] != "succeeded":
    sys.exit("  the run ended as %s, want succeeded" % run["status"])
if "TASK [Fetch the file into the run's artifacts folder]" not in output or "failed=0" not in output:
    sys.exit("  the run's output does not show the playbook")
if call(path + "/artifacts/os-release").strip() != os.environ["WANT"].strip():
    sys.exit("  the file the playbook fetched is not the container's own")
PY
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
"$tool" exec "$id" sh -c 'for p in ansible ansible-playbook ansible-inventory git ssh ssh-keyscan scp sftp; do command -v "$p" >/dev/null || { echo "missing: $p"; exit 1; }; done' ||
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
# The page names its script by a hash, so this also shows that the page was
# built and copied whole.
script=$(curl -fsS -m 5 "$base/" | sed -n 's/.*src="\(\/assets\/[^"]*\.js\)".*/\1/p')
[ -n "$script" ] || fail "the page at / names no script: it is not the built page"
code=$(curl -s -m 5 -o /dev/null -w '%{http_code}' "$base$script")
[ "$code" = 200 ] || fail "GET $script answered $code, want 200"

step "the log offers a one-time setup token"
logs=$("$tool" logs "$id" 2>&1)
case "$logs" in
  *setup_token=*) ;;
  *) fail "no setup_token in the log of a new install" ;;
esac

step "the image's own health command passes"
"$tool" exec "$id" wget -q -T 9 -O /dev/null http://127.0.0.1:8080/api/health ||
  fail "the health command failed inside the container"

step "claim the owner account, connect a repository and run a playbook"
real_run "$id" "$base"

step "process 1 collects a process whose parent has gone"
"$tool" exec "$id" sh -c '(sleep 0.2 &)'
sleep 1
left=$("$tool" exec "$id" ps -o stat,comm | awk '$1 ~ /^Z/')
[ -z "$left" ] || fail "ended processes were not collected: $left"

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

"$tool" rm -f "$id" >/dev/null

step "compose.yaml: the same run, with the container locked down"
case "$("$tool" compose up --help 2>/dev/null || true)" in
  *--wait*)
    # An empty port lets the engine pick a free one.
    export MANGEST_IMAGE=$image MANGEST_PORT=
    compose=("$tool" compose -p "$id" -f deploy/container/compose.yaml)
    "${compose[@]}" config --quiet || fail "compose.yaml is not valid"
    compose_up=1
    "${compose[@]}" up -d --wait --no-build || fail "the compose service did not become healthy"
    current=$("${compose[@]}" ps -q mangest)
    if "$tool" exec "$current" touch /opt/mangest/probe 2>/dev/null; then
      fail "the root file system can be written, want read-only"
    fi
    limits=$("$tool" exec "$current" grep -E '^(CapEff|CapBnd|NoNewPrivs):' /proc/1/status | tr -s '\t\n' ' ')
    [ "$limits" = "CapEff: 0000000000000000 CapBnd: 0000000000000000 NoNewPrivs: 1 " ] ||
      [ "$limits" = "CapBnd: 0000000000000000 CapEff: 0000000000000000 NoNewPrivs: 1 " ] ||
      fail "the container keeps privileges it should not have: $limits"
    real_run "$current" "http://$("${compose[@]}" port mangest 8080)"
    "${compose[@]}" down -v || fail "compose could not remove what it made"
    compose_up=0
    left=$("$tool" ps -aq --filter "name=$id-"; "$tool" volume ls -q --filter "name=${id}_")
    [ -z "$left" ] || fail "compose left something behind: $left"
    ;;
  *) echo "SKIPPED: '$tool compose' is missing or has no 'up --wait'." ;;
esac

printf '\nCONTAINER TEST PASSED (%s, %s)\n' "$tool" "$image"

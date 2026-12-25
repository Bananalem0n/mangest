#!/usr/bin/env bash
# Tests install-runner.sh on this machine with stubs in a temporary folder: no
# real systemd, polkit, group, root or service. Checks the missing binary, a
# first install, a second install that changes nothing, a failing binary that
# changes nothing, and that nothing touches MANGEST_RUNNER_ISOLATION or an env
# file. Runs on macOS bash 3.2 and on Linux.
#
# deploy/host/test-runner.sh
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
mkdir -p "$T/stubs" "$T/bin" "$T/units" "$T/rules" "$T/state"

# make_runner OUT PRODBIN PRODDATA: the script under test, with its settings
# pointed at the temporary folder. PRODBIN and PRODDATA are the production
# paths the guard compares with: a copy whose BIN and DATA equal them is a
# production install; any other copy is a staging run.
make_runner() {
  sed -e "s|^BIN=.*|BIN=$T/bin/mangest|" -e "s|^DATA=.*|DATA=$T/data|" \
    -e "s|^UNITDIR=.*|UNITDIR=$T/units|" -e "s|^RULESDIR=.*|RULESDIR=$T/rules|" \
    -e "s|^NEED_ROOT=.*|NEED_ROOT=0|" -e "s|^PRODBIN=.*|PRODBIN=$2|" \
    -e "s|^PRODDATA=.*|PRODDATA=$3|" \
    "$here/install-runner.sh" >"$1"
  chmod +x "$1"
  for want in "BIN=$T/bin/mangest" "DATA=$T/data" "UNITDIR=$T/units" "RULESDIR=$T/rules" \
    SVCUSER=mangest RUNGROUP=mangest-runs NEED_ROOT=0 "PRODBIN=$2" "PRODDATA=$3"; do
    grep -qxF "$want" "$1" || { echo "test-runner.sh: could not find $want in install-runner.sh"; exit 1; }
  done
}
# Staging: the production paths are elsewhere. Production: they are the test paths.
make_runner "$T/install-runner" "$T/prod/mangest" "$T/prod/data"
make_runner "$T/install-runner-prod" "$T/bin/mangest" "$T/data"

# Stubs log every call to one file. Group state lives in $T/state.
for c in groupadd usermod systemctl chown; do
  cat >"$T/stubs/$c" <<STUB
#!/usr/bin/env bash
echo "$c \$*" >>"$T/calls.log"
case $c in
  groupadd) touch "$T/state/group" ;;
  usermod) touch "$T/state/member" ;;
esac
STUB
done
cat >"$T/stubs/getent" <<STUB
#!/usr/bin/env bash
echo "getent \$*" >>"$T/calls.log"
[ "\$*" = "group mangest-runs" ] && [ -f "$T/state/group" ] && { echo "mangest-runs:x:990:mangest"; exit 0; }
exit 2
STUB
cat >"$T/stubs/id" <<STUB
#!/usr/bin/env bash
[ "\$*" = "-nG mangest" ] || exec /usr/bin/id "\$@"
echo "id \$*" >>"$T/calls.log"
if [ -f "$T/state/member" ]; then echo "mangest mangest-runs"; else echo mangest; fi
STUB
chmod +x "$T/stubs/"*

# fake_bin UNIT RULE: a mangest that prints fixed text; "fail" exits 1.
fake_bin() {
  cat >"$T/bin/mangest" <<FAKE
#!/usr/bin/env bash
echo "mangest \$*" >>"$T/calls.log"
[ "\$1 \$2 \$3 \$4 \$5 \$6" = "runner-unit --data $T/data --bin $T/bin/mangest --print" ] || exit 2
case \$7 in
  unit) [ "$1" != fail ] || exit 1; [ -z "$1" ] || echo "$1" ;;
  polkit) [ "$2" != fail ] || { echo partial; exit 1; }; echo "$2" ;;
  *) exit 2 ;;
esac
FAKE
  chmod +x "$T/bin/mangest"
}

fails=0
pass() { printf 'ok    %s\n' "$1"; }
bad() {
  printf 'FAIL  %s\n' "$1"
  fails=$((fails + 1))
}
check() { if eval "$2"; then pass "$1"; else bad "$1"; fi; }
run() {
  : >"$T/calls.log"
  PATH="$T/stubs:$PATH" "$T/install-runner" >"$T/out" 2>&1
}
run_prod() {
  : >"$T/calls.log"
  PATH="$T/stubs:$PATH" "$T/install-runner-prod" >"$T/out" 2>&1
}
calls() { grep -c "^$1" "$T/calls.log" || true; }
inode() { ls -i "$1" | awk '{print $1}'; }
unit=$T/units/mangest-run@.service
rule=$T/rules/50-mangest-run.rules
files() { find "$T/units" "$T/rules" -type f | wc -l | tr -d ' '; }
only_two() { [ "$(files)" = 2 ]; } # temporary files are files too

# (a) No binary yet.
check "no binary: exits 0" "run"
check "  says it installs after the first deploy" "grep -q 'after the first deploy' '$T/out'"
check "  writes nothing, no group, no reload" "[ \"\$(files)\" = 0 ] && [ ! -s '$T/calls.log' ]"

# (b) First install.
fake_bin 'UNIT v1' 'RULE v1'
check "first run: succeeds" "run"
check "  unit has the binary's unit text" "[ \"\$(cat '$unit')\" = 'UNIT v1' ]"
check "  rule has the binary's polkit text" "[ \"\$(cat '$rule')\" = 'RULE v1' ]"
check "  both 0644, chowned root:root" "ls -l '$unit' '$rule' | grep -c '^-rw-r--r--' | grep -qx 2 && [ \"\$(grep -c '^chown root:root ' '$T/calls.log')\" -eq 2 ]"
check "  no temporary file left" "only_two"
check "  group created as a system group" "grep -qx 'groupadd --system mangest-runs' '$T/calls.log'"
check "  user added to the group" "grep -qx 'usermod -aG mangest-runs mangest' '$T/calls.log'"
check "  exactly one daemon-reload" "[ \"\$(calls 'systemctl daemon-reload')\" -eq 1 ] && [ \"\$(calls systemctl)\" -eq 1 ]"
check "  says installed and to restart mangest" "tail -n 1 '$T/out' | grep -q 'installed. Restart mangest to use them'"
cp "$T/calls.log" "$T/calls.all"
cp "$T/out" "$T/out.all"
iu=$(inode "$unit")
ir=$(inode "$rule")

# (c) Second install: nothing changes.
check "second run: succeeds" "run"
check "  no file rewritten" "[ \"\$(inode '$unit')\" = '$iu' ] && [ \"\$(inode '$rule')\" = '$ir' ] && only_two"
check "  no groupadd, usermod, chown or systemctl" "[ \$((\$(calls groupadd) + \$(calls usermod) + \$(calls chown) + \$(calls systemctl))) -eq 0 ]"
cat "$T/calls.log" >>"$T/calls.all"
cat "$T/out" >>"$T/out.all"

# (d) The binary fails for the polkit text, with a new unit text pending.
fake_bin 'UNIT v2' fail
check "polkit text fails: exits non-zero" "! run"
check "  existing unit untouched" "[ \"\$(cat '$unit')\" = 'UNIT v1' ] && [ \"\$(inode '$unit')\" = '$iu' ]"
check "  existing rule untouched" "[ \"\$(cat '$rule')\" = 'RULE v1' ] && [ \"\$(inode '$rule')\" = '$ir' ]"
check "  no partial or temporary file left" "only_two"
check "  no reload, group or chown change" "[ \$((\$(calls groupadd) + \$(calls usermod) + \$(calls chown) + \$(calls systemctl))) -eq 0 ]"
cat "$T/calls.log" >>"$T/calls.all"
cat "$T/out" >>"$T/out.all"
fake_bin '' 'RULE v1'
check "empty unit text: exits non-zero, unit untouched" "! run && [ \"\$(inode '$unit')\" = '$iu' ] && only_two"
cat "$T/calls.log" >>"$T/calls.all"
cat "$T/out" >>"$T/out.all"

# (e) Never the isolation mode or an env file.
check "no log or output mentions MANGEST_RUNNER_ISOLATION or an env file" \
  "! grep -q -e MANGEST_RUNNER_ISOLATION -e etc/mangest -w -e env '$T/calls.all' '$T/out.all'"
check "the script itself never sets MANGEST_RUNNER_ISOLATION or opens /etc/mangest" \
  "! grep -v '^ *#' '$here/install-runner.sh' | grep -q -e MANGEST_RUNNER_ISOLATION -e /etc/mangest"
check "nothing but the two files was written" "only_two"

# (f) to (k): the staging guard. Each case starts from an empty folder.
fresh() {
  rm -rf "$T/units" "$T/rules" "$T/state" "$T/prod" "$T/bin/mangest" "$T/calls.log"
  mkdir -p "$T/units" "$T/rules" "$T/state"
}
no_host_writes() { [ $(( $(calls groupadd) + $(calls usermod) + $(calls chown) + $(calls systemctl) )) -eq 0 ]; }

# (f) A staging run on a host that already has the service is refused.
fresh
fake_bin 'UNIT v1' 'RULE v1'
echo SERVICE >"$T/units/mangest.service"
check "staging run on a host with mangest.service: refused" "! run"
check "  says the host already runs mangest" "grep -q 'already runs mangest' '$T/out'"
check "  writes nothing but the existing service file" "[ \"\$(files)\" = 1 ] && [ ! -e '$unit' ] && [ ! -e '$rule' ]"
check "  no group, user, chown or reload" "no_host_writes"

# (g) A staging run on a host with a production binary is refused.
fresh
fake_bin 'UNIT v1' 'RULE v1'
mkdir -p "$T/prod" && echo mangest >"$T/prod/mangest"
check "staging run with a production binary: refused" "! run"
check "  writes nothing" "[ \"\$(files)\" = 0 ] && [ ! -e '$unit' ] && [ ! -e '$rule' ]"
check "  no group, user, chown or reload" "no_host_writes"

# (h) A staging run over a different polkit rule is refused; the rule stays.
fresh
fake_bin 'UNIT v1' 'RULE v1'
echo 'RULE old' >"$rule"
check "staging run over a different polkit rule: refused" "! run"
check "  the old rule stays, nothing else written" "[ \"\$(cat '$rule')\" = 'RULE old' ] && [ \"\$(files)\" = 1 ] && [ ! -e '$unit' ]"
check "  no group, user, chown or reload" "no_host_writes"

# (i) A staging run over a different unit template is refused; the unit stays.
fresh
fake_bin 'UNIT v1' 'RULE v1'
echo 'UNIT old' >"$unit"
check "staging run over a different unit: refused" "! run"
check "  the old unit stays, nothing else written" "[ \"\$(cat '$unit')\" = 'UNIT old' ] && [ \"\$(files)\" = 1 ] && [ ! -e '$rule' ]"
check "  no group, user, chown or reload" "no_host_writes"

# (j) A staging run over the same templates again still succeeds, rewriting nothing.
fresh
fake_bin 'UNIT v1' 'RULE v1'
echo 'UNIT v1' >"$unit"
echo 'RULE v1' >"$rule"
ju=$(inode "$unit")
jr=$(inode "$rule")
check "staging run over the same templates: succeeds" "run"
check "  neither file rewritten" "[ \"\$(inode '$unit')\" = '$ju' ] && [ \"\$(inode '$rule')\" = '$jr' ] && only_two"

# (k) A production run may upgrade an installed service and older templates.
fresh
fake_bin 'UNIT v2' 'RULE v2'
echo SERVICE >"$T/units/mangest.service"
echo 'UNIT v1' >"$unit"
echo 'RULE v1' >"$rule"
check "production run over an installed service and older templates: succeeds" "run_prod"
check "  unit and rule updated" "[ \"\$(cat '$unit')\" = 'UNIT v2' ] && [ \"\$(cat '$rule')\" = 'RULE v2' ]"

if [ "$fails" -gt 0 ]; then
  printf '\n%d FAILED. Last output of install-runner.sh:\n' "$fails"
  cat "$T/out"
  exit 1
fi
printf '\nRUNNER INSTALL TEST PASSED\n'

#!/usr/bin/env bash
# Installs the pieces of the run sandbox on a server: the systemd template
# mangest-run@.service, its polkit rule and the group mangest-runs. Run as
# root by install.sh; safe to run again: it writes a file only when its
# bytes change and reloads systemd only when the unit changed.
#
# It never sets MANGEST_RUNNER_ISOLATION and never edits /etc/mangest/env:
# the default, "auto", uses the unit once it passes the probe mangest makes
# when it starts. It starts and restarts nothing, so restart mangest after it.
set -euo pipefail

# Settings. deploy/host/test-runner.sh rewrites these lines to run on a laptop.
# PRODBIN and PRODDATA are the production paths. A BIN or DATA that differs
# from them is a staging run, and the guard below keeps it off a real host.
BIN=/opt/mangest/bin/mangest
DATA=/var/lib/mangest/data
UNITDIR=/etc/systemd/system
RULESDIR=/etc/polkit-1/rules.d
SVCUSER=mangest
RUNGROUP=mangest-runs
NEED_ROOT=1
PRODBIN=/opt/mangest/bin/mangest
PRODDATA=/var/lib/mangest/data

say() { printf '%s\n' "$*"; }
fail() {
  say "runner unit: FAILED: $*"
  exit 1
}
[ "$NEED_ROOT" = 0 ] || [ "$(id -u)" = 0 ] || fail "run this as root: sudo bash install-runner.sh"

if [ ! -x "$BIN" ]; then
  say "runner unit: no binary yet. It is installed when install.sh is run again after the first deploy."
  exit 0
fi
[ -d "$RULESDIR" ] || fail "$RULESDIR does not exist. Install polkit (apt-get install polkitd), then run install.sh again."

unit=$UNITDIR/mangest-run@.service
rule=$RULESDIR/50-mangest-run.rules
utmp=
rtmp=
trap 'rm -f "$utmp" "$rtmp"' EXIT

# gen KIND FILE: the binary's text for KIND into FILE; fails on an error or
# empty text. Both texts are made before anything changes, so a failure
# leaves the machine as it was.
gen() { "$BIN" runner-unit --data "$DATA" --bin "$BIN" --print "$1" >"$2" && [ -s "$2" ]; }
utmp=$(mktemp "$UNITDIR/.mangest-run@.service.XXXXXXXX")
gen unit "$utmp" || fail "$BIN runner-unit gave no unit. Nothing was changed."
rtmp=$(mktemp "$RULESDIR/.50-mangest-run.rules.XXXXXXXX")
gen polkit "$rtmp" || fail "$BIN runner-unit gave no polkit rule. Nothing was changed."

# A staging run must not replace the runner of a host that runs mangest, nor
# any different template. Only a pristine folder, or the same templates again,
# passes. This runs before any group or policy write.
differs() { [ -e "$2" ] && ! cmp -s "$1" "$2"; }
if [ "$BIN" != "$PRODBIN" ] || [ "$DATA" != "$PRODDATA" ]; then
  if [ -e "$UNITDIR/mangest.service" ] || [ -e "$PRODBIN" ]; then
    fail "this host already runs mangest. A test install (BIN or DATA is not the production path) must not replace its runner. Nothing was changed."
  fi
  if differs "$utmp" "$unit" || differs "$rtmp" "$rule"; then
    fail "the runner unit or polkit rule here differs from this build. A test install (BIN or DATA is not the production path) must not replace it. Nothing was changed."
  fi
fi

if getent group "$RUNGROUP" >/dev/null; then
  say "group $RUNGROUP: already there"
else
  say "group $RUNGROUP: create"
  groupadd --system "$RUNGROUP"
fi
case " $(id -nG "$SVCUSER") " in
  *" $RUNGROUP "*) say "user $SVCUSER: already in $RUNGROUP" ;;
  *)
    say "user $SVCUSER: add to $RUNGROUP"
    usermod -aG "$RUNGROUP" "$SVCUSER"
    ;;
esac

# put TMP DEST: replaces DEST by TMP with a rename in the same folder, so a
# reader sees the old file or the new one, never half of one. Returns 1 when
# DEST already holds the same bytes.
put() {
  if cmp -s "$1" "$2"; then
    rm -f "$1"
    say "$2: unchanged"
    return 1
  fi
  chown root:root "$1"
  chmod 0644 "$1"
  mv -f "$1" "$2"
  say "$2: installed"
}
if put "$utmp" "$unit"; then
  systemctl daemon-reload
fi
put "$rtmp" "$rule" || true
say "runner unit: the unit and rule are installed. Restart mangest to use them."

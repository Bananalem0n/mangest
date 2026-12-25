#!/usr/bin/env bash
# Prepares an Ubuntu or Debian server for mangest. Run once as root from a copy of this
# folder: sudo bash install.sh. Safe to run again: it makes what is
# missing, refreshes the units and scripts, and never overwrites
# /etc/mangest/env or anything in the data folder.
#
# It touches no web server, firewall or other service on the machine, and it
# does not install the mangest binary: build it with scripts/build.sh, copy it
# to /opt/mangest/bin/mangest (root-owned, 0755), then run this again.
set -euo pipefail
cd "$(dirname "$0")"
[ "$(id -u)" = 0 ] || { echo "run this as root: sudo bash install.sh"; exit 1; }
say() { printf '%s\n' "$*"; }

say "packages: ansible, git, curl"
export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get install -y -q ansible git curl

if id mangest >/dev/null 2>&1; then
  say "user mangest: already there"
else
  say "user mangest: create"
  useradd --system --user-group --home-dir /var/lib/mangest --shell /usr/sbin/nologin mangest
fi

say "folders"
install -d -o mangest -g mangest -m 0750 /var/lib/mangest
install -d -o mangest -g mangest -m 0700 /var/lib/mangest/data
install -d -o root -g root -m 0755 /opt/mangest /opt/mangest/bin
install -d -o mangest -g mangest -m 0700 /var/backups/mangest /var/backups/mangest/nightly
install -d -o root -g root -m 0755 /etc/mangest

if [ -f /etc/mangest/env ]; then
  say "/etc/mangest/env: already there, left as it is"
else
  say "/etc/mangest/env: create"
  install -o root -g root -m 0644 mangest.env /etc/mangest/env
fi

say "script: /usr/local/sbin/mangest-backup"
install -o root -g root -m 0755 mangest-backup /usr/local/sbin/

say "units: mangest.service, mangest-backup.service, mangest-backup.timer"
install -o root -g root -m 0644 mangest.service mangest-backup.service mangest-backup.timer /etc/systemd/system/
systemctl daemon-reload
systemctl enable mangest.service
systemctl enable --now mangest-backup.timer

if [ -x /opt/mangest/bin/mangest ]; then
  say "mangest: start (a running one keeps running; restart it to pick up a changed unit)"
  systemctl start mangest.service
else
  say "mangest: enabled, not started: no binary yet. Put it at /opt/mangest/bin/mangest, then run this again."
fi
# Optional: without the unit mangest still works, but its runs are not
# isolated. So where it cannot be installed (no polkit rules folder, say), say
# so and go on. Restart mangest afterwards to use it.
bash ./install-runner.sh || say "runner unit: not installed, see the line above. mangest runs as before."
say "done"

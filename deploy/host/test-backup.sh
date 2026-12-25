#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
mkdir -p "$T/stubs" "$T/data" "$T/backups/nightly"
echo db >"$T/data/mangest.db"
echo key >"$T/data/master.key"
echo transient >"$T/data/run.tmp"
printf '#!/bin/sh\nexit 0\n' >"$T/bin-mangest"
chmod +x "$T/bin-mangest"
cat >"$T/stubs/flock" <<'STUB'
#!/bin/sh
exit 0
STUB
cat >"$T/stubs/tar" <<'STUB'
#!/bin/sh
exec /usr/bin/tar "$@"
STUB
chmod +x "$T/stubs/"*
sed -e "s|^BIN=.*|BIN=$T/bin-mangest|" -e "s|^DATA=.*|DATA=$T/data|" \
  -e "s|^BACKUPS=.*|BACKUPS=$T/backups|" -e "s|^export PATH=.*|export PATH=$T/stubs:\$PATH|" \
  "$here/mangest-backup" >"$T/backup"
chmod +x "$T/backup"
cat >"$T/bin-mangest" <<STUB
#!/bin/sh
case "\$*" in
  *backup*)
    printf snapshot > "$T/mangest.db"
    tar -cf "\$5" -C "$T" mangest.db
    ;;
esac
STUB
chmod +x "$T/bin-mangest"
"$T/backup"
d=$(find "$T/backups/nightly" -mindepth 1 -maxdepth 1 -type d -print)
test -f "$d/backup.tar"
test ! -e "$d/mangest.db"
test ! -e "$d/master.key"
test ! -e "$d/run.tmp"
test "$(find "$T/backups/nightly" -mindepth 1 -maxdepth 1 -type d -name 'v2-*' | wc -l)" -eq 1
old="$d"
cat >"$T/bin-mangest" <<'STUB'
#!/bin/sh
exit 1
STUB
chmod +x "$T/bin-mangest"
mv "$old" "$T/backups/nightly/v2-20000101T000000Z"
old="$T/backups/nightly/v2-20000101T000000Z"
if "$T/backup"; then exit 1; fi
test -d "$old"
test "$(find "$T/backups/nightly" -name '.partial.*' -print | wc -l)" -eq 0
printf '\nBACKUP TEST PASSED\n'
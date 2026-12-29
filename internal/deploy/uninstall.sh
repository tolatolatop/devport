#!/bin/sh
# Can also be run locally after losing access to the master.
set -eu
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
base=/opt/devport-slave
unit=/etc/systemd/system/devport-slave.service
[ "$(id -u)" = 0 ] || exit 41
exec 9>/run/devport-slave.lock
flock -n 9 && [ /proc/self/fd/9 -ef /run/devport-slave.lock ] || exit 42
trap 'rm -f /run/devport-slave.lock' EXIT
[ ! -L "$base" ] && [ ! -L "$unit" ] || exit 45
if [ ! -e "$base" ] && [ ! -e "$unit" ]; then exit 0; fi
[ -f "$base/owner" ] || exit 45
if [ "${1:-}" = --remote ]; then
    IFS= read -r expected
    [ "$(cat "$base/owner")" = "$expected" ] || exit 45
fi
if [ -e "$unit" ]; then
    cmp -s "$base/devport-slave.service" "$unit" || exit 45
    systemctl disable --now devport-slave.service
    rm -f "$unit"
elif systemctl is-active --quiet devport-slave.service; then
    # Recover if the unit file was manually deleted while still running.
    [ "$(systemctl show -p FragmentPath --value devport-slave.service)" = "$unit" ] || exit 45
    systemctl stop devport-slave.service
fi
systemctl daemon-reload
# Delete only the five installed files. Never touch Docker or workspace data.
rm -f "$base/devport-slave" "$base/config.json" "$base/devport-slave.service" "$base/owner" "$base/uninstall"
rmdir "$base" 2>/dev/null || true

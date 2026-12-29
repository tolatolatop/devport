#!/bin/sh
# All inputs, including config.json, arrive as files, never as shell text.
set -eu
umask 077
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
base=/opt/devport-slave
unit=/etc/systemd/system/devport-slave.service
[ "$(id -u)" = 0 ] && [ "$(uname -s)" = Linux ] && [ -d /run/systemd/system ] || exit 41
for tool in tar gzip sha256sum systemctl flock cmp install mktemp; do command -v "$tool" >/dev/null || exit 41; done
exec 9>/run/devport-slave.lock
flock -n 9 && [ /proc/self/fd/9 -ef /run/devport-slave.lock ] || exit 42
mkdir -p /opt
stage=$(mktemp -d /opt/.devport-slave.XXXXXXXXXX)
cleanup() {
    rm -rf -- "$stage"
    rm -f /run/devport-slave.lock
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
tar -xf - -C "$stage"
cd "$stage"
sha256sum -c SHA256SUMS >/dev/null || exit 43
case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64) arch=arm64 ;;
    *) arch=$(uname -m) ;;
esac
[ "$arch" = "$(cat arch)" ] || exit 44
# Do not take over another installation or an unrelated unit.
[ ! -L "$base" ] && [ ! -L "$unit" ] || exit 45
upgrade=0
if [ -e "$base" ]; then
    upgrade=1
    cmp -s owner "$base/owner" && cmp -s "$base/devport-slave.service" "$unit" || exit 45
    for f in "$base"/* "$base"/.[!.]* "$base"/..?*; do
        [ -e "$f" ] || [ -L "$f" ] || continue
        case "${f##*/}" in
            config.json|devport-slave|owner|uninstall|devport-slave.service) ;;
            *) exit 45 ;;
        esac
    done
else
    [ ! -e "$unit" ] && [ -z "$(systemctl show -p FragmentPath --value devport-slave.service)" ] || exit 45
fi
gzip -d devport-slave.gz
chmod 0700 devport-slave uninstall
chmod 0600 config.json
# A bad master URL, wrong architecture, or bad Docker socket must leave the
# running service and its credentials alone.
./devport-slave -config ./config.json -check || {
    status=$?
    case "$status" in
        49|50|51) exit "$status" ;;
        *) exit 46 ;;
    esac
}
mkdir next
mv devport-slave config.json owner devport-slave.service uninstall next/
rollback() {
    trap - EXIT
    trap '' HUP INT TERM
    # A failed first rename leaves the original service untouched.
    if [ "$upgrade" = 1 ] && [ ! -d "$stage/previous" ]; then
        cleanup
        exit 47
    fi
    systemctl disable --now devport-slave.service >/dev/null 2>&1 || true
    # Never discard the backup if restoring it also fails.
    if [ ! -d "$stage/next" ]; then mv "$base" "$stage/failed" || exit 48; fi
    rm -f "$unit" || exit 48
    if [ -d "$stage/previous" ]; then
        mv "$stage/previous" "$base" || exit 48
        install -m 0644 "$base/devport-slave.service" "$unit" || exit 48
        systemctl daemon-reload || exit 48
        systemctl enable --now devport-slave.service || exit 48
    else
        systemctl daemon-reload || exit 48
    fi
    cleanup
    exit 47
}
trap rollback EXIT
if [ "$upgrade" = 1 ]; then mv "$base" previous; fi
mv next "$base"
install -m 0644 "$base/devport-slave.service" "$unit"
systemctl daemon-reload
systemctl enable devport-slave.service
systemctl restart devport-slave.service
systemctl is-active --quiet devport-slave.service
trap cleanup EXIT

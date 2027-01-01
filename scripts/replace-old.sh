#!/bin/sh
# Installs haproxy-companion in place of haproxy-dashboard: same address, same
# history. The old installation is only removed once the new one is running.
set -eu
umask 077
cd "$(dirname "$0")/.."
. scripts/common.sh
require_system

if [ ! -e "/etc/init.d/$OLD" ] && [ ! -e "$OLD_APP" ] && [ ! -e "$OLD_DATA" ]; then
    die "No old haproxy-dashboard installation found. Use \"make install\" instead."
fi

address=$(old_address)
if [ -n "$address" ]; then
    # Always start next to the old dashboard first, whatever LISTEN or the
    # settings of an earlier attempt say. The old address is taken over below.
    LISTEN="${address%:*}:$((${address##*:} + 1))"
    export LISTEN
    echo "The old dashboard uses $address; haproxy-companion will take over that address."
fi
sh scripts/install.sh
previous=$(current_address)

undo() {
    trap - EXIT
    echo "Replacing failed, going back to the old dashboard. Nothing was removed." >&2
    rc-service "$SERVICE" stop >/dev/null 2>&1 || true
    set_address "$previous"
    [ ! -f "/etc/init.d/$OLD" ] || rc-service "$OLD" start || true
    # Keep the new one running next to it, but on its own address.
    [ "$previous" = "$address" ] || start_service || true
    exit 1
}
trap undo EXIT

echo "Taking over from haproxy-dashboard..."
[ ! -f "/etc/init.d/$OLD" ] || rc-service "$OLD" stop
rc-service "$SERVICE" stop
if [ -d "$OLD_DATA" ]; then
    "$APP/haproxy-companion" -data "$DATA" -import-history "$OLD_DATA"
    chown -R "$USER:$USER" "$DATA"
fi
[ -z "$address" ] || set_address "$address"
start_service
trap - EXIT

echo "Removing the old installation..."
# First from HAProxy: its configuration must not mention a deleted group.
"$APP/haproxy-companion-helper" remove-socket "$OLD_SOCKET"
rc-update del "$OLD" default >/dev/null 2>&1 || true
rm -f "/etc/init.d/$OLD" "/etc/conf.d/$OLD" "/var/log/$OLD.log" "$OLD_SOCKET"
rm -rf "$OLD_APP"
if [ -d "$OLD_DATA" ]; then
    keep="$DATA/old-history"
    [ ! -e "$keep" ] || keep="$keep.$(date +%Y%m%d-%H%M%S)"
    mv "$OLD_DATA" "$keep"
    chown -R root:root "$keep"
    echo "The original history files are kept in $keep; delete them when you no longer need them."
fi
! id "$OLD_USER" >/dev/null 2>&1 || deluser "$OLD_USER"
! grep -q "^$OLD_USER:" /etc/group || delgroup "$OLD_USER"

echo
echo "Done. haproxy-companion now runs at http://$(current_address)"

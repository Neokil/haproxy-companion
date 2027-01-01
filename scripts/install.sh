#!/bin/sh
# Builds haproxy-companion and installs it as an OpenRC service. Safe to repeat.
set -eu
umask 077
cd "$(dirname "$0")/.."
. scripts/common.sh
require_system

command -v go >/dev/null || apk add go
command -v doas >/dev/null || apk add doas

# A failed build or self-test leaves the system untouched.
echo "Building (may take a few minutes on the first run)..."
make build
bin/haproxy-companion -self-test

if ! id "$USER" >/dev/null 2>&1; then
    grep -q "^$USER:" /etc/group || addgroup -S "$USER"
    adduser -S -D -H -s /sbin/nologin -G "$USER" "$USER"
fi
install -d -m 755 "$APP"
install -d -m 700 -o "$USER" -g "$USER" "$DATA"
install -d -m 750 -o root -g "$USER" "$ETC"
[ -f "$ETC/oidc-client-secret" ] || : > "$ETC/oidc-client-secret"
chown "root:$USER" "$ETC/oidc-client-secret"
chmod 640 "$ETC/oidc-client-secret"

for program in haproxy-companion haproxy-companion-helper; do
    install -m 755 "bin/$program" "$APP/$program.new"
    mv "$APP/$program.new" "$APP/$program"
done
install -m 755 deploy/haproxy-companion.initd "/etc/init.d/$SERVICE"

if [ ! -f "$CONF" ]; then
    install -m 644 deploy/haproxy-companion.confd "$CONF"
    old=$(old_address)
    if [ -z "$LISTEN" ] && [ -n "$old" ]; then
        # The old dashboard still uses its port; "make replace-old" takes it over.
        LISTEN="${old%:*}:$((${old##*:} + 1))"
    fi
fi
[ -z "$LISTEN" ] || set_address "$LISTEN"

# The web service may run exactly this program as root, without arguments.
install -d -m 750 /etc/doas.d
echo "permit nopass $USER as root cmd $APP/haproxy-companion-helper args" > /etc/doas.d/haproxy-companion.conf
chmod 640 /etc/doas.d/haproxy-companion.conf
doas -C /etc/doas.d/haproxy-companion.conf

# Validates, backs up, reloads, and restores the configuration on failure.
"$APP/haproxy-companion-helper" install-socket "$USER"
su -s /bin/sh "$USER" -c "$APP/haproxy-companion -check-socket -socket $SOCKET"
echo '{"op":"backups"}' | su -s /bin/sh "$USER" -c "doas -n $APP/haproxy-companion-helper" >/dev/null ||
    die "The service user can't run the privileged helper, check the doas configuration."

start_service
rc-update add "$SERVICE" default

echo
echo "Installed: http://$(current_address)"
case "$(current_address)" in
    127.0.0.1:*) echo "Only reachable from this machine. Run \"make install LISTEN=<LAN address>:8405\" to change that." ;;
esac
(
    public_url= oidc_issuer= oidc_client_id=
    . "$CONF"
    [ -n "$public_url" ] && [ -n "$oidc_issuer" ] && [ -n "$oidc_client_id" ]
) || echo "The configuration editor is off until you set up Pocket ID in $CONF, see README.md."

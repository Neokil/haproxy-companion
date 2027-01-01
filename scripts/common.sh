# Shared by install.sh and replace-old.sh.
LISTEN=${LISTEN:-}
APP=/opt/haproxy-companion
DATA=/var/lib/haproxy-companion
ETC=/etc/haproxy-companion
CONF=/etc/conf.d/haproxy-companion
SERVICE=haproxy-companion
USER=haproxy-companion
SOCKET=/run/haproxy-companion.sock

OLD=haproxy-dashboard
OLD_APP=/opt/haproxy-dashboard
OLD_DATA=/var/lib/haproxy-dashboard
OLD_SOCKET=/run/haproxy-dashboard.sock
OLD_USER=haproxy-dash

die() { echo "$*" >&2; exit 1; }

require_system() {
    [ "$(id -u)" -eq 0 ] || die "Run this as root."
    command -v rc-service >/dev/null && command -v apk >/dev/null || die "This installer needs Alpine Linux with OpenRC."
    command -v haproxy >/dev/null || die "HAProxy is not installed."
    [ -f /etc/haproxy/haproxy.cfg ] || die "/etc/haproxy/haproxy.cfg not found."
}

# The address the old dashboard listens on, or nothing.
old_address() {
    [ -f "/etc/init.d/$OLD" ] || return 0
    (
        listen_address=
        [ ! -f "/etc/conf.d/$OLD" ] || . "/etc/conf.d/$OLD"
        [ -n "$listen_address" ] || listen_address=$(sed -n 's/.*{listen_address:=\([^}]*\)}.*/\1/p' "/etc/init.d/$OLD")
        echo "$listen_address"
    )
}

current_address() { (listen_address=; . "$CONF"; echo "${listen_address:-127.0.0.1:8405}"); }

set_address() {
    echo "$1" | grep -Eq '^[][0-9A-Za-z.:-]*:[0-9]+$' || die "Invalid address: $1"
    if grep -q '^listen_address=' "$CONF"; then
        sed -i "s|^listen_address=.*|listen_address=\"$1\"|" "$CONF"
    else
        printf 'listen_address="%s"\n' "$1" >> "$CONF"
    fi
}

# Starts the service and waits until it answers.
start_service() {
    rc-service "$SERVICE" stop >/dev/null 2>&1 || true
    rc-service "$SERVICE" zap >/dev/null 2>&1 || true
    rc-service "$SERVICE" start || return 1
    address=$(current_address)
    case "$address" in
        :*) address="127.0.0.1$address" ;;
        0.0.0.0:*) address="127.0.0.1:${address##*:}" ;;
    esac
    for _ in 1 2 3 4 5 6 7 8 9 10; do
        sleep 1
        if wget -q -T 3 -O /dev/null "http://$address/api/stats" 2>/dev/null; then return 0; fi
    done
    echo "The service does not answer on $address. Last lines of /var/log/haproxy-companion.log:" >&2
    tail -n 5 /var/log/haproxy-companion.log >&2 || true
    return 1
}

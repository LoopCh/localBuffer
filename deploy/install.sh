#!/usr/bin/env bash
# Install localBuffer as a systemd service. Run from a checkout, as root:
#
#   sudo ./deploy/install.sh                 # generates a password for you
#   sudo LB_PASSWORD=secret ./deploy/install.sh
#   sudo LB_PORT=9000 LB_TTL=7d ./deploy/install.sh
#
# Re-running upgrades the binary in place and keeps the config and data.
set -euo pipefail

BIN=/usr/local/bin/localbuffer
ETC=/etc/localbuffer
ENV_FILE="$ETC/localbuffer.env"
DATA=/var/lib/localbuffer
UNIT=/etc/systemd/system/localbuffer.service
USER_NAME=localbuffer

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

die() { echo "error: $*" >&2; exit 1; }
say() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }

[ "$(id -u)" -eq 0 ] || die "run this with sudo"
command -v systemctl >/dev/null || die "this installer needs systemd"

say "building localbuffer"
if command -v go >/dev/null; then
  VERSION="$(git -C "$REPO_ROOT" describe --tags --always 2>/dev/null || echo dev)"
  ( cd "$REPO_ROOT" && CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/LoopCh/localBuffer/internal/server.Version=$VERSION" \
      -o /tmp/localbuffer.new . )
  install -m 0755 /tmp/localbuffer.new "$BIN"
  rm -f /tmp/localbuffer.new
elif [ -x "$REPO_ROOT/localbuffer" ]; then
  say "go not found, installing the prebuilt binary from the checkout"
  install -m 0755 "$REPO_ROOT/localbuffer" "$BIN"
else
  die "install Go, or build elsewhere and drop the binary at $REPO_ROOT/localbuffer"
fi

say "creating the service account"
id -u "$USER_NAME" >/dev/null 2>&1 || \
  useradd --system --home-dir "$DATA" --shell /usr/sbin/nologin "$USER_NAME"
install -d -o "$USER_NAME" -g "$USER_NAME" -m 0750 "$DATA"
install -d -m 0755 "$ETC"

if [ -f "$ENV_FILE" ]; then
  say "keeping the existing config at $ENV_FILE"
else
  PASSWORD="${LB_PASSWORD:-$(head -c 18 /dev/urandom | base64 | tr -d '/+=' | cut -c1-20)}"
  say "writing $ENV_FILE"
  cat > "$ENV_FILE" <<EOF
# localBuffer configuration. Restart after editing:
#   systemctl restart localbuffer
LB_ADDR=:${LB_PORT:-8080}
LB_DATA=$DATA
LB_PASSWORD=$PASSWORD
LB_TTL=${LB_TTL:-24h}
LB_MAX_UPLOAD=${LB_MAX_UPLOAD:-1GiB}
LB_QUOTA=${LB_QUOTA:-5GiB}
LB_MAX_ITEMS=${LB_MAX_ITEMS:-200}

# Behind a TLS reverse proxy, uncomment both:
#LB_TRUST_PROXY=true
#LB_BASE_URL=https://buffer.example.com
EOF
  chmod 0640 "$ENV_FILE"
  chown root:"$USER_NAME" "$ENV_FILE"
  NEW_PASSWORD="$PASSWORD"
fi

say "installing the systemd unit"
install -m 0644 "$REPO_ROOT/deploy/localbuffer.service" "$UNIT"
systemctl daemon-reload
systemctl enable --now localbuffer
sleep 1

if ! systemctl is-active --quiet localbuffer; then
  journalctl -u localbuffer -n 30 --no-pager
  die "the service did not start"
fi

PORT="${LB_PORT:-8080}"
IP="$(hostname -I 2>/dev/null | awk '{print $1}')"
echo
say "localBuffer is running"
echo "   URL:      http://${IP:-<server-ip>}:${PORT}"
[ -n "${NEW_PASSWORD:-}" ] && echo "   Password: $NEW_PASSWORD"
echo
echo "   logs:     journalctl -u localbuffer -f"
echo "   config:   $ENV_FILE"
echo "   data:     $DATA"
echo
echo "   Exposing this port directly means plain HTTP. For a public server put"
echo "   Caddy or nginx in front of it — see deploy/Caddyfile."

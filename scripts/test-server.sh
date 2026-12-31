#!/usr/bin/env bash
# The test server on this PC (README.md, "Test server"):
#   scripts/test-server.sh run              start it, in the foreground
#   scripts/test-server.sh COMMAND ...      an admin command, e.g. requests
set -euo pipefail
cd "$(dirname "$0")/.."
D=${D:-$(dirname "$PWD")/presto-dev/controls}
PKI=$(dirname "$D")/pki
if [[ ${1:-} != run ]]; then exec "$D/presto-controls-server" admin -config "$D/config.json" "$@"; fi
mkdir -p "$D"
if [[ ! -f $D/config.json ]]; then
  # shellcheck disable=SC1091
  HOME_ASSISTANT_DNS= SPOTIFY_CLIENT_ID=; [[ ! -s ../presto-site/site.conf ]] || source ../presto-site/site.conf
  cat > "$D/config.json" <<C
{
  "listen": "127.0.0.1:8443",
  "server_cert": "$PKI/server.crt",
  "server_key": "$PKI/server.key",
  "enroll_ca_cert": "$PKI/enroll-ca.crt",
  "enroll_ca_key": "$PKI/enroll-ca.key",
  "database": "$D/controls.db",
  "updates_dir": "$D/updates",
  "floor_gb": 20,
  "admin_socket": "$D/admin.sock",
  "home_assistant_dns": "$HOME_ASSISTANT_DNS",
  "spotify_client_id": "$SPOTIFY_CLIENT_ID"
}
C
fi
if [[ ! -x $D/presto-controls-server || -n $(find . ../presto-shared -name .git -prune -o -newer "$D/presto-controls-server" -type f -print -quit) ]]; then
  scripts/build.sh "$D/presto-controls-server"
fi
exec "$D/presto-controls-server" serve -config "$D/config.json" >> "$D/server.log" 2>&1

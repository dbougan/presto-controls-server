#!/usr/bin/env bash
# Test, build and install the server in its container on a Proxmox host. Run on the PC.
#   CT=<number> deploy/deploy.sh          build, install, restart
#   CT=<number> deploy/deploy.sh --unit   also install the systemd unit
#   DEPLOY=<host> deploy/deploy.sh        only the program, with the deploy key (presto-shared/deploy)
# PVE=NAME: the Proxmox host, for ssh as root (default pve).
# If the server's configuration has no spotify_client_id, it gets the one in presto-site's
# site.conf. The configuration as it was stays next to it, as config.json.old.
set -euo pipefail
DEPLOY=${DEPLOY:-}
[[ -z $DEPLOY || -z ${1:-} ]] || { echo "STOP: $1 needs root: use CT, not DEPLOY" >&2; exit 1; }
[[ $DEPLOY ]] || CT=${CT:?number of the container}
PVE=${PVE:-pve}
cd "$(dirname "$0")/.."
SPOTIFY_CLIENT_ID=
# shellcheck disable=SC1091
[[ ! -s ../presto-site/site.conf ]] || source ../presto-site/site.conf
[[ $SPOTIFY_CLIENT_ID =~ ^[0-9A-Za-z]*$ ]] || { echo "STOP: SPOTIFY_CLIENT_ID in presto-site/site.conf isn't an ID" >&2; exit 1; }
conf=/srv/presto-controls/data/config.json
scripts/build.sh
[[ -z $DEPLOY ]] || exec ../presto-shared/deploy/send.sh "$DEPLOY" presto-controls-server out/presto-controls-server
T=$(ssh "$PVE" mktemp -d)
trap 'ssh "$PVE" "rm -r $T"' EXIT
scp -q out/presto-controls-server deploy/presto-controls-server.service "$PVE:$T/"
ssh "$PVE" "set -e
  pct push $CT $T/presto-controls-server /srv/presto-controls/bin/presto-controls-server.new --perms 0755
  if pct exec $CT -- test -f $conf && ! pct exec $CT -- grep -q '\"spotify_client_id\"' $conf; then
    if [ -n '$SPOTIFY_CLIENT_ID' ]; then
      pct exec $CT -- cp -p $conf $conf.old
      pct exec $CT -- sed -i '1s/{/{ \"spotify_client_id\": \"$SPOTIFY_CLIENT_ID\",/' $conf
      pct exec $CT -- grep -q '\"spotify_client_id\"' $conf || { echo 'STOP: could not add spotify_client_id to $conf; nothing was installed' >&2; exit 1; }
      echo 'Added spotify_client_id to $conf.'
    else
      echo 'Note: no spotify_client_id in $conf: phones cannot sign in to Spotify.'
    fi
  fi
  pct exec $CT -- mv /srv/presto-controls/bin/presto-controls-server.new /srv/presto-controls/bin/presto-controls-server
  if [ '${1:-}' = --unit ]; then
    pct push $CT $T/presto-controls-server.service /etc/systemd/system/presto-controls-server.service
    pct exec $CT -- systemctl daemon-reload
    pct exec $CT -- systemctl enable presto-controls-server
  fi
  pct exec $CT -- systemctl restart presto-controls-server
  sleep 1
  pct exec $CT -- systemctl --no-pager -n 5 status presto-controls-server"

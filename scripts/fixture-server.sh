#!/usr/bin/env bash
# Shows the admin page with made-up phones, to look at it and compare it with
# the design. No real phone, Home Assistant or Spotify is involved:
#   scripts/fixture-server.sh [ADDRESS]      default 127.0.0.1:9443
# Sign in as Derek with the password "fixture password". Ctrl+C stops it.
set -euo pipefail
cd "$(dirname "$0")/.."
exec ../presto-shared/scripts/go.sh "FIXTURE=${1:-127.0.0.1:9443} go test -count=1 -timeout 0 -v -run '^TestFixture\$' ./internal/web"

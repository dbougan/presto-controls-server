#!/usr/bin/env bash
# Test and build the server: scripts/build.sh [OUTPUT, default out/presto-controls-server]
set -euo pipefail
cd "$(dirname "$0")/.."
out=$(realpath -m "${1:-out/presto-controls-server}"); mkdir -p "$(dirname "$out")"
../presto-shared/scripts/go.sh "go vet ./... && go test ./... && go build -trimpath -ldflags '-s -w' -o '$out' ./cmd/presto-controls-server"

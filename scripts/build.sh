#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname -- "${BASH_SOURCE[0]}")/.."
output=${1:-dist}
mkdir -p -- "$output"

CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
  -mod=readonly -trimpath -tags 'netgo osusergo sqlite_omit_load_extension' \
  -ldflags '-s -w -linkmode external -extldflags -static' \
  -o "$output/tailbrowse" .

(
  cd "$output"
  sha256sum tailbrowse > tailbrowse.sha256
)

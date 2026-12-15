#!/usr/bin/env bash
# Build the product binaries a run serves with the Go configuration of a
# build of record: no inherited GOFLAGS (an -overlay or -modfile), no go env
# file, no workspace (the same pin as the serving master's build). Prints
# the configuration it built with; the run keeps it as product.go-env.
set -euo pipefail
src=${1:?product source directory}
bin=${2:?binary directory}
export GOFLAGS= GOENV=off GOWORK=off
cd "$src"
for b in blockmaster blockvolume sw-block; do
  go build -buildvcs=true -o "$bin/$b" "./cmd/$b"
done
printf 'GOFLAGS=%s GOENV=%s GOWORK=%s\n' "$GOFLAGS" "$GOENV" "$GOWORK"

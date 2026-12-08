#!/usr/bin/env bash
# Build the serving master with the Go configuration used for provenance.
set -euo pipefail
src=${1:?product source directory}
binary=${2:?blockmaster output path}
export GOFLAGS= GOENV=off GOWORK=off
cd "$src"
go build -buildvcs=true -o "$binary" ./cmd/blockmaster
printf 'GOFLAGS=%s GOENV=%s GOWORK=%s\n' "$GOFLAGS" "$GOENV" "$GOWORK"

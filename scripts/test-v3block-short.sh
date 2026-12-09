#!/usr/bin/env bash
set -euo pipefail

if (( $# != 0 )); then
    printf '%s\n' 'Usage: bash scripts/test-v3block-short.sh' >&2
    exit 2
fi

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
exec go test -short -count=1 -timeout=25m ./packs/v3block/

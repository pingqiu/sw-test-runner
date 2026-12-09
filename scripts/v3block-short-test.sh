#!/bin/bash
# The whole pack took up to 1950 seconds in gotest-durations.tsv. Use twice
# the longest measured bound (scripts/gotest-timeouts.tsv) in both modes.
set -euo pipefail
if (($#)); then
  echo "usage: bash scripts/v3block-short-test.sh" >&2
  exit 2
fi
here=$(cd "$(dirname "$0")" && pwd)
cd "$here/.."
exec bash "$here/wsl-gotest.sh" -short -timeout=3900s -count=1 ./packs/v3block

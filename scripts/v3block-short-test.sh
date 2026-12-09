#!/bin/bash
# The whole pack took up to 1950 seconds in gotest-durations.tsv. Use twice
# that measured bound for the short pack until a completed short run is recorded.
set -euo pipefail
if (($#)); then
  echo "usage: bash scripts/v3block-short-test.sh" >&2
  exit 2
fi
here=$(cd "$(dirname "$0")" && pwd)
cd "$here/.."
exec bash "$here/wsl-gotest.sh" -short -timeout=3900s -count=1 ./packs/v3block

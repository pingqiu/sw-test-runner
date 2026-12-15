#!/usr/bin/env bash
# Run the v1.1.3 -> v1.1.4 RC -> v1.1.3 data gate and the RC density benchmark.
set -euo pipefail

if [[ $# -ne 7 ]]; then
    echo "usage: release-b4.sh SWBLOCK OLD_CHECKOUT OLD_SHA RC_CHECKOUT RC_SHA WEED OUTPUT_DIR" >&2
    exit 2
fi

runner=$(realpath "$(dirname "$0")/../..")
swblock=$(realpath "$1")
old=$(realpath "$2")
old_sha=$3
candidate=$(realpath "$4")
candidate_sha=$5
weed=$(realpath "$6")
output=$(realpath -m "$7")

[[ $old_sha =~ ^[0-9a-f]{40}$ && $candidate_sha =~ ^[0-9a-f]{40}$ &&
   $old_sha != "$candidate_sha" && -x $swblock && -x $weed ]]
[[ $(git -C "$old" rev-parse HEAD) == "$old_sha" &&
   $(git -C "$candidate" rev-parse HEAD) == "$candidate_sha" ]]
# Refuse to mix receipts from an earlier run with a new qualification.
mkdir -p "$(dirname "$output")"
mkdir "$output"
printf '%s\n' "$old_sha" > "$output/v1.1.3.sha"
printf '%s\n' "$candidate_sha" > "$output/v1.1.4-rc.sha"

common=(-env "runner_src=$runner" -env "weed=$weed" -env "product_src_new=$candidate")
upgrade=0
density=0
"$swblock" run -results-dir "$output/upgrade" -output "$output/upgrade.json" \
    "${common[@]}" -env "product_src_old=$old" "$runner/scenarios/v3block/release-b4-upgrade.yaml" || upgrade=$?
"$swblock" run -results-dir "$output/density" -output "$output/density.json" \
    "${common[@]}" "$runner/scenarios/v3block/release-b4-density.yaml" || density=$?
printf '{"upgrade_rc":%d,"density_rc":%d}\n' "$upgrade" "$density" > "$output/summary.json"
(( upgrade == 0 && density == 0 ))

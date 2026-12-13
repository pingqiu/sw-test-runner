#!/bin/bash
# On the box, as root, inside its delegated scope: run the soak scenario once and stamp the result.
# Usage: run.sh ROOT SOAKDIR TAG SEED PRODUCT_SHA RUNNER_SHA HOURS
# ROOT holds src/ (runner, product), bin/ (swblock, weed); SOAKDIR gets results/, driver.log, run.out.
set -u
R=$1; S=$2; TAG=$3; SEED=$4; PRODUCT_SHA=$5; RUNNER_SHA=$6; HOURS=$7
mkdir -p "$S/results"
export PATH=/opt/node20/bin:/usr/local/go/bin:$PATH
cd "$R/src/sw-test-runner"
secs=$((HOURS * 3600))
dur=()
if [ "$HOURS" != 24 ]; then
  # The scenario is sized for 24 h; another length moves the planned window and the session bound with it.
  dur=(-env gen_seconds=$secs -env plan_seconds=$secs -env soak_window_seconds=$secs -env session_seconds=$((secs + 10800)))
fi
echo "$(date -u +%FT%TZ) start run_tag=$TAG seed=$SEED hours=$HOURS" >> "$S/driver.log"
"$R/bin/swblock" run -results-dir "$S/results" \
  -env product_src="$R/src/seaweedfs/seaweed-block" -env runner_src="$R/src/sw-test-runner" -env weed="$R/bin/weed" \
  -env mirror=/srv/bench/prism.git -env npm_cache=/srv/bench/npm-cache \
  -env gen_seed="$SEED" -env run_tag="$TAG" -env work_prefix="$S/w-" -env lock_dirs_test_only=false "${dur[@]}" \
  -meta test_id="$TAG" -meta product_sha="$PRODUCT_SHA" -meta runner_sha="$RUNNER_SHA" \
  scenarios/v3block/soak-24h.yaml > "$S/run.out" 2>&1
rc=$?
d=$(ls -1td "$S"/results/*/ | head -1); echo "$d" > "$S/soak.dir"
echo "$(date -u +%FT%TZ) done rc=$rc dir=$d" >> "$S/driver.log"
echo "$(date -u +%FT%TZ) DRIVER END" >> "$S/driver.log"

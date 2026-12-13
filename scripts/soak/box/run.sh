#!/bin/bash
# On the box, as root, inside its own unit: run the soak scenario once and stamp the result.
# Usage: run.sh ROOT SOAKDIR TAG SEED PRODUCT_SHA RUNNER_SHA HOURS [ENVFILE]
#   ROOT holds src/ (runner, product) and bin/ (swblock, weed); SOAKDIR gets results/, driver.log, run.out, soak.dir.
#   HOURS 24 runs the scenario as written; another length moves its planned window and session bound; 1 is the
#   scenario's 1 h smoke row (rg_short). ENVFILE: extra KEY=VALUE lines passed as -env (one per line).
set -u
R=$1; S=$2; TAG=$3; SEED=$4; PRODUCT_SHA=$5; RUNNER_SHA=$6; HOURS=$7; ENVFILE=${8:-}
mkdir -p "$S/results" /run/standing; MARK=/run/standing/job-soak-$3; touch "$MARK"
# A run started under systemd-run inherits INVOCATION_ID; the runner must not take it for its own unit.
unset INVOCATION_ID
# A systemd unit has no HOME: go then has no GOPATH, module cache or build cache. The run takes root's, as a login
# shell would give it.
export HOME=${HOME:-/root} USER=${USER:-root}
export PATH=/opt/node20/bin:/usr/local/go/bin:$PATH
cd "$R/src/sw-test-runner" || exit 2
secs=$((HOURS * 3600)); extra=()
if [ "$HOURS" != 24 ]; then
  extra+=(-env gen_seconds=$secs -env plan_seconds=$secs -env soak_window_seconds=$secs -env session_seconds=$((secs + 10800)))
fi
[ "$HOURS" != 1 ] || extra+=(-env rg_short=true)
if [ -n "$ENVFILE" ]; then
  while IFS= read -r kv; do
    case "$kv" in ''|'#'*) ;; *=*) extra+=(-env "$kv") ;; esac
  done < "$ENVFILE"
fi
echo "$(date -u +%FT%TZ) start run_tag=$TAG seed=$SEED hours=$HOURS env=${extra[*]}" >> "$S/driver.log"
"$R/bin/swblock" run -results-dir "$S/results" \
  -env product_src="$R/src/seaweedfs/seaweed-block" -env runner_src="$R/src/sw-test-runner" -env weed="$R/bin/weed" \
  -env mirror=/srv/bench/prism.git -env npm_cache=/srv/bench/npm-cache \
  -env gen_seed="$SEED" -env run_tag="$TAG" -env work_prefix="$S/w-" -env lock_dirs_test_only=false "${extra[@]}" \
  -meta test_id="$TAG" -meta product_sha="$PRODUCT_SHA" -meta runner_sha="$RUNNER_SHA" \
  scenarios/v3block/soak-24h.yaml > "$S/run.out" 2>&1
rc=$?
d=$(ls -1td "$S"/results/*/ | head -1); echo "$d" > "$S/soak.dir"
W=$S/w-$TAG
{ date -u +%FT%TZ; for b in blockmaster blockvolume sw-block v3ctl; do echo "$b"; go version -m "$W/bin/$b" | grep -E 'vcs.revision|vcs.modified'; done
  echo "product.sha $(cat "$W/product.sha" 2>/dev/null)"; echo "runner $(cat RUNNER_BASE_COMMIT 2>/dev/null)"; } > "$d/stamp.txt" 2>&1
echo "$(date -u +%FT%TZ) done rc=$rc dir=$d" >> "$S/driver.log"
rm -f "$MARK"
echo "$(date -u +%FT%TZ) DRIVER END" >> "$S/driver.log"

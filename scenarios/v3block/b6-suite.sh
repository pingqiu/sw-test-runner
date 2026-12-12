#!/usr/bin/env bash
# b6-suite.sh: the B6 agent sandbox benchmark v0, the block-lifecycle rows,
# in the frozen order with each row's hard cap. Runs on the holder host (H1)
# as root; SeaweedFS runs on H3 through b6-store.sh over ssh.
#
#   b6-suite.sh CONFIG
#
# CONFIG is a shell file of plain assignments (sourced):
#   SWBLOCK        the runner binary (swblock), built from RUNNER_SRC
#   RUNNER_SRC RUNNER_HEAD PRODUCT_SRC PRODUCT_HEAD   checkouts and their pinned 40-hex heads
#   WEED           the pinned weed binary on H1 (fs.du, volume.list)
#   OUT            the results root (one bundle per run below it) and the suite's rows
#   WORK_ROOT      the parent of every run's fresh work directory on H1
#   H3_SSH         the ssh command line for H3 (for example: ssh -i KEY user@HOST)
#   H3_RUNNER      RUNNER_SRC's path on H3; H3_WEED the weed binary there; H3_WORK its store work directory
#   STORE_IP       H3's LAN address; STORE_PORT_BASE (12000: master, +1 volume, +2 filer, +4 metrics, gRPC +10000)
#   MIRROR COMMIT MODTAR   the workspace image's inputs on H1 (b6-lifecycle.yaml)
#   RESTART_NAMES  "50 150 300 600 817";  STORM_COUNTS  "50 100 200 400 600 800 1000"
#   STORM_MASTER_PORT  the storm's own blockmaster's port (inside the granted ports; storm.yaml's
#                  default lies outside them)
#   STORM_PORT_BASE STORM_PORT_MAX   the holders' port range for the storm (10 ports per volume); before
#                  the first step the driver refuses to start the storm if any port of the range listens
#                  or an Actions runner job (Runner.Worker) is active; a step whose holder could not bind
#                  is recorded "stopped: port taken" (not a product result) and ends the storm; at the end
#                  nothing of this suite may listen in the range
#   BASELINE_DIR   a fresh directory on local NVMe of this host for the baseline rows (b6-baseline.sh:
#                  the local references of 1, 2, 8 and 12), run after the product rows (dry run: this
#                  host is the product's holder host, idle by then); empty skips them
#   B6_POWER_OFF_CMD  reserved for the RC run on separate hosts (H1 powered off at the platform
#                  instead of scenario 10's holder kill); v0 refuses it rather than ignore it
#
# Caps (minutes, the frozen schedule): lifecycle 90 (image, 1, 2, 8, 9, 10), churn 20, restart 28
# (all name counts together), storm 24 (all steps together). A capped run is killed by `timeout`,
# its bundle kept, and the suite goes on; OUT/suite.jsonl records each run's exit and wall.
set -uo pipefail
die() { echo "b6-suite: $*" >&2; exit 2; }
[ $# -eq 1 ] && [ -f "$1" ] || die "usage: b6-suite.sh CONFIG"
# shellcheck disable=SC1090
. "$1"
for v in SWBLOCK RUNNER_SRC RUNNER_HEAD PRODUCT_SRC PRODUCT_HEAD WEED OUT WORK_ROOT H3_SSH H3_RUNNER H3_WEED H3_WORK \
         STORE_IP STORE_PORT_BASE MIRROR COMMIT MODTAR RESTART_NAMES STORM_COUNTS STORM_MASTER_PORT STORM_PORT_BASE STORM_PORT_MAX; do
  [ -n "${!v:-}" ] || die "$v is not set in $1"
done
[ -z "${B6_POWER_OFF_CMD:-}" ] || die "B6_POWER_OFF_CMD is for the RC run on separate hosts; v0 has no power-off step"
mkdir -p "$OUT" || die "cannot create $OUT"
# every run's work directory is created by its own claim (m0-own.sh: a plain mkdir, refused when the
# parent is missing too), so the parent must exist first
mkdir -p "$WORK_ROOT" || die "cannot create $WORK_ROOT"
SUITE="$OUT/suite.jsonl"
S="$RUNNER_SRC/scenarios/v3block"
now() { date +%s; }

# one scenario run: NAME CAP_SECONDS SCENARIO -env ... ; records exit and wall
run() {
  local name=$1 cap=$2 scen=$3; shift 3
  local t0 rc=0; t0=$(now)
  # At the cap: SIGINT, which the runner takes as a cancel and still runs its always phases
  # (teardown, judge) under their own always_timeout (10 min at most here); SIGKILL only if
  # it is still running 11 min later. A KILL can leave what the run started: the suite then
  # stops (see below), because later rows would run beside it.
  timeout -s INT -k 660 "$cap" "$SWBLOCK" run -results-dir "$OUT/$name" "$@" "$S/$scen" > "$OUT/$name.log" 2>&1 || rc=$?
  printf '{"run":"%s","scenario":"%s","exit":%s,"wall_s":%s,"cap_s":%s,"cut_short":%s}\n' \
    "$name" "$scen" "$rc" "$(( $(now) - t0 ))" "$cap" "$([ "$rc" -eq 124 ] || [ "$rc" -eq 137 ] && echo true || echo false)" >> "$SUITE"
  [ "$rc" -ne 137 ] || die "$name was KILLed after its cap and grace: its teardown may not have run; stop and clean up before anything else"
  return "$rc"
}

# the store on H3
store_env=$($H3_SSH "bash '$H3_RUNNER/scenarios/v3block/b6-store.sh' start '$H3_WORK' '$H3_WEED' '$STORE_IP' '$STORE_PORT_BASE'" < /dev/null) ||
  die "the store on H3 did not start"
printf '%s\n' "$store_env" > "$OUT/store.env"
get() { printf '%s\n' "$store_env" | sed -n "s/^$1=//p"; }
MP=$(get weed_master_port); FG=$(get weed_filer_grpc_port); METRICS=$(get store_metrics)
[ -n "$MP" ] && [ -n "$FG" ] && [ -n "$METRICS" ] || die "the store's env lines are incomplete"
common=(-env "product_src=$PRODUCT_SRC" -env "runner_src=$RUNNER_SRC" -env "weed=$WEED" -env "store_ip=$STORE_IP"
        -env "weed_master_port=$MP" -env "weed_filer_grpc_port=$FG")
heads=(-env "product_head=$PRODUCT_HEAD" -env "runner_head=$RUNNER_HEAD")

# lifecycle: image, 1, 2, 8, 9, 10
run lifecycle 5400 b6-lifecycle.yaml "${common[@]}" -env "work=$WORK_ROOT/b6-life" \
  -env "mirror=$MIRROR" -env "commit=$COMMIT" -env "modtar=$MODTAR"
# 12: churn
run churn 1200 b6-churn.yaml "${common[@]}" "${heads[@]}" -env "work=$WORK_ROOT/b6-churn"
# 13: master restart against the name count, all counts within one cap
end=$(( $(now) + 1680 ))
for n in $RESTART_NAMES; do
  left=$(( end - $(now) )); [ "$left" -gt 60 ] || { printf '{"run":"restart-%s","skipped":"cap"}\n' "$n" >> "$SUITE"; continue; }
  # three restarts need ~2.5 min of guest writes; a shorter window fits every name count into the cap
  run "restart-$n" "$left" b6-restart.yaml "${common[@]}" "${heads[@]}" -env "work=$WORK_ROOT/b6-restart-$n" -env "names=$n" \
    -env guest_seconds=240 -env pause_seconds=15 || true
done
# 11: the boot storm, last, on its own blockmaster per step; stops at the first failing step or the cap
listening_in() { # LO HI: the listening TCP ports in [LO, HI]
  ss -Htln 2>/dev/null | awk -v lo="$1" -v hi="$2" '{ n = split($4, a, ":"); p = a[n] + 0; if (p >= lo && p <= hi) print p }' | sort -un
}
storm_ok=true
busy=$(listening_in "$STORM_PORT_BASE" "$STORM_PORT_MAX" | tr '\n' ' ')
if [ -n "$busy" ]; then
  printf '{"run":"storm","skipped":"ports listening in %s-%s before the storm: %s"}\n' "$STORM_PORT_BASE" "$STORM_PORT_MAX" "$busy" >> "$SUITE"; storm_ok=false
elif ps -eo comm= | grep -qx 'Runner.Worker'; then
  printf '{"run":"storm","skipped":"an Actions runner job (Runner.Worker) is active"}\n' >> "$SUITE"; storm_ok=false
fi
end=$(( $(now) + 1440 ))
$storm_ok && for c in $STORM_COUNTS; do
  if [ $(( STORM_PORT_BASE + 10 * (c + 2) )) -gt "$STORM_PORT_MAX" ]; then
    printf '{"run":"storm-%s","skipped":"port range: %s volumes need %s ports from %s, the grant ends at %s"}\n' \
      "$c" "$c" "$(( 10 * (c + 2) ))" "$STORM_PORT_BASE" "$STORM_PORT_MAX" >> "$SUITE"
    break
  fi
  left=$(( end - $(now) )); [ "$left" -gt 120 ] || { printf '{"run":"storm-%s","skipped":"cap"}\n' "$c" >> "$SUITE"; break; }
  run "storm-$c" "$left" storm.yaml -env "product_src=$PRODUCT_SRC" -env "runner_src=$RUNNER_SRC" "${heads[@]}" \
    -env "weed=$WEED" -env store=remote -env "store_ip=$STORE_IP" -env "store_metrics=$METRICS" \
    -env "weed_filer_grpc_port=$FG" -env "work=$WORK_ROOT/b6-storm-$c" -env "count=$c" -env spares=2 \
    -env "master_port=$STORM_MASTER_PORT" -env lock_dirs_test_only=false \
    -env base_port="$STORM_PORT_BASE" -env idle_seconds=60 -env storm_seconds=120 -env step_seconds=180 \
    -env restore_every_seconds=60 -env master_restart_seconds=900 && continue
  # The step ran end to end when its own judge wrote storm-check.json: a budget verdict there is v0 data
  # (no pass bar), recorded, and the stepping goes on. Anything short of that ends the storm.
  if [ -s "$WORK_ROOT/b6-storm-$c/storm-check.json" ]; then
    printf '{"run":"storm-%s","note":"judged: storm_check budget verdict recorded as data (v0 has no pass bar)"}\n' "$c" >> "$SUITE"
    continue
  fi
  if grep -q 'already listens' "$OUT/storm-$c.log" 2>/dev/null; then
    printf '{"run":"storm-%s","stopped":"port taken (another process bound a port of the range): not a product result"}\n' "$c" >> "$SUITE"
  fi
  break
done
left_over=$(listening_in "$STORM_PORT_BASE" "$STORM_PORT_MAX" | tr '\n' ' ')
[ -z "$left_over" ] || printf '{"storm_ports_left_listening":"%s"}\n' "$left_over" >> "$SUITE"

# the local-NVMe references (dry run: here, after the product rows; no SeaweedFS involved)
if [ -n "${BASELINE_DIR:-}" ]; then
  [ ! -e "$BASELINE_DIR" ] || die "BASELINE_DIR exists: $BASELINE_DIR (a fresh directory is required)"
  B="$S/b6-baseline.sh"; export B6_ROWS="$OUT/baseline-rows.jsonl"
  base() { # NAME CAP ARGS...: one baseline step under its cap (no runner: SIGTERM, then KILL)
    local name=$1 cap=$2; shift 2; local t0 rc=0; t0=$(now)
    timeout -k 60 "$cap" bash "$B" "$@" > "$OUT/baseline-$name.log" 2>&1 || rc=$?
    printf '{"run":"baseline-%s","exit":%s,"wall_s":%s,"cap_s":%s}\n' "$name" "$rc" "$(( $(now) - t0 ))" "$cap" >> "$SUITE"
    return "$rc"
  }
  if base image 1200 image "$BASELINE_DIR" "$MIRROR" "$COMMIT" "$MODTAR" 200 17179869184; then
    tree=$(tail -1 "$OUT/baseline-image.log")
    for r in 1 2 3 4 5; do base "cold-$r" 300 cold "$BASELINE_DIR" "$r" "$tree" || true; done
    for r in 1 2 3 4 5; do base "warm-$r" 300 warm "$BASELINE_DIR" "$r" "$tree" || true; done
    base copies-10 900 copies "$BASELINE_DIR" 10 "$tree" || true
  fi
  base churn 1200 churn "$BASELINE_DIR" 24 4 256 || true
  rm -f "$BASELINE_DIR/ws0.img"
fi

# the store's teardown, then the rows of every run in one place
$H3_SSH "bash '$H3_RUNNER/scenarios/v3block/b6-store.sh' stop '$H3_WORK'" < /dev/null > "$OUT/store-stop.log" 2>&1 ||
  printf '{"store_stop":"failed: see store-stop.log"}\n' >> "$SUITE"
find "$OUT" -name 'b6-rows*' -type f > "$OUT/rows-files.txt"
echo "b6-suite: done; runs in $SUITE"

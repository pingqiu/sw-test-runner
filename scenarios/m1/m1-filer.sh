#!/usr/bin/env bash
# m1-filer.sh: the M1 filer scenario's steps (scenarios/m1/m1-filer.yaml), as
# one script kept with the run's evidence (copied into WORK/m1). Every
# measured operation is the driver's (cmd/m1-filer: the product's own
# client); this script only sequences the phases, finds the processes this
# run spawned (WORK/owned, by pid AND start time) and restarts the filer.
#
#   m1-filer.sh build  RUNNER WORK SRC        build the driver into WORK/bin/m1-filer inside the
#                                             product checkout SRC (build-m1filer.sh: the runner
#                                             module never imports the product); SRC's commit in
#                                             WORK/m1/product.sha and in every run record
#   m1-filer.sh ladder WORK                   for each N of $LADDER: fill to N, then measure at N
#   m1-filer.sh cold   WORK TOKEN OWN         stop the filer, start it again under a cgroup
#                                             memory cap (systemd-run --scope -p
#                                             MemoryMax=$COLD_MEMORY_MAX), wait until it answers,
#                                             drop its store from the page cache, then measure at
#                                             the top N (point "cold")
#   m1-filer.sh delete WORK TOKEN OWN         with DELETE_ON=uncapped (the default) a capped filer
#                                             is first restarted without the cap; then measure
#                                             (predelete), delete volume $DELETE_VOLUME through the
#                                             product, measure the rest at once (postdelete-0m) and
#                                             after $DELETE_WAIT seconds (postdelete-10m)
#
# The driver's settings come from the environment: LADDER, SEED, PER_VOLUME,
# FILL_C, CREATE_SAMPLE, CONCS, LOOKUPS, UPDATES_PER_VOLUME, STALE_EVERY,
# LIST_PAGES, LIST_FULL, RAND_SEED, FILER_GRPC, FILER_METRICS, VOLUME_HTTP,
# WEED, COLD_MEMORY_MAX, COLD_EVICT, DELETE_VOLUME, DELETE_WAIT, DELETE_ON
# and, for the restarts, FP FG FM MP (the filer's ports and the master's).
set -euo pipefail
PROC=${PROC:-/proc}
# KILL and SYSTEMD_RUN exist for the controls (stand-ins); the run uses kill and systemd-run.
KILL=${KILL:-kill}
SYSTEMD_RUN=${SYSTEMD_RUN:-systemd-run}
# STAT_READ reads /proc/PID/stat (cat); a control replaces it to change an
# identity between two reads.
STAT_READ=${STAT_READ:-cat}

die() { echo "m1-filer.sh: $*" >&2; exit 1; }

start_of() { # PID -> start time (field 22 of stat, counted after the last ')')
  local s
  s=$($STAT_READ "$PROC/$1/stat" 2>/dev/null) || return 1
  s=${s##*) }
  set -- $s
  echo "${20}"
}

# running_ident WORK NAME...: "PID START" of the LAST ledger entry with one
# of the names whose process still runs with its recorded start time (the
# ledger's identity, never a fresh read); "" if none.
running_ident() {
  local w=$1; shift
  local line pid st name n
  while read -r pid st name; do
    for n in "$@"; do
      if [ "$name" = "$n" ] && [ "$(start_of "$pid" 2>/dev/null || true)" = "$st" ]; then line="$pid $st"; fi
    done
  done < "$w/owned"
  echo "${line:-}"
}

# running_pid WORK NAME...: the pid of running_ident (for the env record).
running_pid() { local id; id=$(running_ident "$@"); echo "${id%% *}"; }

# drive PHASE POINT [ARGS...]: one driver invocation, appending to the history.
drive() {
  local w=$WORK phase=$1 point=$2; shift 2
  local fpid vpid
  fpid=$(running_pid "$w" weed-filer weed-filer-cold weed-filer-warm)
  vpid=$(running_pid "$w" weed-volume)
  "$w/bin/m1-filer" --phase "$phase" --point "$point" --history "$w/m1/history.jsonl" --seed "$SEED" \
    --product-log "$w/m1/product.log" --filer-grpc "$FILER_GRPC" --per-volume "$PER_VOLUME" \
    --weed "$WEED" --filer-metrics "$FILER_METRICS" --filer-store-dir "$w/weed/f" \
    --volume-http "$VOLUME_HTTP" ${fpid:+--filer-pid "$fpid"} ${vpid:+--volume-pid "$vpid"} "$@"
}

measure() { # POINT N [ARGS...]
  local point=$1 n=$2; shift 2
  drive measure "$point" --n "$n" --concs "$CONCS" --lookups "$LOOKUPS" --updates-per-volume "$UPDATES_PER_VOLUME" \
    --stale-every "$STALE_EVERY" --list-pages "$LIST_PAGES" --list-full "$LIST_FULL" --rand-seed "$RAND_SEED" "$@"
}

# stop_filer WORK NAME: SIGTERM to this run's running filer NAME, by the
# ledger's recorded identity (pid AND start time): read again right before
# the signal, and if it changed (the pid now holds another process) or
# cannot be read, nothing is sent. Then wait until that identity is gone.
stop_filer() {
  local id fpid st cur
  id=$(running_ident "$1" "$2")
  [ -n "$id" ] || die "no running $2 of this run in $1/owned"
  fpid=${id%% *} st=${id#* }
  cur=$(start_of "$fpid" 2>/dev/null) || die "$2 (pid $fpid): its identity cannot be read: nothing sent"
  [ "$cur" = "$st" ] || die "$2 (pid $fpid): start $cur, the ledger's $st: another process holds the pid: nothing sent"
  $KILL -TERM "$fpid"
  for i in $(seq 1 600); do [ "$(start_of "$fpid" 2>/dev/null || true)" = "$st" ] || return 0; sleep 0.1; done
  die "$2 (pid $fpid) is still running 60 s after SIGTERM"
}

# start_filer WORK TOKEN OWN NAME [WRAPPER...]: spawn the filer again on the
# same store and ports (m0-own.sh spawn: recorded in the ledger, waited until
# its ports listen).
start_filer() {
  local w=$1 tok=$2 own=$3 name=$4; shift 4
  bash "$own" spawn "$w" "$tok" "$name" "$FP" "$FG" "$FM" -- "$@" \
    "$WEED" filer -ip=127.0.0.1 -port="$FP" -port.grpc="$FG" -master=127.0.0.1:"$MP" -defaultStoreDir="$w/weed/f" \
    -metricsIp=127.0.0.1 -metricsPort="$FM"
}

top_n() { local n=""; for x in $LADDER; do n=$x; done; echo "$n"; }

case "${1:-}" in
build)
  RUNNER=$2 WORK=$3 SRC=$4
  mkdir -p "$WORK/bin" "$WORK/m1"
  bash "$RUNNER/scenarios/m1/build-m1filer.sh" "$SRC" "$RUNNER" "$WORK/bin" build
  cp "$WORK/bin/m1-filer.product.sha" "$WORK/m1/product.sha"
  (cd "$RUNNER" && git rev-parse HEAD) > "$WORK/m1/runner.sha"
  cp "$0" "$WORK/m1/m1-filer.sh"
  ;;
ladder)
  WORK=$2
  for v in $LADDER; do case "$v" in ''|*[!0-9]*) die "LADDER holds $v: whole numbers" ;; esac; done
  drive ready ready
  for n in $LADDER; do
    drive fill "n$n" --target "$n" --c "$FILL_C" --create-sample "$CREATE_SAMPLE"
    measure "n$n" "$n"
  done
  ;;
cold)
  WORK=$2 TOK=$3 OWN=$4
  command -v "$SYSTEMD_RUN" >/dev/null || die "no systemd-run: the cold point's memory cap cannot be applied (nothing stopped)"
  stop_filer "$WORK" weed-filer
  start_filer "$WORK" "$TOK" "$OWN" weed-filer-cold \
    "$SYSTEMD_RUN" --scope --quiet --collect -p MemoryMax="$COLD_MEMORY_MAX" --unit="m1-filer-cold-$TOK" --
  # The capped filer's start re-reads (and compacts) the store, so the
  # eviction comes after it answers (probe: HEAD reads, retried), right
  # before the measure. --check-cold reads the residency once more just
  # before the measure: above 5% the point is typed cold_not_cold.
  drive probe cold
  if [ "$COLD_EVICT" = true ]; then drive evict cold; fi
  measure cold "$(top_n)" --check-cold
  ;;
delete)
  WORK=$2 TOK=$3 OWN=$4
  n=$(top_n)
  if [ "$DELETE_ON" = uncapped ] && [ -n "$(running_pid "$WORK" weed-filer-cold)" ]; then
    stop_filer "$WORK" weed-filer-cold
    start_filer "$WORK" "$TOK" "$OWN" weed-filer-warm
  fi
  measure predelete "$n"
  drive delete delete --volume "$DELETE_VOLUME"
  measure postdelete-0m "$n"
  sleep "$DELETE_WAIT"
  measure postdelete-10m "$n"
  ;;
*)
  die "usage: build RUNNER WORK SRC | ladder WORK | cold WORK TOKEN OWN | delete WORK TOKEN OWN"
  ;;
esac

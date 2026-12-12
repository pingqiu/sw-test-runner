#!/usr/bin/env bash
# b6-restart.sh: one blockmaster restart, measured (B6 scenario 13: master
# restart against the number of volume names it holds).
#
#   b6-restart.sh cycle WORK TOKEN CLI MASTER_ADDR LOGS VOLS CONTROL -- MASTER_CMD...
#
#   WORK/TOKEN  the run's m0-own.sh claim; the master is the LAST process the
#               ledger (WORK/owned) records as "blockmaster", and its start
#               time must still match /proc (else refused: nothing signalled)
#   CLI         sw-block; MASTER_ADDR the master's address
#   LOGS        a directory whose *.log files are the holders' logs
#   VOLS        the serving volumes (space separated)
#   CONTROL     one more serving volume whose holder is frozen (SIGSTOP) from
#               before the SIGTERM until the poll ends, then continued: no
#               holder can renew it, so its expiry_ns must NOT rise; if it
#               does, a restarted master set an expiry of its own and the
#               detector is not a renewal detector (detector_valid false)
#
# Steps: each serving volume's lease expiry_ns (`ops workspace show`) and the
# holders' fence / failed-renewal line counts; freeze CONTROL's holder; t0;
# SIGTERM to the master (the holders' outage starts when it stops
# answering), wait for it to exit (bounded 60 s): shutdown_ms; spawn
# MASTER_CMD through m0-own.sh (recorded in the ledger; returns once it holds
# MASTER_ADDR's port): listen_ms; then poll every volume's show every 200 ms
# (bounded 180 s) until its expiry_ns is later than before the stop: its first
# renewal answered after the restart. Then CONTROL's expiry is read once more
# and its holder continued. Every ms is from the SIGTERM. Prints one JSON line.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
OWN="$HERE/m0-own.sh"
die() { echo "b6-restart: $*" >&2; exit 2; }
now() { python3 -I -c 'import time; print(int(time.clock_gettime(time.CLOCK_MONOTONIC)*1000))'; }

[ "${1:-}" = cycle ] || die "usage: cycle WORK TOKEN CLI MASTER_ADDR LOGS VOLS -- MASTER_CMD..."
shift
[ $# -ge 9 ] || die "usage: cycle WORK TOKEN CLI MASTER_ADDR LOGS VOLS CONTROL -- MASTER_CMD..."
work=$1 tok=$2 cli=$3 maddr=$4 logs=$5 vols=$6 control=$7
shift 7
[ "$1" = "--" ] || die "expected -- before the master command"
shift
port=${maddr##*:}
case "$port" in ''|*[!0-9]*) die "MASTER_ADDR has no port: $maddr" ;; esac

expiry() { # VOL -> lease expiry_ns, or empty
  "$cli" ops workspace show --master "$maddr" --volume "$1" 2>/dev/null |
    sed -nE 's/.*lease expiry_ns: *([0-9]+).*/\1/p' | head -1
}
count() { # PATTERN -> matching lines in the holders' logs
  cat "$logs"/*.log 2>/dev/null | grep -c -- "$1" || true
}

declare -A before
for v in $vols; do
  e=$(expiry "$v"); [ -n "$e" ] || die "no lease expiry for $v before the stop"
  before[$v]=$e
done
f0=$(count 'workspace lease: fenced')
r0=$(count 'workspace lease: renewal failed')
c0=$(expiry "$control")
# the control's holder: this run's blockvolume (its binary under WORK) serving CONTROL, frozen if running
cpid=$(ps -eo pid=,args= | awk -v b="$work/bin/blockvolume" -v v="$control" '$2 == b && index($0, "--volume-id " v " ") { print $1 }' | head -1)
frozen=false
if [ -n "$cpid" ] && kill -STOP "$cpid" 2>/dev/null; then frozen=true; fi
thaw() { [ "$frozen" = true ] && kill -CONT "$cpid" 2>/dev/null; frozen=false; }
trap thaw EXIT

line=$(awk '$3 == "blockmaster" { l = $0 } END { print l }' "$work/owned")
[ -n "$line" ] || die "no blockmaster in $work/owned"
pid=${line%% *}; rest=${line#* }; start=${rest%% *}
[ -r "/proc/$pid/stat" ] || die "recorded blockmaster pid $pid is not running"
cur=$(awk '{ print $22 }' "/proc/$pid/stat")
[ "$cur" = "$start" ] || die "pid $pid is not the recorded blockmaster (start $cur, recorded $start)"
t0=$(now)
kill -TERM "$pid"
for _ in $(seq 1 600); do [ -e "/proc/$pid" ] || break; sleep 0.1; done
[ ! -e "/proc/$pid" ] || die "blockmaster $pid did not exit within 60 s of SIGTERM"
td=$(now)
bash "$OWN" spawn "$work" "$tok" blockmaster "$port" -- "$@" > /dev/null
tl=$(now)

declare -A got
left=$vols
deadline=$((t0 + 180000))
while [ -n "${left// /}" ] && [ "$(now)" -lt "$deadline" ]; do
  next=""
  for v in $left; do
    e=$(expiry "$v")
    if [ -n "$e" ] && [ "$e" -gt "${before[$v]}" ]; then got[$v]=$(( $(now) - t0 )); else next="$next $v"; fi
  done
  left=$next
  [ -n "${left// /}" ] && sleep 0.2
done

c1=$(expiry "$control")
# the line counts BEFORE the control's holder is continued: once it runs again it logs its own failed
# renewals and fence (its lease lapsed while frozen), which are not the restart's
f1=$(count 'workspace lease: fenced')
r1=$(count 'workspace lease: renewal failed')
thaw
valid=null
if [ -n "$c0" ] && [ -n "$c1" ]; then valid=false; [ "$c1" -le "$c0" ] && valid=true; fi
renew="{"; sep=""
for v in $vols; do renew="$renew$sep\"$v\":${got[$v]:-null}"; sep=","; done
renew="$renew}"
never=$(printf '%s\n' $left | grep -c . || true)
printf '{"from":"SIGTERM","shutdown_ms":%s,"listen_ms":%s,"renewal_ms":%s,"never_renewed":%s,"fences_added":%s,"failed_renewals_added":%s,"control":{"volume":"%s","frozen":%s,"expiry_before":%s,"expiry_after":%s,"detector_valid":%s}}\n' \
  "$((td - t0))" "$((tl - t0))" "$renew" "$never" "$((f1 - f0))" "$((r1 - r0))" "$control" \
  "$([ -n "$cpid" ] && echo true || echo false)" "${c0:-null}" "${c1:-null}" "$valid"

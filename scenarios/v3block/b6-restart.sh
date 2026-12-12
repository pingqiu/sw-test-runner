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
# MASTER_ADDR's port): listen_ms. A restarted master sets each lease's expiry
# itself when it comes back (the frozen control's expiry rises with no holder),
# so a rise past the pre-stop value is NOT a renewal. Per volume, its first
# expiry past the pre-stop value is the master's own (master_set_ms: when it
# moved); its first renewal answered after the restart is the first poll
# (every 200 ms, bounded 180 s) whose expiry_ns exceeds that first value by
# more than 200 ms. The control, polled the same way through the window, must
# never do so (no holder can renew it): detector_valid is true only then, which
# shows the rule separates the master's own expiries from renewals (it would
# not if the master recomputed an expiry at each query). Then its holder is
# continued. Every ms is from the SIGTERM. Prints one JSON line.
#
# Per holder, its own lease end: a holder's lease is valid for TTL - skew/2
# (30 s - 10 s = 20 s with the defaults) after its last successful renewal.
# The holder logs no successful renewal, so its age at the SIGTERM is taken
# from the master's view before the stop: the master issues expiry = renewal
# + TTL, so last_renewal_age_ms = SIGTERM (wall) - (expiry_before - TTL).
# headroom_ms = 20000 - last_renewal_age_ms - renewal_ms: what was left of the
# holder's own lease when its first renewal after the restart was answered
# (negative: it ran out first, and the holder fences). B6_TTL_MS and
# B6_VALIDITY_MS override 30000 and 20000.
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
t0=$(now); w0=$(date +%s%N)
kill -TERM "$pid"
for _ in $(seq 1 600); do [ -e "/proc/$pid" ] || break; sleep 0.1; done
[ ! -e "/proc/$pid" ] || die "blockmaster $pid did not exit within 60 s of SIGTERM"
td=$(now)
bash "$OWN" spawn "$work" "$tok" blockmaster "$port" -- "$@" > /dev/null
tl=$(now)

margin=200000000
declare -A got moved first
R=""; cmax=0
left=$vols
deadline=$((t0 + 180000))
while [ -n "${left// /}" ] && [ "$(now)" -lt "$deadline" ]; do
  next=""
  for v in $left; do
    e=$(expiry "$v")
    if [ -n "$e" ] && [ "$e" -gt "${before[$v]}" ] && [ -z "${first[$v]:-}" ]; then first[$v]=$e; moved[$v]=$(( $(now) - t0 )); fi
    if [ -n "${first[$v]:-}" ] && [ -n "$e" ] && [ "$e" -gt $(( ${first[$v]} + margin )) ]; then got[$v]=$(( $(now) - t0 )); else next="$next $v"; fi
  done
  c=$(expiry "$control")
  if [ -n "$c" ] && [ -n "$c0" ] && [ "$c" -gt "$c0" ]; then [ -n "$R" ] || R=$c; [ "$c" -gt "$cmax" ] && cmax=$c; fi
  left=$next
  [ -n "${left// /}" ] && sleep 0.2
done

c1=$(expiry "$control"); [ -n "$c1" ] && [ "$c1" -gt "$cmax" ] && cmax=$c1
# the line counts BEFORE the control's holder is continued: once it runs again it logs its own failed
# renewals and fence (its lease lapsed while frozen), which are not the restart's
f1=$(count 'workspace lease: fenced')
r1=$(count 'workspace lease: renewal failed')
thaw
valid=null
if [ -n "$R" ]; then valid=false; [ "$cmax" -le $(( R + margin )) ] && valid=true; fi
renew="{"; mset="{"; hold="{"; sep=""
ttl=${B6_TTL_MS:-30000} val=${B6_VALIDITY_MS:-20000}
for v in $vols; do
  renew="$renew$sep\"$v\":${got[$v]:-null}"; mset="$mset$sep\"$v\":${moved[$v]:-null}"
  age=$(( (w0 - (before[$v] - ttl * 1000000)) / 1000000 ))
  if [ -n "${got[$v]:-}" ]; then head=$(( val - age - got[$v] )); else head=null; fi
  hold="$hold$sep\"$v\":{\"last_renewal_age_ms\":$age,\"first_renewal_ms\":${got[$v]:-null},\"headroom_ms\":$head}"
  sep=","
done
renew="$renew}"; mset="$mset}"; hold="$hold}"
never=$(printf '%s\n' $left | grep -c . || true)
printf '{"from":"SIGTERM","shutdown_ms":%s,"listen_ms":%s,"master_set_ms":%s,"renewal_ms":%s,"holders":%s,"never_renewed":%s,"fences_added":%s,"failed_renewals_added":%s,"control":{"volume":"%s","frozen":%s,"expiry_before":%s,"master_set":%s,"max_seen":%s,"detector_valid":%s}}\n' \
  "$((td - t0))" "$((tl - t0))" "$mset" "$renew" "$hold" "$never" "$((f1 - f0))" "$((r1 - r0))" "$control" \
  "$([ -n "$cpid" ] && echo true || echo false)" "${c0:-null}" "${R:-null}" "${cmax:-null}" "$valid"

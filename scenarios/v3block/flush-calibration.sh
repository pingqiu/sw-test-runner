#!/usr/bin/env bash
# flush-calibration.sh DIR OUT [N]            the device's cost of flushing 1 MiB, measured in DIR
# flush-calibration.sh --identify-only DIR OUT  DIR's filesystem identity only
#
# DIR is a holder's durable root, where its WAL lives (v3_flush_calibration passes it). N runs (default 50) of a 1 MiB
# O_DIRECT write with fdatasync of DIR/flushcal (one file, overwritten each run). Each run's sample is dd's own report
# of its seconds (samples_from "dd"); where dd reported none for a run, every sample is the runner's timing around the
# dd instead (samples_from "runner", which also holds starting dd). The runner's timing is always kept (wall_ns) as a
# cross-check. OUT (JSON):
#   {"check": "flush-calibration", "n", "block_bytes", "dir", "path", "st_dev", "device", "p50_ns", "p99_ns", "max_ns"
#    (nearest rank), "samples_ns", "samples_from", "wall_ns", "dd_seconds"}
# --identify-only writes {"check": "durable-root", "path", "st_dev", "device"} for a directory that exists (it makes
# none). st_dev is the filesystem's device number (stat), device its source (df). checkers/pause_flatness.py accepts a
# calibration only on the filesystem of every durable root the run identified. No product is involved. A failed write
# fails the step and writes no OUT. The loop is bounded by N; each dd by the step's timeout. Inside the loop only dd is
# started: the clock is bash's EPOCHREALTIME (microseconds) and dd's report is read with builtins.
set -eu
esc() { printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'; }
identity() {  # DIR -> st_dev and device, or a failure
  st_dev=$(stat -c %d "$1") && case "$st_dev" in ''|*[!0-9]*) return 1 ;; esac
  device=$(df -P "$1" | awk 'NR == 2 { print $1 }') && [ -n "$device" ]
}
if [ "${1-}" = --identify-only ]; then
  [ $# -eq 3 ] || { echo "usage: flush-calibration.sh --identify-only DIR OUT" >&2; exit 2; }
  dir=$2 out=$3
  [ -d "$dir" ] || { echo "no directory: $dir (the holder makes its durable root)" >&2; exit 2; }
  identity "$dir" || { echo "the filesystem identity of $dir cannot be read" >&2; exit 1; }
  mkdir -p "$(dirname "$out")"
  printf '{"check":"durable-root","path":"%s","st_dev":%d,"device":"%s"}\n' "$(esc "$dir")" "$st_dev" "$(esc "$device")" > "$out.tmp"
  mv "$out.tmp" "$out"
  echo "durable root $dir: st_dev $st_dev on $device"
  exit 0
fi
[ $# -ge 2 ] && [ $# -le 3 ] || { echo "usage: flush-calibration.sh DIR OUT [N]" >&2; exit 2; }
dir=$1 out=$2 n=${3-50}
case "$n" in ''|0|*[!0-9]*) echo "N must be a positive integer: '$n'" >&2; exit 2 ;; esac
[ -d "$dir" ] || { echo "no directory: $dir" >&2; exit 2; }
[ -n "${EPOCHREALTIME-}" ] || { echo "bash without EPOCHREALTIME (bash 5 or later is needed)" >&2; exit 2; }
identity "$dir" || { echo "the filesystem identity of $dir cannot be read" >&2; exit 1; }
f="$dir/flushcal" errf="$dir/flushcal.err"
wall=() secs=()
for (( i = 0; i < n; i++ )); do
  t0=${EPOCHREALTIME/[.,]/}
  if ! LC_ALL=C dd if=/dev/zero of="$f" bs=1M count=1 oflag=direct conv=fdatasync 2> "$errf"; then
    echo "the 1 MiB direct write with fdatasync failed: $(cat "$errf")" >&2
    exit 1
  fi
  t1=${EPOCHREALTIME/[.,]/}
  wall+=("$(( (10#$t1 - 10#$t0) * 1000 ))")
  s=null
  mapfile -t lines < "$errf"
  for l in "${lines[@]}"; do
    case "$l" in *" copied, "*" s,"*) s=${l##* copied, }; s=${s%% s,*} ;; esac
  done
  case "$s" in null|*[!0-9.e+-]*|'') s=null ;; esac
  secs+=("$s")
done
# dd's own seconds as nanoseconds, every run or none (one awk for the whole list)
dd_ns=$(printf '%s\n' "${secs[@]}" | awk '$1 == "null" { bad = 1 } { v[NR] = sprintf("%.0f", $1 * 1e9); if (v[NR] + 0 <= 0) bad = 1 }
  END { if (!bad) for (i = 1; i <= NR; i++) print v[i] }')
if [ -n "$dd_ns" ]; then from=dd; mapfile -t samples <<< "$dd_ns"; else from=runner; samples=("${wall[@]}"); fi
sorted=$(printf '%s\n' "${samples[@]}" | sort -n)
rank() { printf '%s\n' "$sorted" | sed -n "$1p"; }  # nearest rank: the ceil(n * q / 100)-th smallest
p50=$(rank $(( (n * 50 + 99) / 100 )))
p99=$(rank $(( (n * 99 + 99) / 100 )))
max=$(rank "$n")
join() { local IFS=,; printf '%s' "$*"; }
mkdir -p "$(dirname "$out")"
printf '{"check":"flush-calibration","n":%d,"block_bytes":1048576,"dir":"%s","path":"%s","st_dev":%d,"device":"%s","p50_ns":%d,"p99_ns":%d,"max_ns":%d,"samples_ns":[%s],"samples_from":"%s","wall_ns":[%s],"dd_seconds":[%s]}\n' \
  "$n" "$(esc "$dir")" "$(esc "$f")" "$st_dev" "$(esc "$device")" "$p50" "$p99" "$max" "$(join "${samples[@]}")" "$from" \
  "$(join "${wall[@]}")" "$(join "${secs[@]}")" > "$out.tmp"
mv "$out.tmp" "$out"
echo "flush calibration in $dir: n=$n p50=${p50} ns p99=${p99} ns max=${max} ns (samples from $from) on $device (st_dev $st_dev)"

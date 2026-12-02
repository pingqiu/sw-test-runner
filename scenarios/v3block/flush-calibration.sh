#!/usr/bin/env bash
# flush-calibration.sh DIR OUT [N]: the device's cost of flushing 1 MiB, measured where the run's WAL lives.
#
# N runs (default 50) of a 1 MiB O_DIRECT write with fdatasync of DIR/flushcal (one file, overwritten each run), each
# timed around the dd, then OUT (JSON) with every sample and their p50, p99 and max (nearest rank):
#   {"check": "flush-calibration", "n", "block_bytes", "path", "device", "p50_ns", "p99_ns", "max_ns", "samples_ns",
#    "dd_seconds"}
# dd_seconds is dd's own report of each run (null where it printed none); the samples include starting dd. The p99
# calibrates checkers/pause_flatness.py --sync-flat. No product is involved. A failed write fails the step and writes
# no OUT. The loop is bounded by N; each dd by the step's timeout. Inside the loop only dd is started: the clock is
# bash's EPOCHREALTIME (microseconds) and dd's report is read with builtins.
set -eu
[ $# -ge 2 ] && [ $# -le 3 ] || { echo "usage: flush-calibration.sh DIR OUT [N]" >&2; exit 2; }
dir=$1 out=$2 n=${3-50}
case "$n" in ''|0|*[!0-9]*) echo "N must be a positive integer: '$n'" >&2; exit 2 ;; esac
[ -d "$dir" ] || { echo "no directory: $dir" >&2; exit 2; }
[ -n "${EPOCHREALTIME-}" ] || { echo "bash without EPOCHREALTIME (bash 5 or later is needed)" >&2; exit 2; }
f="$dir/flushcal" errf="$dir/flushcal.err"
samples=() secs=()
for (( i = 0; i < n; i++ )); do
  t0=${EPOCHREALTIME/[.,]/}
  if ! LC_ALL=C dd if=/dev/zero of="$f" bs=1M count=1 oflag=direct conv=fdatasync 2> "$errf"; then
    echo "the 1 MiB direct write with fdatasync failed: $(cat "$errf")" >&2
    exit 1
  fi
  t1=${EPOCHREALTIME/[.,]/}
  samples+=("$(( (10#$t1 - 10#$t0) * 1000 ))")
  s=null
  mapfile -t lines < "$errf"
  for l in "${lines[@]}"; do
    case "$l" in *" copied, "*" s,"*) s=${l##* copied, }; s=${s%% s,*} ;; esac
  done
  case "$s" in null|*[!0-9.e+-]*|'') s=null ;; esac
  secs+=("$s")
done
sorted=$(printf '%s\n' "${samples[@]}" | sort -n)
rank() { printf '%s\n' "$sorted" | sed -n "$1p"; }  # nearest rank: the ceil(n * q / 100)-th smallest
p50=$(rank $(( (n * 50 + 99) / 100 )))
p99=$(rank $(( (n * 99 + 99) / 100 )))
max=$(rank "$n")
device=$(df -P "$dir" 2>/dev/null | awk 'NR == 2 { print $1 }') || device=""
esc() { printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'; }
join() { local IFS=,; printf '%s' "$*"; }
mkdir -p "$(dirname "$out")"
printf '{"check":"flush-calibration","n":%d,"block_bytes":1048576,"path":"%s","device":"%s","p50_ns":%d,"p99_ns":%d,"max_ns":%d,"samples_ns":[%s],"dd_seconds":[%s]}\n' \
  "$n" "$(esc "$f")" "$(esc "$device")" "$p50" "$p99" "$max" "$(join "${samples[@]}")" "$(join "${secs[@]}")" > "$out.tmp"
mv "$out.tmp" "$out"
echo "flush calibration: n=$n p50=${p50} ns p99=${p99} ns max=${max} ns on ${device:-?} ($f)"

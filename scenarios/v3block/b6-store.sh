#!/usr/bin/env bash
# b6-store.sh: the B6 benchmark's SeaweedFS on its own host (H3), the store a
# store=remote scenario (storm.yaml, b6-lifecycle.yaml) points at. Every
# process is spawned and torn down through m0-own.sh, so a stop touches only
# what this run started.
#
#   b6-store.sh start WORK WEED IP PORT_BASE
#       claim WORK (exclusive), then start weed master, volume and filer on IP:
#         master  PORT_BASE     gRPC PORT_BASE+10000
#         volume  PORT_BASE+1   gRPC PORT_BASE+10001
#         filer   PORT_BASE+2   gRPC PORT_BASE+10002   metrics PORT_BASE+4
#       ready once the filer accepts a write. Prints the store's env lines
#       (store_ip, weed_filer_grpc_port, store_metrics, the ports) for the
#       scenario's -env flags.
#   b6-store.sh stop WORK
#       tear down what start recorded (m0-own.sh teardown with WORK's token).
#
# Refused before anything starts: a loopback IP, a port that is not a number,
# WEED not executable, WORK already claimed.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
OWN="$HERE/m0-own.sh"
die() { echo "b6-store: $*" >&2; exit 2; }

case "${1:-}" in
start)
  [ $# -eq 5 ] || die "usage: start WORK WEED IP PORT_BASE"
  work=$2 weed=$3 ip=$4 base=$5
  case "$ip" in ''|127.*|localhost) die "IP must be the host's LAN address, not $ip" ;; esac
  case "$base" in ''|*[!0-9]*) die "PORT_BASE is not a number: $base" ;; esac
  [ "$base" -ge 1024 ] && [ "$((base + 10004))" -le 65535 ] || die "PORT_BASE $base leaves no room for its gRPC ports"
  [ -x "$weed" ] || die "weed is not executable: $weed"
  mp=$base vp=$((base + 1)) fp=$((base + 2)) xp=$((base + 4))
  mg=$((mp + 10000)) vg=$((vp + 10000)) fg=$((fp + 10000))
  tok=$(bash "$OWN" claim "$work")
  printf '%s\n' "$tok" > "$work/b6-store.token"
  mkdir -p "$work/weed/m" "$work/weed/v" "$work/weed/f" "$work/log"
  "$weed" version > "$work/weed.version"
  bash "$OWN" spawn "$work" "$tok" weed-master $mp $mg -- "$weed" master -ip="$ip" -ip.bind="$ip" -port=$mp -port.grpc=$mg \
    -mdir="$work/weed/m" -volumeSizeLimitMB=1024 -defaultReplication=000
  bash "$OWN" spawn "$work" "$tok" weed-volume $vp $vg -- "$weed" volume -ip="$ip" -ip.bind="$ip" -port=$vp -port.grpc=$vg \
    -dir="$work/weed/v" -master="$ip:$mp" -max=0
  bash "$OWN" spawn "$work" "$tok" weed-filer $fp $fg -- "$weed" filer -ip="$ip" -ip.bind="$ip" -port=$fp -port.grpc=$fg \
    -master="$ip:$mp" -defaultStoreDir="$work/weed/f" -metricsPort=$xp
  "$weed" version | head -1 > "$work/probe"
  for _ in $(seq 1 120); do
    if curl -fs -m 5 -F file=@"$work/probe" "http://$ip:$fp/b6-probe/" >/dev/null; then
      printf 'store_ip=%s\nweed_master_port=%s\nweed_volume_port=%s\nweed_filer_port=%s\nweed_filer_grpc_port=%s\nstore_metrics=http://%s:%s/metrics\n' \
        "$ip" "$mp" "$vp" "$fp" "$fg" "$ip" "$xp"
      exit 0
    fi
    sleep 0.5
  done
  echo "b6-store: the filer never accepted a write" >&2; exit 1
  ;;
stop)
  [ $# -eq 2 ] || die "usage: stop WORK"
  work=$2
  [ -f "$work/b6-store.token" ] || die "no token in $work: nothing of this run to stop"
  bash "$OWN" teardown "$work" "$(cat "$work/b6-store.token")" "nqn.b6-store-none-"
  ;;
*)
  die "usage: start WORK WEED IP PORT_BASE | stop WORK"
  ;;
esac

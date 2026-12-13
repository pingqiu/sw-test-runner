#!/usr/bin/env bash
# b6-baseline.sh: the local-NVMe reference rows of the B6 lifecycle scenarios
# (1 cold boot, 2 warm boot, 8 N copies, 12 churn), on the same host class as
# the product rows, with no SeaweedFS. Root (losetup, mount). Each row is a
# line of B6_ROWS with "baseline": true in its label; times are
# CLOCK_MONOTONIC ms, read the same way as the product rows (b6-guest.sh).
#
#   b6-baseline.sh image DIR MIRROR COMMIT MODTAR SQLITE_MB SIZE_BYTES
#       DIR/ws0.img: the workspace image built exactly as b6-lifecycle's ws0
#       (b6-guest.sh populate on a loop device of the file); prints its tree.
#   b6-baseline.sh cold DIR REP TREE      a FULL copy of ws0.img (16 GiB by default;
#       the local stand-in for a restore, which on the product is lazy), losetup,
#       drop the page cache, mount + git status, verify; the copy is removed
#   b6-baseline.sh warm DIR REP TREE      umount and mount ws0.img again with the
#       page cache dropped between; git status, verify
#   b6-baseline.sh copies DIR N TREE      N copies of ws0.img in parallel (the
#       local reference of "N restores"), each mounted + git status; verify;
#       removed after
#   b6-baseline.sh churn DIR K P MIB      K images of 1 GiB, P at a time: create,
#       mkfs, mount, write MIB MiB (fsync), umount, remove; per-image ms
#
# Every loop device and mount this script makes is released before it exits
# (a trap), and only those: each is recorded in DIR/.b6-baseline-own.
#
# drop_caches is host-wide (it evicts every process's page cache): run this
# only on a host nothing else uses during the run, and say so in the run
# header; the rows carry "page_cache":"dropped host-wide".
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
G="$HERE/b6-guest.sh"
die() { echo "b6-baseline: $*" >&2; exit 2; }
now() { python3 -I -c 'import time; print(int(time.clock_gettime(time.CLOCK_MONOTONIC)*1000))'; }
[ -n "${B6_ROWS:-}" ] || die "B6_ROWS is not set"
drop() { sync; echo 3 > /proc/sys/vm/drop_caches; }

own=""
cleanup() {
  [ -n "$own" ] && [ -f "$own" ] || return 0
  tac "$own" | while read -r kind what; do
    case "$kind" in
      mnt) mountpoint -q "$what" && umount "$what" || true ;;
      loop) losetup -d "$what" 2>/dev/null || true ;;
    esac
  done
  : > "$own"
}
trap cleanup EXIT
attach() { # IMG -> loop device (recorded)
  local d; d=$(losetup --find --show "$1"); echo "loop $d" >> "$own"; echo "$d"
}
mounted() { echo "mnt $1" >> "$own"; }

[ $# -ge 2 ] || die "usage: image | cold | warm | copies | churn (see the header)"
cmd=$1 dir=$2
mkdir -p "$dir"
own="$dir/.b6-baseline-own"; : >> "$own"

case "$cmd" in
image)
  [ $# -eq 7 ] || die "usage: image DIR MIRROR COMMIT MODTAR SQLITE_MB SIZE_BYTES"
  img="$dir/ws0.img"; [ ! -e "$img" ] || die "$img exists"
  truncate -s "$7" "$img"
  dev=$(attach "$img")
  out=$(bash "$G" populate "$dev" "$dir/mnt-ws0" repo "$3" "$4" "$5" "$6"); mounted "$dir/mnt-ws0"
  bash "$G" umount "$dir/mnt-ws0"
  printf '{"label":{"scenario":"image","baseline":true,"at":"built"},"image":%s}\n' "$out" >> "$B6_ROWS"
  printf '%s' "$out" | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["tree"])'
  ;;
cold)
  [ $# -eq 4 ] || die "usage: cold DIR REP TREE"
  rep=$3 tree=$4 img="$dir/cold-$3.img" mnt="$dir/mnt-cold-$3"
  t0=$(now)
  cp --sparse=always "$dir/ws0.img" "$img"
  dev=$(attach "$img"); drop
  r=$(bash "$G" ready "$dev" "$mnt" repo); mounted "$mnt"
  v=$(bash "$G" verify "$mnt" repo "$tree") || true
  printf '{"label":{"scenario":"cold_boot","rep":%s,"baseline":true,"at":"ready","restore":"full image copy","page_cache":"dropped host-wide"},"start_ms":%s,"ready":%s,"verify":%s}\n' \
    "$rep" "$t0" "$r" "${v:-null}" >> "$B6_ROWS"
  bash "$G" umount "$mnt"; cleanup; rm -f "$img"
  ;;
warm)
  [ $# -eq 4 ] || die "usage: warm DIR REP TREE"
  rep=$3 tree=$4 mnt="$dir/mnt-warm"
  dev=$(attach "$dir/ws0.img")
  t0=$(now); drop
  r=$(bash "$G" ready "$dev" "$mnt" repo); mounted "$mnt"
  v=$(bash "$G" verify "$mnt" repo "$tree") || true
  printf '{"label":{"scenario":"warm_boot","rep":%s,"baseline":true,"at":"ready","page_cache":"dropped host-wide"},"start_ms":%s,"ready":%s,"verify":%s}\n' \
    "$rep" "$t0" "$r" "${v:-null}" >> "$B6_ROWS"
  bash "$G" umount "$mnt"; cleanup
  ;;
copies)
  [ $# -eq 4 ] || die "usage: copies DIR N TREE"
  n=$3 tree=$4 d=$(mktemp -d)
  t0=$(now)
  for i in $(seq 1 "$n"); do cp --sparse=always "$dir/ws0.img" "$dir/copy-$i.img" & done
  wait
  for i in $(seq 1 "$n"); do dev=$(attach "$dir/copy-$i.img"); echo "$dev" > "$d/$i.dev"; done
  drop
  for i in $(seq 1 "$n"); do ( bash "$G" ready "$(cat "$d/$i.dev")" "$dir/mnt-copy-$i" repo > "$d/$i.ready" ) & done
  wait
  for i in $(seq 1 "$n"); do mounted "$dir/mnt-copy-$i"; done
  t1=$(now); fails=0
  for i in $(seq 1 "$n"); do bash "$G" verify "$dir/mnt-copy-$i" repo "$tree" > /dev/null || fails=$((fails + 1)); done
  printf '{"label":{"scenario":"parallel_restores","n":%s,"baseline":true,"at":"all_ready","note":"N full image copies","page_cache":"dropped host-wide"},"start_ms":%s,"all_ready_ms":%s,"verify_failures":%s}\n' \
    "$n" "$t0" "$t1" "$fails" >> "$B6_ROWS"
  cleanup; rm -f "$dir"/copy-*.img; rm -rf "$d"
  ;;
churn)
  [ $# -eq 5 ] || die "usage: churn DIR K P MIB"
  k=$3 p=$4 mib=$5
  t0=$(now)
  # each image is its own subshell, its loop device and mount released by it
  seq 1 "$k" | xargs -P "$p" -I{} bash -c '
    set -e; img="$0/churn-{}.img"; mnt="$0/mnt-churn-{}"
    s=$(python3 -I -c "import time; print(int(time.clock_gettime(time.CLOCK_MONOTONIC)*1000))")
    truncate -s 1G "$img"; dev=$(losetup --find --show "$img")
    trap "mountpoint -q \"$mnt\" && umount \"$mnt\"; losetup -d $dev 2>/dev/null; rm -f \"$img\"" EXIT
    mkfs.ext4 -F -q "$dev"; mkdir -p "$mnt"; mount "$dev" "$mnt"
    dd if=/dev/urandom of="$mnt/b6-data.bin" bs=1M count="$1" conv=fsync status=none
    umount "$mnt"
    e=$(python3 -I -c "import time; print(int(time.clock_gettime(time.CLOCK_MONOTONIC)*1000))")
    echo "{}:$((e - s))" >> "$0/churn-ms.txt"' "$dir" "$mib"
  t1=$(now)
  all=$(sort -t: -k1,1n "$dir/churn-ms.txt" | awk -F: 'BEGIN{printf "{"} {printf "%s\"%s\":%s", (NR>1?",":""), $1, $2} END{printf "}"}')
  printf '{"label":{"scenario":"churn","baseline":true,"at":"done","note":"batched, loop images"},"start_ms":%s,"end_ms":%s,"image_ms":%s}\n' \
    "$t0" "$t1" "$all" >> "$B6_ROWS"
  rm -f "$dir/churn-ms.txt"
  ;;
*)
  die "usage: image | cold | warm | copies | churn (see the header)"
  ;;
esac

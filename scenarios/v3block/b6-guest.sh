#!/usr/bin/env bash
# b6-guest.sh: the guest side of the B6 lifecycle scenarios, run on the holder
# host (root, kernel NVMe/TCP). Every timed subcommand prints one JSON line;
# times are CLOCK_MONOTONIC milliseconds read here, so one host's steps can
# be subtracted.
#
#   b6-guest.sh dev NQN                 the one block device of the subsystem NQN
#                                       (waits up to 30 s); prints /dev/nvmeXnY
#   b6-guest.sh ready DEV MNT REPO      mount DEV on MNT (created), then run
#                                       `git -C MNT/REPO status --porcelain`;
#                                       JSON: start/mounted/ready ms, git exit, entries
#   b6-guest.sh umount MNT              sync -f, then umount (refused if not a mountpoint)
#   b6-guest.sh populate DEV MNT REPO MIRROR COMMIT MODTAR SQLITE_MB
#                                       mkfs.ext4 DEV, mount, clone MIRROR at COMMIT into
#                                       MNT/REPO (no network: a local bare mirror), unpack
#                                       MODTAR (a tar of a Go module cache) into MNT/gomod,
#                                       write a SQLITE_MB SQLite database (WAL) at MNT/app.db,
#                                       sync; JSON: the tree hash of MNT (b6-tree) and sizes
#   b6-guest.sh tree MNT                sha256 over every regular file's path and content
#                                       under MNT (sorted; lost+found and every .git/index
#                                       excluded: git status may rewrite the index, and its
#                                       exit plus fsck --full cover the repository)
#   b6-guest.sh barrier CLI MASTER SPEC VOL BOUND
#                                       poll `ops workspace force-move --dry-run` of VOL to its
#                                       second host (the node entry after its placement in the
#                                       cluster spec SPEC), at the epoch `ops workspace show`
#                                       reports, every 2 s until the master accepts it (bounded
#                                       BOUND s): the barrier the product imposes, not a sleep.
#                                       JSON: accepted_ms (since this call), attempts, epoch
#   b6-guest.sh delete CLI MASTER FILER CP VOL BOUND
#                                       `ops chunk volume-delete` of VOL with ONE request id, rerun
#                                       every 3 s until it answers "deleted" (bounded BOUND s): right
#                                       after a stop the delete waits out the lease horizon, answering
#                                       not_admitted (exit 1 before its reservation, exit 75 after);
#                                       JSON: deleted_ms (since this call), attempts, last exit
#   b6-guest.sh mark LABEL              append {"label":LABEL,"start_ms":now} to B6_ROWS: the
#                                       request time, taken right before the operation
#   b6-guest.sh acct LABEL [KEY JSON]   append {"label":LABEL,"mono_ms":now,"net":...,
#                                       "store":...} to B6_ROWS (and KEY: JSON when given), from
#                                       b6_account.py (B6_ACC) net-read B6_TABLE and store
#                                       B6_ROOT B6_WEED B6_WMASTER B6_CP (local and SeaweedFS),
#                                       and "cg": cgroup B6_CGROUP (CPU and memory of the run's
#                                       cgroup subtree and its leaves) when B6_CGROUP is set
#   b6-guest.sh verify MNT REPO TREE    git fsck --full of MNT/REPO and the tree hash of MNT
#                                       compared with TREE; JSON: fsck exit, tree, match
set -euo pipefail
die() { echo "b6-guest: $*" >&2; exit 2; }
now() { python3 -I -c 'import time; print(int(time.clock_gettime(time.CLOCK_MONOTONIC)*1000))'; }

tree() {
  ( cd "$1" && find . \( -path ./lost+found -o -path '*/.git/index' \) -prune -o -type f -print0 | LC_ALL=C sort -z |
      xargs -0 -r sha256sum -z ) |
    sha256sum | cut -d' ' -f1
}

need_env() { for v in "$@"; do [ -n "${!v:-}" ] || die "$v is not set"; done; }

case "${1:-}" in
dev)
  [ $# -eq 2 ] || die "usage: dev NQN"
  nqn=$2
  for _ in $(seq 1 60); do
    ns=$(for d in /sys/class/nvme/nvme*; do
           [ -e "$d/subsysnqn" ] && [ "$(cat "$d/subsysnqn")" = "$nqn" ] || continue
           for n in "$d"/nvme*n*; do [ -e "$n" ] && basename "$n"; done
         done | sed -E 's/^(nvme[0-9]+)c[0-9]+(n[0-9]+)$/\1\2/' | sort -u)
    if [ "$(printf '%s\n' "$ns" | grep -c .)" = 1 ] && [ -b "/dev/$ns" ]; then echo "/dev/$ns"; exit 0; fi
    sleep 0.5
  done
  echo "b6-guest: no single block device of $nqn: '$ns'" >&2; exit 1
  ;;
ready)
  [ $# -eq 4 ] || die "usage: ready DEV MNT REPO"
  dev=$2 mnt=$3 repo=$4
  [ -b "$dev" ] || die "not a block device: $dev"
  mkdir -p "$mnt"
  mountpoint -q "$mnt" && die "$mnt is already a mountpoint"
  t0=$(now)
  mount "$dev" "$mnt"
  t1=$(now)
  out=$(git -C "$mnt/$repo" status --porcelain 2>/dev/null) && rc=0 || rc=$?
  n=$(printf '%s' "$out" | grep -c . || true)
  t2=$(now)
  printf '{"start_ms":%s,"mounted_ms":%s,"ready_ms":%s,"mount_ms":%s,"git_status_ms":%s,"git_exit":%s,"entries":%s}\n' \
    "$t0" "$t1" "$t2" "$((t1 - t0))" "$((t2 - t1))" "$rc" "$n"
  [ "$rc" -eq 0 ]
  ;;
umount)
  [ $# -eq 2 ] || die "usage: umount MNT"
  mountpoint -q "$2" || die "$2 is not a mountpoint"
  sync -f "$2"
  umount "$2"
  ;;
populate)
  [ $# -eq 8 ] || die "usage: populate DEV MNT REPO MIRROR COMMIT MODTAR SQLITE_MB"
  dev=$2 mnt=$3 repo=$4 mirror=$5 commit=$6 modtar=$7 mb=$8
  [ -b "$dev" ] || die "not a block device: $dev"
  git -C "$mirror" cat-file -e "$commit^{commit}" || die "commit $commit is not in $mirror"
  [ -f "$modtar" ] || die "no module cache tar: $modtar"
  case "$mb" in ''|*[!0-9]*) die "SQLITE_MB is not a number: $mb" ;; esac
  mkfs.ext4 -F -q -E lazy_itable_init=0,lazy_journal_init=0 "$dev"
  mkdir -p "$mnt"
  mount "$dev" "$mnt"
  git clone -q --no-checkout "$mirror" "$mnt/$repo"
  git -C "$mnt/$repo" checkout -q "$commit"
  [ "$(git -C "$mnt/$repo" rev-parse HEAD)" = "$commit" ] || die "checkout is not at $commit"
  mkdir -p "$mnt/gomod"
  tar -xf "$modtar" -C "$mnt/gomod"
  python3 -I - "$mnt/app.db" "$mb" <<'PY'
import os, sqlite3, sys
path, mb = sys.argv[1], int(sys.argv[2])
db = sqlite3.connect(path)
db.execute("pragma journal_mode=wal")
db.execute("create table t (id integer primary key, v blob)")
row = os.urandom(4096)
for i in range(mb * 256):
    db.execute("insert into t (v) values (?)", (row,))
    if i % 1000 == 999:
        db.commit()
db.commit()
db.execute("pragma wal_checkpoint(truncate)")
db.close()
PY
  sync -f "$mnt"
  printf '{"tree":"%s","used_bytes":%s,"files":%s}\n' "$(tree "$mnt")" \
    "$(df -B1 --output=used "$mnt" | tail -1 | tr -d ' ')" "$(find "$mnt" -type f | wc -l)"
  ;;
tree)
  [ $# -eq 2 ] || die "usage: tree MNT"
  tree "$2"
  ;;
verify)
  [ $# -eq 4 ] || die "usage: verify MNT REPO TREE"
  mnt=$2 repo=$3 want=$4
  rc=0; git -C "$mnt/$repo" fsck --full >/dev/null 2>&1 || rc=$?
  got=$(tree "$mnt")
  m=false; [ "$got" = "$want" ] && m=true
  printf '{"fsck_exit":%s,"tree":"%s","match":%s}\n' "$rc" "$got" "$m"
  [ "$rc" -eq 0 ] && [ "$m" = true ]
  ;;
barrier)
  [ $# -eq 6 ] || die "usage: barrier CLI MASTER SPEC VOL BOUND"
  cli=$2 master=$3 spec=$4 vol=$5 bound=$6
  read -r host data ctrl < <(python3 -I - "$spec" "$vol" <<'PY'
import re, sys
text = open(sys.argv[1]).read(); vol = sys.argv[2]
nodes = re.findall(r"- server_id: (\S+)\n\s+data_addr: (\S+)\n\s+ctrl_addr: (\S+)", text)
m = re.search(r"- id: %s\n(?:.*\n)*?\s+- server_id: (\S+)" % re.escape(vol), text)
if not m:
    sys.exit("no placement for %s in %s" % (vol, sys.argv[1]))
ids = [n[0] for n in nodes]
i = ids.index(m.group(1))
if i + 1 >= len(nodes):
    sys.exit("no second host after %s" % m.group(1))
print(*nodes[i + 1])
PY
  ) || die "no second host of $vol in $spec"
  epoch=$("$cli" ops workspace show --master "$master" --volume "$vol" 2>/dev/null | sed -nE 's/^epoch: *([0-9]+).*/\1/p' | head -1)
  [ -n "$epoch" ] || die "no epoch for $vol"
  t0=$(now); n=0
  while :; do
    n=$((n + 1))
    # the dry run exits 0 for either answer; its verdict is the printed line "forced move admitted"
    # (or "forced move not admitted[: reason]")
    out=$("$cli" ops workspace force-move --master "$master" --volume "$vol" --target-host "$host" --target-data "$data" \
         --target-ctrl "$ctrl" --request-id "b6-fm-$vol" --confirm-forced "$vol@$epoch" --dry-run 2>/dev/null) || out=
    if printf '%s\n' "$out" | grep -qE '^forced move admitted(:|$)'; then
      printf '{"accepted_ms":%s,"attempts":%s,"epoch":%s}\n' "$(( $(now) - t0 ))" "$n" "$epoch"; exit 0
    fi
    [ $(( $(now) - t0 )) -lt $(( bound * 1000 )) ] || die "the forced move's dry run was not accepted within ${bound}s ($n attempts)"
    sleep 2
  done
  ;;
delete)
  [ $# -eq 7 ] || die "usage: delete CLI MASTER FILER CP VOL BOUND"
  cli=$2 master=$3 filer=$4 cp=$5 vol=$6 bound=$7
  t0=$(now); n=0; rc=0
  while :; do
    n=$((n + 1)); rc=0
    out=$("$cli" ops chunk volume-delete --volume "$vol" --chunk-filer "$filer" --master "$master" --chunk-path "$cp" \
           --request-id "b6-del-$vol" 2>/dev/null) || rc=$?
    case "$out" in *'"state":"deleted"'*)
      printf '{"deleted_ms":%s,"attempts":%s,"exit":%s}\n' "$(( $(now) - t0 ))" "$n" "$rc"; exit 0 ;;
    esac
    [ $(( $(now) - t0 )) -lt $(( bound * 1000 )) ] || die "$vol not deleted within ${bound}s ($n attempts, last exit $rc): ${out:0:300}"
    sleep 3
  done
  ;;
mark)
  [ $# -eq 2 ] || die "usage: mark LABEL"
  need_env B6_ROWS
  t=$(now)
  case "$t" in ''|*[!0-9]*) die "no monotonic time: '$t'" ;; esac
  printf '{"label":%s,"start_ms":%s}\n' "$2" "$t" >> "$B6_ROWS"
  ;;
acct)
  [ $# -eq 2 ] || [ $# -eq 4 ] || die "usage: acct LABEL [KEY JSON]"
  need_env B6_ROWS B6_ACC B6_TABLE B6_ROOT B6_WEED B6_WMASTER B6_CP
  t=$(now)
  case "$t" in ''|*[!0-9]*) die "no monotonic time: '$t'" ;; esac
  net=$(python3 -I "$B6_ACC" net-read "$B6_TABLE")
  st=$(python3 -I "$B6_ACC" store "$B6_ROOT" "$B6_WEED" "$B6_WMASTER" "$B6_CP")
  cg=null
  if [ -n "${B6_CGROUP:-}" ]; then cg=$(python3 -I "$B6_ACC" cgroup "$B6_CGROUP"); fi
  if [ $# -eq 4 ]; then
    printf '{"label":%s,"mono_ms":%s,"net":%s,"store":%s,"cg":%s,"%s":%s}\n' "$2" "$t" "$net" "$st" "$cg" "$3" "$4" >> "$B6_ROWS"
  else
    printf '{"label":%s,"mono_ms":%s,"net":%s,"store":%s,"cg":%s}\n' "$2" "$t" "$net" "$st" "$cg" >> "$B6_ROWS"
  fi
  ;;
*)
  die "usage: dev | ready | umount | populate | tree | verify | mark | acct"
  ;;
esac

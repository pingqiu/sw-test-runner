#!/bin/bash
# On the box, as root: after a run whose unit was stopped (its teardown never ran), release that run's own leftovers:
# lazy-unmount every mount under its run directory and disconnect the nvme-tcp subsystems named for its tag.
# Usage: release.sh SOAKDIR TAG   -> prints what is left (mounts, subsystems, product processes).
# Refuses (exit 2, touching nothing) a TAG outside [a-z0-9]{1,32} or a SOAKDIR that is not an absolute
# ROOT/TAG with a non-root ROOT: either would widen a pattern to other runs or to the whole box.
# Exit 4 when a mount or a subsystem of the run is left. RELEASE_MOUNTS names the mounts table (tests).
set -u
S=${1:-}; TAG=${2:-}; M=${RELEASE_MOUNTS:-/proc/mounts}
if ! [[ $TAG =~ ^[a-z0-9]{1,32}$ ]]; then echo "release: refused: tag '$TAG' is not [a-z0-9]{1,32}" >&2; exit 2; fi
P=${S%/}
if [[ $P != /* || ${P##*/} != "$TAG" || ${P%/*} == "" || $P == *//* || $P == *'/../'* || $P == *'/./'* ]]; then
  echo "release: refused: soak dir '$S' is not an absolute ROOT/$TAG" >&2; exit 2
fi
mine() { awk -v p="$P/" 'index($2, p) == 1 {print $2}' "$M"; }
for m in $(mine | sort -r); do umount -l "$m" && echo "umounted $m"; done
for n in $(nvme list-subsys 2>/dev/null | grep -o "nqn[^ ]*:op-$TAG-[a-z0-9]*" | sort -u); do nvme disconnect -n "$n"; done
lm=$(mine | wc -l); ls=$(nvme list-subsys 2>/dev/null | grep -c "op-$TAG-")
echo "left: mounts $lm subsystems $ls product_processes $(pgrep -c 'weed|blockmaster|blockvolume')"
[ "$lm" -eq 0 ] && [ "$ls" -eq 0 ] || exit 4

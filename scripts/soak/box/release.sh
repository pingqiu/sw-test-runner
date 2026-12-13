#!/bin/bash
# On the box, as root: after a run whose unit was stopped (its teardown never ran), release that run's own leftovers:
# lazy-unmount every mount under its run directory and disconnect the nvme-tcp subsystems named for its tag.
# Usage: release.sh SOAKDIR TAG   -> prints what is left (mounts, subsystems, product processes).
set -u
S=$1; TAG=$2
for m in $(awk -v p="^$S/" '$2 ~ p {print $2}' /proc/mounts | sort -r); do umount -l "$m" && echo "umounted $m"; done
for n in $(nvme list-subsys 2>/dev/null | grep -o "nqn[^ ]*:op-$TAG-[a-z0-9]*" | sort -u); do nvme disconnect -n "$n"; done
echo "left: mounts $(awk -v p="^$S/" '$2 ~ p' /proc/mounts | wc -l) subsystems $(nvme list-subsys 2>/dev/null | grep -c "op-$TAG-") product_processes $(pgrep -c 'weed|blockmaster|blockvolume')"

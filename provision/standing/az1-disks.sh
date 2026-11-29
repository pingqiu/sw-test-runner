#!/bin/bash
# az1-disks.sh: decide which local disk holds the two test groups' roots, and print it on one line:
#   two DEV_A DEV_B   two local NVMe disks (group a on the first, group b on the second)
#   one DEV           one local NVMe disk (both group roots on it)
#   temp SOURCE       no local NVMe disk: the temporary disk mounted on /mnt
# It refuses (exit 1, reason on stderr) when discovery fails, when there are more than two local NVMe disks, or
# when /mnt is not a mounted disk separate from the OS disk: the heavy test store never lands on the OS disk.
set -uo pipefail
out=$(lsblk -dn -o NAME,MODEL) || { echo "az1-disks: lsblk failed; refusing" >&2; exit 1; }
disks=()
while read -r name model; do
	[[ $model == *"NVMe Direct Disk"* ]] && disks+=("/dev/$name")
done <<<"$out"
mapfile -t disks < <(printf '%s\n' "${disks[@]+"${disks[@]}"}" | sed '/^$/d' | sort)
case ${#disks[@]} in
2) echo "two ${disks[0]} ${disks[1]}" ;;
1) echo "one ${disks[0]}" ;;
0)
	src=$(findmnt -n -o SOURCE /mnt) && [[ -n $src ]] || {
		echo "az1-disks: no local NVMe disk, and /mnt is not a mounted temporary disk; refusing" >&2
		exit 1
	}
	root=$(findmnt -n -o SOURCE /) || { echo "az1-disks: cannot read the OS disk's mount; refusing" >&2; exit 1; }
	[[ $src != "$root" ]] || { echo "az1-disks: /mnt is on the OS disk ($src); refusing" >&2; exit 1; }
	echo "temp $src"
	;;
*)
	echo "az1-disks: ${#disks[@]} local NVMe disks, expected at most 2; refusing" >&2
	exit 1
	;;
esac

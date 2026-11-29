#!/bin/bash
# az1-disks.sh: decide which local disk holds the two test groups' roots, and print it on one line:
#   two DEV_A DEV_B   two local NVMe disks (group a on the first, group b on the second)
#   one DEV           one local NVMe disk (both group roots on it)
#   temp DEV          no local NVMe disk: the temporary disk mounted on /mnt (decided by device, not by name)
# It refuses (exit 1, reason on stderr) when discovery fails, when there are more than two local NVMe disks, or
# when /mnt is not a mounted disk separate from the OS disk: the heavy test store never lands on the OS disk.
set -uo pipefail
# disk_of MAJ:MIN prints the whole disk backing that device (its parent for a partition); disk_name its own name.
lsblk_pairs() { lsblk -ndP -o NAME,PKNAME "/dev/block/$1"; }
disk_of() {
	local out name pk
	out=$(lsblk_pairs "$1") || return 1
	[[ $out =~ NAME=\"([^\"]*)\" ]] && name=${BASH_REMATCH[1]}
	[[ $out =~ PKNAME=\"([^\"]*)\" ]] && pk=${BASH_REMATCH[1]}
	[[ -n ${name:-} ]] || return 1
	echo "${pk:-$name}"
}
disk_name() {
	local out
	out=$(lsblk_pairs "$1") && [[ $out =~ ^NAME=\"([^\"]*)\" ]] && echo "${BASH_REMATCH[1]}"
}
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
	# Decided by backing device, never by the SOURCE string: /mnt must be a mount of its own device (not a bind of
	# an OS path, not an alias) whose disk is not the OS disk (not another partition of it).
	mnt=$(findmnt -n -o MAJ:MIN /mnt) && [[ -n $mnt ]] || {
		echo "az1-disks: no local NVMe disk, and /mnt is not a mounted temporary disk; refusing" >&2
		exit 1
	}
	root=$(findmnt -n -o MAJ:MIN /) && [[ -n $root ]] || { echo "az1-disks: cannot read the OS disk's device; refusing" >&2; exit 1; }
	[[ $mnt != "$root" ]] || { echo "az1-disks: /mnt is on the OS filesystem's device ($mnt); refusing" >&2; exit 1; }
	mdisk=$(disk_of "$mnt") || { echo "az1-disks: cannot read /mnt's disk ($mnt); refusing" >&2; exit 1; }
	rdisk=$(disk_of "$root") || { echo "az1-disks: cannot read the OS disk ($root); refusing" >&2; exit 1; }
	[[ $mdisk != "$rdisk" ]] || { echo "az1-disks: /mnt is on the OS disk $rdisk ($mnt); refusing" >&2; exit 1; }
	echo "temp /dev/$(disk_name "$mnt")"
	;;
*)
	echo "az1-disks: ${#disks[@]} local NVMe disks, expected at most 2; refusing" >&2
	exit 1
	;;
esac

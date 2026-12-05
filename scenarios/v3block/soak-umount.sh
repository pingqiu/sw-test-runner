#!/bin/bash
# soak-umount.sh WORK TOKEN MNT RECORD [BOUND_SECONDS]: unmount the soak
# session's filesystem at MNT, bounded, so the teardown after it can go on.
# It signals nothing: the session step ends its own guest commands (their
# process groups, by the ids recorded when they started) before it
# returns; a process found holding the mount here is listed for the
# record, never signalled (a listed process is not proven the run's, fuser
# -m lists the users of the whole filesystem, and a pid can be reused).
#
# Only for the run that acquired WORK (TOKEN is WORK's owner token, as
# m0-own.sh checks it). MNT must lie inside WORK after every symlink is
# resolved (realpath), and hold no ".." component. RECORD is the run's own
# mount record, written right after the session's mount: "SOURCE MAJ:MIN"
# as findmnt read them at MNT. Before every try the mount at MNT is read
# again and must be that device: another device (a replacement mount) is
# refused, nothing unmounted. Not mounted: nothing to do.
#
# Each second until BOUND_SECONDS (default 30): umount, each call bounded by
# timeout(1) at the budget left. Still busy at the bound: the holders
# (fuser -m, bounded the same way) are listed with pid, start time and
# command line, and, only while the mount is still the recorded device, a
# lazy unmount (umount -l, bounded) lets the teardown go on; exit 1 either
# way.
set -u
PROC=${PROC:-/proc}
work=${1:-} tok=${2:-} mnt=${3:-} rec=${4:-} bound=${5:-30}

say() { echo "soak-umount: $*"; }
die() { echo "soak-umount: $*" >&2; exit 2; }

owned() { # WORK TOKEN (as m0-own.sh)
  case "$2" in ''|*[!0-9a-f]*) return 1 ;; esac
  [ "${#2}" = 32 ] || return 1
  [ "$(cat "$1/.owner" 2>/dev/null)" = "$2" ]
}

[ -n "$work" ] && [ -n "$mnt" ] && [ -n "$rec" ] || die "usage: soak-umount.sh WORK TOKEN MNT RECORD [BOUND_SECONDS]"
case "$bound" in ''|*[!0-9]*) die "BOUND_SECONDS $bound is not a whole number" ;; esac
if ! owned "$work" "$tok"; then say "this run acquired no WORK ($work): nothing touched"; exit 0; fi
case "/$mnt/" in */../*) die "$mnt holds a '..' component: refused" ;; esac
cwork=$(realpath -e -- "$work" 2> /dev/null) || die "WORK $work cannot be resolved"
cmnt=$(realpath -e -- "$mnt" 2> /dev/null) || die "$mnt cannot be resolved"
case "$cmnt" in "$cwork"/*) ;; *) die "$mnt resolves to $cmnt, outside WORK ($cwork): refused" ;; esac
want=$(head -n1 -- "$rec" 2> /dev/null | tr -s ' ') || true
case "$want" in /*' '[0-9]*:[0-9]*) ;; *) die "no mount record of the session in $rec ('$want'): the mount's identity is unknown, nothing touched" ;; esac

end=$(( $(date +%s) + bound ))
left() { local l=$(( end - $(date +%s) )); [ "$l" -lt 2 ] && l=2; echo "$l"; }
# current: the mount at the canonical mount point, "SOURCE MAJ:MIN" (exit
# 0); exit 1 when findmnt answers that nothing is mounted there; exit 2
# when it did not answer (within the budget left, at least 2 s) or failed
# otherwise: unknown, never "not mounted".
current() {
  local out rc
  out=$(timeout -k 1 "$(left)" findmnt -n -o SOURCE,MAJ:MIN --mountpoint "$cmnt" 2> /dev/null); rc=$?
  case $rc in
    0) echo "$out" | head -n1 | tr -s ' ' ;;
    1) return 1 ;;
    *) return 2 ;;
  esac
}

now=$(current); rc=$?
case $rc in
  1) say "$cmnt not mounted: nothing to do"; exit 0 ;;
  2) die "the mount at $cmnt cannot be read (findmnt did not answer): nothing touched" ;;
esac
[ "$now" = "$want" ] || die "$cmnt holds $now, not the session's $want (its record): not the session's mount, nothing touched"
while :; do
  if timeout -k 1 "$(left)" umount -- "$cmnt" 2> /dev/null; then say "unmounted $cmnt ($want)"; exit 0; fi
  [ "$(date +%s)" -ge "$end" ] && break
  sleep 1
  now=$(current); rc=$?
  case $rc in
    1) say "$cmnt is no longer mounted"; exit 0 ;;
    2) say "the mount at $cmnt cannot be read any more (findmnt did not answer): no more tries, no lazy unmount"; exit 1 ;;
  esac
  [ "$now" = "$want" ] || die "$cmnt now holds $now, not the session's $want: a replacement mount, refused (nothing more unmounted)"
done

# Still busy at the bound: the holders, for the record (never signalled).
list=$(timeout -k 1 5 fuser -m -- "$cmnt" 2> /dev/null | tr -cs '0-9' '\n' | grep -x '[0-9][0-9]*')
for p in $list; do
  st=$(cat "$PROC/$p/stat" 2> /dev/null); st=${st##*) }; set -- $st; st=${20:-}
  cl=$(tr '\0' ' ' < "$PROC/$p/cmdline" 2> /dev/null)
  echo "soak-umount: holder pid $p start ${st:-unknown}: ${cl:-unknown} (not signalled)" >&2
done
[ -n "$list" ] || echo "soak-umount: no holder listed (fuser found none, or did not answer within 5 s)" >&2
end=$(( $(date +%s) + 5 ))
now=$(current); rc=$?
if [ $rc = 0 ] && [ "$now" = "$want" ]; then
  if timeout -k 1 5 umount -l -- "$cmnt" 2> /dev/null; then
    say "still busy after ${bound} s: lazy unmount of $cmnt done (still $want)"
  else
    say "still busy after ${bound} s: the lazy unmount of $cmnt failed or did not answer within 5 s"
  fi
else
  say "still busy after ${bound} s, and the mount at $cmnt is not known to be $want any more ('${now}', findmnt exit $rc): no lazy unmount"
fi
exit 1

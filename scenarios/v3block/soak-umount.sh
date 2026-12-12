#!/bin/bash
# soak-umount.sh WORK TOKEN MNT RECORD [BOUND_SECONDS]: unmount the soak
# session's filesystem at MNT, bounded, so the teardown after it can go on.
# It signals nothing: the session step ends its own guest commands (each
# born in a cgroup v2 leaf of its own, ended by that leaf's cgroup.kill)
# before it returns, and v3_cgroup_end stops the run on any leaf left or
# a holder outside the run's leaves; a process found holding the
# mount here is listed for the record, never signalled (a listed process
# is not proven the run's, fuser -m lists the users of the whole
# filesystem, and a pid can be reused).
#
# Only for the run that acquired WORK (TOKEN is WORK's owner token, as
# m0-own.sh checks it). MNT must lie inside WORK after every symlink is
# resolved (realpath), and hold no ".." component. RECORD is the run's own
# mount record, written right after the session's mount: "SOURCE MAJ:MIN"
# as findmnt read them at MNT. The mount at MNT is read from the kernel's
# mount table (MOUNTINFO, default /proc/self/mountinfo), read in full and
# parsed here: the last line whose mount point is MNT is the mount there,
# its source and major:minor. Before every try it is read again and must
# be that device, source AND major:minor: another (a replacement mount) is
# refused, nothing unmounted. "Not mounted" only from a table read in full
# and well formed that holds no line for MNT. Every line must hold every
# mandatory field, well formed: the mount id and the parent id numbers,
# major:minor two numbers, the root and the mount point paths (a namespace
# file's root, fstype nsfs, is its name "net:[N]"), the mount
# options, the "-" separator, then exactly the fstype, the source and the
# super options. A table that cannot be read, an empty one, or one with a
# truncated or malformed line is unknown, each said apart: refused,
# nothing unmounted.
#
# Each second until BOUND_SECONDS (default 30): umount, each call bounded by
# timeout(1) at the budget left. Still busy at the bound: the holders
# (fuser -m, bounded the same way) are listed with pid, start time and
# command line, and, only while the mount is still the recorded device, a
# lazy unmount (umount -l, bounded) lets the teardown go on; exit 1 either
# way.
#
# Check-only (soak-umount.sh --check WORK TOKEN MNT RECORD; the explicit
# argument only, never an inherited variable: the teardown's run, without
# it, always unmounts; run by the soak right after the record is
# written): every identity check above and the compare of the record
# against the mount table, then exit; nothing unmounted, nothing listed.
# The recorded device at MNT: exit 0. Anything else fails (exit 2): another
# device, no mount at MNT, no record, a WORK this run did not acquire. So a
# teardown that would refuse at the run's end fails at its start.
set -u
check=0
if [ "${1:-}" = --check ]; then check=1; shift; fi
PROC=${PROC:-/proc}
MOUNTINFO=${MOUNTINFO:-/proc/self/mountinfo}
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
if ! owned "$work" "$tok"; then
  [ "$check" = 1 ] && die "check: this run acquired no WORK ($work): its teardown would unmount nothing"
  say "this run acquired no WORK ($work): nothing touched"; exit 0
fi
case "/$mnt/" in */../*) die "$mnt holds a '..' component: refused" ;; esac
cwork=$(realpath -e -- "$work" 2> /dev/null) || die "WORK $work cannot be resolved"
cmnt=$(realpath -e -- "$mnt" 2> /dev/null) || die "$mnt cannot be resolved"
case "$cmnt" in "$cwork"/*) ;; *) die "$mnt resolves to $cmnt, outside WORK ($cwork): refused" ;; esac
case "$cmnt" in *$'\n'*|*$'\t'*) die "$mnt holds a newline or a tab: refused" ;; esac
# The record's first line, its fields joined by one blank: findmnt pads its
# columns (a short MAJ:MIN gets trailing blanks) and may separate them by a
# tab; the device is compared, never the padding.
want=$(head -n1 -- "$rec" 2> /dev/null | awk '{$1 = $1; print}') || true
case "$want" in /*' '[0-9]*:[0-9]*) ;; *) die "no mount record of the session in $rec ('$want'): the mount's identity is unknown, nothing touched" ;; esac

end=$(( $(date +%s) + bound ))
left() { local l=$(( end - $(date +%s) )); [ "$l" -lt 2 ] && l=2; echo "$l"; }
# esc PATH: the path as the mount table writes it (space and backslash
# as octal escapes; a path with a newline or a tab is refused above). Passed
# to awk through its environment (ENVIRON), which keeps the backslashes.
esc() { local p=$1 b='\'; p=${p//"$b"/"${b}134"}; p=${p//' '/"${b}040"}; printf '%s' "$p"; }
# current: the mount at the canonical mount point, "SOURCE MAJ:MIN" (exit
# 0); exit 1 when the table, read in full and well formed, holds no line
# for it. Unknown, never "not mounted": exit 2 when the table cannot be
# read (within the budget left, at least 2 s), 3 when it is empty, 4 when
# a line is truncated or malformed (the line and why on the output).
current() {
  local t out rc
  t=$(timeout -k 1 "$(left)" cat -- "$MOUNTINFO" 2> /dev/null) || return 2
  [ -n "$t" ] || return 3
  out=$(printf '%s\n' "$t" | M=$(esc "$cmnt") awk '
    function bad(why) { printf "line %d %s", NR, why; err = 1; exit }
    { n = 0; for (i = 1; i <= NF; i++) if ($i == "-") { n = i; break }
      if (n == 0) bad("has no separator")
      if (n < 7) bad("misses a mandatory field before the separator")
      if (NF != n + 3) bad("does not hold exactly the fstype, the source and the super options after the separator")
      if ($1 !~ /^[0-9]+$/ || $2 !~ /^[0-9]+$/) bad("has a mount id or a parent id that is not a number")
      if ($3 !~ /^[0-9]+:[0-9]+$/) bad("has a major:minor that is not two numbers")
      if (($4 !~ /^\// && !($(n + 1) == "nsfs" && $4 ~ /^[a-z_]+:\[[0-9]+\]$/)) || $5 !~ /^\//) bad("has a root or a mount point that is not a path")
      if ($5 == ENVIRON["M"]) found = $(n + 2) " " $3 }
    END { if (err) exit 3; if (found == "") exit 1; print found }'); rc=$?
  case $rc in
    0) echo "$out" ;;
    1) return 1 ;;
    3) echo "$out"; return 4 ;;
    *) return 2 ;;
  esac
}

now=$(current); rc=$?
case $rc in
  1) [ "$check" = 1 ] && die "check: $cmnt not mounted: the session's mount is not there"
     say "$cmnt not mounted: nothing to do"; exit 0 ;;
  2) die "the mount table ($MOUNTINFO) cannot be read: the mount at $cmnt unknown, nothing touched" ;;
  3) die "the mount table ($MOUNTINFO) is empty: the mount at $cmnt unknown, nothing touched" ;;
  4) die "the mount table ($MOUNTINFO) is malformed ($now): the mount at $cmnt unknown, nothing touched" ;;
esac
[ "$now" = "$want" ] || die "$cmnt holds $now, not the session's $want (its record): not the session's mount, nothing touched"
if [ "$check" = 1 ]; then say "check: $cmnt holds the session's $want (its record): the teardown's unmount will match"; exit 0; fi
while :; do
  if timeout -k 1 "$(left)" umount -- "$cmnt" 2> /dev/null; then say "unmounted $cmnt ($want)"; exit 0; fi
  [ "$(date +%s)" -ge "$end" ] && break
  sleep 1
  now=$(current); rc=$?
  case $rc in
    1) say "$cmnt is no longer mounted"; exit 0 ;;
    2|3|4) say "the mount table cannot be read in full and well formed any more (${now:-read $rc}): the mount at $cmnt unknown, no more tries, no lazy unmount"; exit 1 ;;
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
  say "still busy after ${bound} s, and the mount at $cmnt is not known to be $want any more ('${now}', read $rc): no lazy unmount"
fi
exit 1

#!/bin/bash
# soak-umount.sh WORK TOKEN MNT [BOUND_SECONDS]: unmount the soak session's
# filesystem at MNT, bounded, so the teardown after it can go on.
#
# Only a run that acquired WORK (TOKEN is WORK's owner token, as m0-own.sh
# checks it) and only a mount inside WORK. Not mounted: nothing to do. Each
# try (one a second, until BOUND_SECONDS, default 30): umount; if busy, the
# processes holding the mount (fuser -m, else every /proc/PID whose cwd,
# root or an open fd lies under MNT) are named by identity (pid and the
# start time from /proc/PID/stat, never a pid alone), each sent SIGTERM
# once, by that pid, only while that identity still runs. At the bound,
# SIGKILL to the same identities still running, one last umount; still
# busy: a lazy unmount (umount -l) so the teardown can go on, the holders
# printed, exit 1. Nothing is ever signalled by name or pattern.
# PROC (default /proc) exists for the controls.
set -u
PROC=${PROC:-/proc}
work=${1:-} tok=${2:-} mnt=${3:-} bound=${4:-30}

say() { echo "soak-umount: $*"; }
die() { echo "soak-umount: $*" >&2; exit 2; }

owned() { # WORK TOKEN (as m0-own.sh)
  case "$2" in ''|*[!0-9a-f]*) return 1 ;; esac
  [ "${#2}" = 32 ] || return 1
  [ "$(cat "$1/.owner" 2>/dev/null)" = "$2" ]
}

start_of() { # PID -> field 22 of its stat
  local s
  s=$(cat "$PROC/$1/stat" 2>/dev/null) || return 1
  s=${s##*) }
  set -- $s
  echo "${20}"
}

running() { # PID START: that identity still runs
  [ "$(start_of "$1" 2>/dev/null)" = "$2" ]
}

# holders: the pids holding MNT, one per line.
holders() {
  if command -v fuser > /dev/null 2>&1; then
    fuser -m "$mnt" 2> /dev/null | tr -cs '0-9' '\n' | grep -x '[0-9][0-9]*'
    return 0
  fi
  local d p l
  for d in "$PROC"/[0-9]*; do
    p=${d##*/}
    for l in "$d/cwd" "$d/root" "$d"/fd/*; do
      case "$(readlink "$l" 2> /dev/null)" in "$mnt"|"$mnt"/*) echo "$p"; break ;; esac
    done
  done
}

[ -n "$work" ] && [ -n "$mnt" ] || die "usage: soak-umount.sh WORK TOKEN MNT [BOUND_SECONDS]"
case "$bound" in ''|*[!0-9]*) die "BOUND_SECONDS $bound is not a whole number" ;; esac
if ! owned "$work" "$tok"; then say "this run acquired no WORK ($work): nothing touched"; exit 0; fi
case "$mnt" in "$work"/*) ;; *) die "$mnt is not inside WORK ($work)" ;; esac
if ! mountpoint -q "$mnt"; then say "$mnt not mounted: nothing to do"; exit 0; fi

declare -A seen # "pid start" -> 1: the identities found and sent TERM
end=$(( $(date +%s) + bound ))
while :; do
  if umount "$mnt" 2> /dev/null; then say "unmounted $mnt"; exit 0; fi
  for p in $(holders); do
    st=$(start_of "$p") || continue
    [ -n "${seen["$p $st"]:-}" ] && continue
    seen["$p $st"]=1
    comm=$(cat "$PROC/$p/comm" 2> /dev/null)
    say "holder pid $p start $st ($comm): TERM"
    running "$p" "$st" && kill -TERM "$p" 2> /dev/null
  done
  [ "$(date +%s)" -ge "$end" ] && break
  sleep 1
done
for id in "${!seen[@]}"; do
  set -- $id
  if running "$1" "$2"; then say "holder pid $1 start $2 still running at the bound: KILL"; kill -KILL "$1" 2> /dev/null; fi
done
sleep 1
if umount "$mnt" 2> /dev/null; then say "unmounted $mnt after KILL"; exit 0; fi
left=""
for p in $(holders); do left="$left pid $p start $(start_of "$p" 2> /dev/null) ($(cat "$PROC/$p/comm" 2> /dev/null));"; done
for id in "${!seen[@]}"; do set -- $id; left="$left found earlier: holder pid $1 start $2;"; done
umount -l "$mnt" 2> /dev/null && say "still busy after ${bound} s and KILL: lazy unmount of $mnt done" \
  || say "still busy after ${bound} s and KILL: the lazy unmount of $mnt failed too"
echo "soak-umount: remaining holders:${left:- none found}" >&2
exit 1

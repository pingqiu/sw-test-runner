#!/bin/bash
# wsl-gotest.sh [go test arguments]: go test, guarded on a WSL kernel.
#
# WSL is for light work. On a WSL kernel (WSL_OSRELEASE, default
# /proc/sys/kernel/osrelease, contains "microsoft") the run's expected
# duration is read from the checked-in table of measured package durations
# (GOTEST_DURATIONS, default scripts/gotest-durations.tsv beside this
# script: package, -run scope, seconds, source): a package without -run
# takes its full time (scope "-"), one with a -run filter its targeted time
# (scope "*"), and -run "." or ".*" counts as the whole package; the
# packages of one run add up. A package the table does not know (and a
# pattern such as ./...) is heavy: fail closed. A run expected over 300 s
# is refused, exit 2, naming the estimate and its source, unless a booking
# marker exists (WSL_BOOKING_MARKER, default /run/standing/wsl-booking)
# whose lines name this seat (seat=, equal to WSL_SEAT) and an end not yet
# passed (until=: Unix seconds, or a UTC time date(1) reads); an expired,
# malformed or other seat's marker refuses too.
#
# Off WSL, or within the bound, the arguments go to go test unchanged
# (GOTEST_GO, default go).
set -u
here=$(cd "$(dirname "$0")" && pwd)
osrelease=${WSL_OSRELEASE:-/proc/sys/kernel/osrelease}
table=${GOTEST_DURATIONS:-$here/gotest-durations.tsv}
marker=${WSL_BOOKING_MARKER:-/run/standing/wsl-booking}
go=${GOTEST_GO:-go}
limit=300

run_go() { exec "$go" test "$@"; }

case "$(cat "$osrelease" 2> /dev/null)" in
  *[Mm]icrosoft*) ;;
  *) run_go "$@" ;;
esac

refuse() { echo "wsl-gotest: $*" >&2; exit 2; }

# The packages and the -run scope of the arguments. Flags that take a
# value as the next argument are skipped with it.
pkgs=() scope=""
args=("$@")
i=0
while [ $i -lt ${#args[@]} ]; do
  a=${args[$i]}
  case "$a" in
    -run=*|--run=*) scope=${a#*=} ;;
    -run|--run) i=$((i + 1)); scope=${args[$i]:-} ;;
    -count|-timeout|-tags|-p|-parallel|-bench|-benchtime|-cpu|-coverprofile|-covermode|-coverpkg|-o|-exec|-skip|-list|-shuffle|-outputdir|-blockprofile|-cpuprofile|-memprofile|-mutexprofile|-trace|-vet|-ldflags|-gcflags|-asmflags|-mod|-modfile|-overlay|-pkgdir|-toolexec|-fuzz|-fuzztime)
      case "$a" in *=*) ;; *) i=$((i + 1)) ;; esac ;;
    -*) ;;
    *) pkgs+=("$a") ;;
  esac
  i=$((i + 1))
done
[ ${#pkgs[@]} -gt 0 ] || pkgs=(".")
case "$scope" in ''|.|'.*') key="-" ;; *) key="*" ;; esac

# lookup PACKAGE KEY -> "seconds<TAB>source", or nothing
lookup() {
  awk -F'\t' -v p="$1" -v k="$2" 'NR > 1 && $0 !~ /^#/ && $1 == p && $2 == k { print $3 "\t" $4; exit }' "$table" 2> /dev/null
}

total=0 why=""
for p in "${pkgs[@]}"; do
  n=${p%/}
  [ -n "$n" ] || n=.
  case "$n" in .|./*|..*) ;; *) n="./$n" ;; esac
  [ "$n" = "./." ] && n=.
  row=$(lookup "$n" "$key")
  [ -n "$row" ] || [ "$key" = "-" ] || row=$(lookup "$n" "-") # no targeted row: the full time
  if [ -z "$row" ]; then
    refuse "package $n is not in $table: treated as heavy (fail closed); measure it, or run it where heavy runs belong"
  fi
  secs=${row%%$'\t'*} src=${row#*$'\t'}
  case "$secs" in ''|*[!0-9]*) refuse "the table's row for $n ($key) has no whole seconds: $row" ;; esac
  total=$((total + secs))
  why="$why $n ($key) ${secs} s, $src;"
done
if [ "$total" -le "$limit" ]; then run_go "$@"; fi

# Over the bound: a booking marker of this seat, not yet ended.
booked() {
  [ -r "$marker" ] || { echo "no booking marker $marker"; return 1; }
  local seat until now
  seat=$(sed -n 's/^seat=//p' "$marker" | head -1)
  until=$(sed -n 's/^until=//p' "$marker" | head -1)
  [ -n "${WSL_SEAT:-}" ] || { echo "WSL_SEAT is not set: the marker cannot be matched to this seat"; return 1; }
  [ -n "$seat" ] && [ "$seat" = "$WSL_SEAT" ] || { echo "the marker $marker names seat '${seat}', not '$WSL_SEAT'"; return 1; }
  case "$until" in
    '') echo "the marker $marker names no end (until=)"; return 1 ;;
    *[!0-9]*) until=$(date -u -d "$until" +%s 2> /dev/null) || { echo "the marker's end is not a time"; return 1; } ;;
  esac
  now=$(date -u +%s)
  [ "$until" -gt "$now" ] || { echo "the marker $marker ended (until $until, now $now)"; return 1; }
}
if b=$(booked); then
  echo "wsl-gotest: expected ${total} s (over ${limit} s) under the booking in $marker:$why" >&2
  run_go "$@"
fi
refuse "expected ${total} s, over the ${limit} s WSL bound, and $b:$why"

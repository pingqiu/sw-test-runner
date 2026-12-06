#!/bin/bash
# wsl-gotest.sh [go test arguments]: go test, guarded on a WSL kernel.
#
# WSL is for light work. The kernel is read from WSL_OSRELEASE (default
# /proc/sys/kernel/osrelease): a release that contains "microsoft" is WSL,
# any other release read is not and the arguments go to go test unchanged;
# a release that cannot be read is not known to be off WSL, and the guard
# applies (fail closed).
#
# The run's expected duration comes from the checked-in table of measured
# durations (GOTEST_DURATIONS, default scripts/gotest-durations.tsv beside
# this script: package, -run scope, seconds, source). Conservative:
#   - no -run, or a -run pattern the table has no row for, takes the
#     package's whole time (scope "-"): a pattern may select every test;
#     only a pattern with its own measured row (that exact scope) is light;
#   - -count=N multiplies it (a count that is not a whole number, or longer
#     than 6 digits, is unknown);
#   - any effective GOFLAGS (the environment's or go env's) is unknown, and
#     so is an unreadable go env;
#   - the packages of one run add up;
#   - unknown, so heavy: a package the table does not know, a pattern such
#     as ./..., and any flag this guard does not model (-bench, -fuzz,
#     -race, -cpu, coverage, -p, -args and the rest: only -run, -count, -v,
#     -json, -failfast, -short, -timeout and -skip are modelled).
# A run expected over 300 s, or unknown, goes ahead only under a booking:
# the marker WSL_BOOKING_MARKER (default /run/standing/wsl-booking) holds
# exactly one seat= line, equal to WSL_SEAT, and exactly one until= line, a
# fixed deadline not yet passed: Unix seconds, or a UTC time written
# YYYY-MM-DDTHH:MM:SSZ; any other line, a repeated key, or a relative or
# zoneless time is malformed. Otherwise it is refused, exit 2, naming the
# estimate and each package's source. Within the bound, or booked, the
# arguments go to go test unchanged (GOTEST_GO, default go).
set -u
here=$(cd "$(dirname "$0")" && pwd)
osrelease=${WSL_OSRELEASE:-/proc/sys/kernel/osrelease}
table=${GOTEST_DURATIONS:-$here/gotest-durations.tsv}
marker=${WSL_BOOKING_MARKER:-/run/standing/wsl-booking}
go=${GOTEST_GO:-go}
limit=300

run_go() { exec "$go" test "$@"; }
refuse() { echo "wsl-gotest: $*" >&2; exit 2; }

kernel_note=""
if release=$(cat "$osrelease" 2> /dev/null) && [ -n "$release" ]; then
  case "$release" in
    *[Mm]icrosoft*) ;;
    *) run_go "$@" ;;
  esac
else
  kernel_note=" (the kernel release $osrelease cannot be read: treated as WSL)"
fi

# The packages, the -run scope and the count; anything unmodelled makes
# the run unknown.
pkgs=() scope="" count=1 unknown=""
args=("$@")
i=0
while [ $i -lt ${#args[@]} ]; do
  a=${args[$i]}
  case "$a" in
    -run=*|--run=*) scope=${a#*=} ;;
    -run|--run) i=$((i + 1)); scope=${args[$i]:-} ;;
    -count=*|--count=*) count=${a#*=} ;;
    -count|--count) i=$((i + 1)); count=${args[$i]:-} ;;
    -timeout=*|--timeout=*|-skip=*|--skip=*) ;;
    -timeout|--timeout|-skip|--skip) i=$((i + 1)) ;;
    -v|--v|-v=true|-json|--json|-failfast|--failfast|-short|--short) ;;
    -*) unknown="$unknown the flag $a is not modelled;" ;;
    *) pkgs+=("$a") ;;
  esac
  i=$((i + 1))
done
[ ${#pkgs[@]} -gt 0 ] || pkgs=(".")
case "$count" in ''|*[!0-9]*|0) unknown="$unknown -count $count is not a whole number of runs;"; count=1 ;; esac
# A count is multiplied by a table's seconds: one longer than 6 digits is
# not modelled (and could overflow the shell's arithmetic into the light path).
if [ ${#count} -gt 6 ]; then unknown="$unknown -count $count is too large to model;"; count=1; fi

# The run's effective flags include GOFLAGS, from the environment and from
# go env's defaults: any non-empty value is not modelled, and an unreadable
# go env is unknown too (fail closed).
goflags=${GOFLAGS:-}
if goenv=$("$go" env GOFLAGS 2> /dev/null); then
  goflags="$goflags $goenv"
else
  unknown="$unknown go env GOFLAGS cannot be read;"
fi
goflags=$(printf '%s' "$goflags" | tr -s ' \t\r\n' ' ' | sed 's/^ //; s/ $//')
[ -z "$goflags" ] || unknown="$unknown GOFLAGS is set ($goflags): its flags are not modelled;"

# lookup PACKAGE SCOPE -> "seconds<TAB>source", or nothing
lookup() {
  awk -F'\t' -v p="$1" -v k="$2" 'NR > 1 && $0 !~ /^#/ && $1 == p && $2 == k { sub(/\r$/, "", $4); print $3 "\t" $4; exit }' "$table" 2> /dev/null
}

total=0 why=""
for p in "${pkgs[@]}"; do
  n=${p%/}
  [ -n "$n" ] || n=.
  case "$n" in .|./*|..*) ;; *) n="./$n" ;; esac
  [ "$n" = "./." ] && n=.
  row="" key="-"
  case "$scope" in ''|.|'.*') ;; *) row=$(lookup "$n" "$scope") && [ -n "$row" ] && key="$scope" ;; esac
  [ -n "$row" ] || row=$(lookup "$n" "-")
  if [ -z "$row" ]; then
    unknown="$unknown package $n is not in the duration table;"
    continue
  fi
  secs=${row%%$'\t'*} src=${row#*$'\t'}
  case "$secs" in ''|*[!0-9]*) unknown="$unknown the table's row for $n has no whole seconds;"; continue ;; esac
  [ ${#secs} -le 6 ] || { unknown="$unknown the table's row for $n is too large to model;"; continue; }
  total=$((total + secs * count))
  why="$why $n (scope $key) ${secs} s x ${count}, $src;"
done
if [ -z "$unknown" ] && [ "$total" -le "$limit" ]; then run_go "$@"; fi

if [ -n "$unknown" ]; then
  estimate="unknown, so heavy:$unknown"
else
  estimate="expected ${total} s, over the ${limit} s WSL bound:"
fi

# booked: the marker holds exactly one seat= (this seat) and one until= (a
# fixed deadline not yet passed), and nothing else.
booked() {
  [ -r "$marker" ] || { echo "no booking marker $marker"; return 1; }
  [ -n "${WSL_SEAT:-}" ] || { echo "WSL_SEAT is not set: the marker cannot be matched to this seat"; return 1; }
  local seats=0 untils=0 seat="" until="" line now
  while IFS= read -r line || [ -n "$line" ]; do
    line=${line%$'\r'}
    case "$line" in
      '') ;;
      seat=*) seats=$((seats + 1)); seat=${line#seat=} ;;
      until=*) untils=$((untils + 1)); until=${line#until=} ;;
      *) echo "the marker $marker holds a line that is neither seat= nor until=: malformed"; return 1 ;;
    esac
  done < "$marker"
  [ "$seats" = 1 ] && [ "$untils" = 1 ] || { echo "the marker $marker holds $seats seat= and $untils until= lines, not one each: malformed"; return 1; }
  [ "$seat" = "$WSL_SEAT" ] || { echo "the marker $marker names seat '$seat', not '$WSL_SEAT'"; return 1; }
  if [[ "$until" =~ ^[0-9]+$ ]]; then
    :
  elif [[ "$until" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]]; then
    until=$(date -u -d "${until%Z} UTC" +%s 2> /dev/null) || { echo "the marker's end $until is not a time"; return 1; }
  else
    echo "the marker's end '$until' is not a fixed deadline (Unix seconds, or YYYY-MM-DDTHH:MM:SSZ): malformed"
    return 1
  fi
  now=$(date -u +%s)
  [ "$until" -gt "$now" ] || { echo "the marker $marker ended (until $until, now $now)"; return 1; }
}
if b=$(booked); then
  echo "wsl-gotest: $estimate$why booked in $marker$kernel_note" >&2
  run_go "$@"
fi
refuse "$estimate$why and $b$kernel_note"

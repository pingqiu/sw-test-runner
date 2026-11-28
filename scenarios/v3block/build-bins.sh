#!/bin/bash
# build-bins.sh: one product build of a run, in its own directory.
#
#   build-bins.sh SRC RUNNER OUT [PREBUILT]
#
# Makes OUT (it must not exist) hold blockmaster, blockvolume, sw-block and
# v3ctl of the product checkout SRC at its HEAD, with OUT/product.sha (that
# commit) and OUT/SHA256SUMS (one line per binary). With PREBUILT set, the
# binaries are copied from there instead (a host that must not build), and
# only as one unit: PREBUILT/product.sha must name SRC's HEAD, and every
# binary must match its line in PREBUILT/SHA256SUMS (the check of m2-faults'
# build phase, run here per directory against that directory's own
# checkout). A run with two builds (an upgrade: OUT bin/old from the old
# checkout, bin/new from the new one) calls this once for each.
set -eu
SRC=${1:?product checkout}; RUNNER=${2:?runner checkout}; OUT=${3:?out dir}; PREBUILT=${4:-}
BINS="blockmaster blockvolume sw-block v3ctl"
[ -f "$SRC/go.mod" ] || { echo "not a product checkout: $SRC" >&2; exit 2; }
V3CTL="$RUNNER/packs/v3block/v3ctl/main.go"
[ -f "$V3CTL" ] || { echo "not a runner checkout: $RUNNER" >&2; exit 2; }
[ -e "$OUT" ] && { echo "refused: $OUT exists" >&2; exit 2; }
head=$(git -C "$SRC" rev-parse HEAD) || { echo "no HEAD in $SRC" >&2; exit 2; }
if [ -n "$PREBUILT" ]; then
  [ -f "$PREBUILT/product.sha" ] || { echo "prebuilt $PREBUILT has no product.sha" >&2; exit 2; }
  built=$(cat "$PREBUILT/product.sha")
  [ "$built" = "$head" ] || { echo "prebuilt $PREBUILT was built from $built, its checkout $SRC is at $head" >&2; exit 2; }
  [ -f "$PREBUILT/SHA256SUMS" ] || { echo "prebuilt $PREBUILT has no SHA256SUMS" >&2; exit 2; }
  for b in $BINS; do
    [ -x "$PREBUILT/$b" ] || { echo "prebuilt $PREBUILT lacks an executable $b" >&2; exit 2; }
    want=$(awk -v n="$b" '$2 == n || $2 == "*" n { print $1 }' "$PREBUILT/SHA256SUMS")
    [ -n "$want" ] || { echo "prebuilt $PREBUILT SHA256SUMS has no line for $b" >&2; exit 2; }
    got=$(sha256sum < "$PREBUILT/$b" | cut -c1-64)
    [ "$got" = "$want" ] || { echo "prebuilt $PREBUILT $b is $got, its SHA256SUMS says $want" >&2; exit 2; }
  done
  mkdir -p "$OUT"
  for b in $BINS; do cp "$PREBUILT/$b" "$OUT/$b"; done
  echo "binaries $OUT: prebuilt from $PREBUILT"
else
  mkdir -p "$OUT"
  for b in blockmaster blockvolume sw-block; do (cd "$SRC" && go build -o "$OUT/$b" ./cmd/$b); done
  d="$SRC/.runner-v3ctl-$$"; mkdir "$d"; tail -n +2 "$V3CTL" > "$d/main.go"
  (cd "$SRC" && go build -o "$OUT/v3ctl" "./$(basename "$d")"); rm -r "$d"
  echo "binaries $OUT: built on this host"
fi
echo "$head" > "$OUT/product.sha"
(cd "$OUT" && for b in $BINS; do printf '%s  %s\n' "$(sha256sum < "$b" | cut -c1-64)" "$b"; done > SHA256SUMS)
cat "$OUT/product.sha" "$OUT/SHA256SUMS"

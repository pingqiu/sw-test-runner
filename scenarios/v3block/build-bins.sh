#!/bin/bash
# build-bins.sh: one product build of a run, in its own directory.
#
#   build-bins.sh SRC RUNNER OUT [PREBUILT] [TAGS]
#
# Makes OUT (it must not exist) hold blockmaster, blockvolume, sw-block and
# v3ctl of the product checkout SRC at its HEAD, with OUT/product.sha (that
# commit) and OUT/SHA256SUMS (one line per binary). With TAGS set (go build
# tags, such as a lab-only tag that lifts a product limit), the product
# binaries are built with -tags TAGS and OUT/build.tags names them; a
# prebuilt directory must carry the same build.tags (one without it was
# built with none). With PREBUILT set, the
# binaries are copied from there instead (a host that must not build), and
# only as one unit: PREBUILT/product.sha must name SRC's HEAD, and every
# binary must match its line in PREBUILT/SHA256SUMS (the check of m2-faults'
# build phase, run here per directory against that directory's own
# checkout). A run with two builds (an upgrade: OUT bin/old from the old
# checkout, bin/new from the new one) calls this once for each.
set -eu
SRC=${1:?product checkout}; RUNNER=${2:?runner checkout}; OUT=${3:?out dir}; PREBUILT=${4:-}; TAGS=${5:-}
case "$TAGS" in *[!A-Za-z0-9_,.-]*) echo "build tags $TAGS: letters, digits, _ . - and commas only" >&2; exit 2 ;; esac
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
  pretags=""; [ ! -f "$PREBUILT/build.tags" ] || pretags=$(cat "$PREBUILT/build.tags")
  [ "$pretags" = "$TAGS" ] || { echo "prebuilt $PREBUILT was built with tags '$pretags', this run asks for '$TAGS'" >&2; exit 2; }
  declare -A WANT
  for b in $BINS; do
    [ -x "$PREBUILT/$b" ] || { echo "prebuilt $PREBUILT lacks an executable $b" >&2; exit 2; }
    want=$(awk -v n="$b" '$2 == n || $2 == "*" n { print $1 }' "$PREBUILT/SHA256SUMS")
    [ -n "$want" ] || { echo "prebuilt $PREBUILT SHA256SUMS has no line for $b" >&2; exit 2; }
    got=$(sha256sum < "$PREBUILT/$b" | cut -c1-64)
    [ "$got" = "$want" ] || { echo "prebuilt $PREBUILT $b is $got, its SHA256SUMS says $want" >&2; exit 2; }
    WANT[$b]=$want
  done
  # BUILD_BINS_TEST_BETWEEN (a shell command, given PREBUILT as $1) runs
  # here, between the check of the source and the copy: a test control
  # replaces a source binary.
  [ -z "${BUILD_BINS_TEST_BETWEEN:-}" ] || bash -c "$BUILD_BINS_TEST_BETWEEN" _ "$PREBUILT"
  mkdir -p "$OUT"
  for b in $BINS; do cp "$PREBUILT/$b" "$OUT/$b"; done
  # The COPIED bytes are what the run starts: each checked against the
  # original manifest's line before anything is published (no product.sha,
  # no SHA256SUMS written on a mismatch).
  for b in $BINS; do
    got=$(sha256sum < "$OUT/$b" | cut -c1-64)
    [ "$got" = "${WANT[$b]}" ] || { echo "the copy of $b in $OUT is $got, the checked $PREBUILT/SHA256SUMS says ${WANT[$b]}: nothing published" >&2; exit 2; }
  done
  echo "binaries $OUT: prebuilt from $PREBUILT"
else
  mkdir -p "$OUT"
  for b in blockmaster blockvolume sw-block; do (cd "$SRC" && go build ${TAGS:+-tags "$TAGS"} -o "$OUT/$b" ./cmd/$b); done
  d="$SRC/.runner-v3ctl-$$"; mkdir "$d"; tail -n +2 "$V3CTL" > "$d/main.go"
  (cd "$SRC" && go build -o "$OUT/v3ctl" "./$(basename "$d")"); rm -r "$d"
  echo "binaries $OUT: built on this host"
fi
echo "$head" > "$OUT/product.sha"
[ -z "$TAGS" ] || echo "$TAGS" > "$OUT/build.tags"
(cd "$OUT" && for b in $BINS; do printf '%s  %s\n' "$(sha256sum < "$b" | cut -c1-64)" "$b"; done > SHA256SUMS)
cat "$OUT/product.sha" "$OUT/SHA256SUMS"

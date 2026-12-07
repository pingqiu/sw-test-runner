#!/bin/bash
# build-filerproxy.sh: the filer fault proxy (packs/v3block/filerproxy) of a
# run, built inside the product checkout under test like v3ctl, and checked
# by its own selftest before anything is published.
#
#   build-filerproxy.sh SRC RUNNER OUT
#
# OUT (a file, it must not exist; its directory must) is the proxy binary;
# OUT.sha256 is its checksum. The selftest drives both modes (hold,
# strip_condition) against an in-process fake filer; a failing build or
# selftest publishes nothing.
set -eu
SRC=${1:?product checkout}; RUNNER=${2:?runner checkout}; OUT=${3:?out file}
[ -f "$SRC/go.mod" ] || { echo "not a product checkout: $SRC" >&2; exit 2; }
FP="$RUNNER/packs/v3block/filerproxy/main.go"
[ -f "$FP" ] || { echo "not a runner checkout: $RUNNER" >&2; exit 2; }
[ -e "$OUT" ] && { echo "refused: $OUT exists" >&2; exit 2; }
# The build runs in SRC and the selftest here: OUT is made absolute first.
outdir=$(cd "$(dirname "$OUT")" && pwd) || { echo "no directory for $OUT" >&2; exit 2; }
OUT="$outdir/$(basename "$OUT")"
tmp="$OUT.building"
d=""
# Only what this script made is removed: its own build directory and, unless
# published, its own binary.
cleanup() {
	[ -n "$d" ] && rm -r -- "$d"
	rm -f -- "$tmp"
}
trap cleanup EXIT
d=$(mktemp -d "$SRC/.runner-filerproxy-XXXXXX")
tail -n +2 "$FP" > "$d/main.go"
(cd "$SRC" && go build -o "$tmp" "./$(basename "$d")") || { echo "filerproxy build failed: nothing published" >&2; exit 3; }
"$tmp" selftest || { echo "filerproxy selftest failed: nothing published" >&2; exit 3; }
mv "$tmp" "$OUT"
sha256sum < "$OUT" | cut -c1-64 > "$OUT.sha256"
echo "filerproxy $OUT: built and selftested"

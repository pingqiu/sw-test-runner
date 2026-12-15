#!/usr/bin/env bash
# build-m1filer.sh: build (or test) cmd/m1-filer inside the product checkout
# under test, the way build-bins.sh builds v3ctl: the runner module never
# imports the product; the driver's product side (its files that begin with
# "//go:build ignore") is compiled with the product-free files of the same
# package, as one package inside SRC's module, with SRC's go.mod and go.sum.
#
#   build-m1filer.sh SRC RUNNER OUT build   OUT/m1-filer, OUT/m1-filer.product.sha
#   build-m1filer.sh SRC RUNNER OUT test    compile the product side's tests
#                                           (and helpers_test.go) to
#                                           OUT/m1-filer.test, run it from OUT
#
# Unlike v3ctl's copy into SRC, nothing is written into SRC: the sources are
# staged in OUT/m1-filer-src (the ignore line dropped) and placed in SRC's
# module by a go build overlay (-overlay), at the virtual directory
# SRC/.runner-m1filer. The binary records SRC's commit (git rev-parse HEAD,
# "+dirty" when its tree has changes) as main.productSHA, and in
# OUT/m1-filer.product.sha.
set -euo pipefail
SRC=${1:?SRC} RUNNER=${2:?RUNNER} OUT=${3:?OUT} MODE=${4:-build}
die() { echo "build-m1filer: $*" >&2; exit 2; }
[ -f "$SRC/go.mod" ] || die "not a product checkout: $SRC"
grep -q '^module github.com/seaweedfs/seaweed-block$' "$SRC/go.mod" || die "$SRC/go.mod is not the seaweed-block module"
case "$MODE" in build|test) ;; *) die "mode $MODE: build or test" ;; esac
# go.exe on Windows takes Windows paths in the overlay; elsewhere a no-op.
native() { if command -v cygpath >/dev/null 2>&1; then cygpath -m "$1"; else printf '%s\n' "$1"; fi; }

sha=$(git -C "$SRC" rev-parse HEAD) || die "cannot read $SRC's commit"
[ -z "$(git -C "$SRC" status --porcelain --untracked-files=no)" ] || sha="$sha+dirty"
mkdir -p "$OUT/m1-filer-src"
stage=$(cd "$OUT/m1-filer-src" && pwd)
pkg="$(native "$(cd "$SRC" && pwd)")/.runner-m1filer"
entries=""
for f in "$RUNNER"/cmd/m1-filer/*.go; do
  b=$(basename "$f")
  tagged=false
  [ "$(head -n 1 "$f")" = "//go:build ignore" ] && tagged=true
  case "$b" in
    *_test.go)
      # test mode: the product side's tests and the shared helpers only (the
      # runner's own tests import the runner module)
      [ "$MODE" = test ] || continue
      [ "$tagged" = true ] || [ "$b" = helpers_test.go ] || continue ;;
  esac
  if [ "$tagged" = true ]; then tail -n +2 "$f" > "$stage/$b"; else cp "$f" "$stage/$b"; fi
  entries="$entries${entries:+,}\"$pkg/$b\":\"$(native "$stage/$b")\""
done
printf '{"Replace":{%s}}\n' "$entries" > "$stage/overlay.json"
ov=$(native "$stage/overlay.json")
ld="-X main.productSHA=$sha"
exe=$(cd "$SRC" && go env GOEXE) # .exe on Windows, empty elsewhere
outn=$(native "$(cd "$OUT" && pwd)")
if [ "$MODE" = build ]; then
  (cd "$SRC" && go build -overlay "$ov" -ldflags "$ld" -o "$outn/m1-filer$exe" ./.runner-m1filer)
  echo "$sha" > "$OUT/m1-filer.product.sha"
  echo "m1-filer built from $SRC at $sha"
else
  # go test runs a package's test binary in its directory, which exists only
  # in the overlay: compile it, then run it from OUT.
  (cd "$SRC" && go test -c -vet=off -overlay "$ov" -ldflags "$ld" -o "$outn/m1-filer.test$exe" ./.runner-m1filer)
  (cd "$OUT" && "./m1-filer.test$exe" -test.count=1 -test.timeout=30m ${TESTFLAGS:-})
fi

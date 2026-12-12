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
#
# STORE_FORMAT (environment: v1.1, v1.0 or empty; SW_STORE_FORMAT, the
# runner's setting, fills it and must agree with it, except by-build: a run
# of two builds, each build with its own STORE_FORMAT, build-pair.sh) is the
# store format of this build, checked against what each daemon says it is
# built for (its -version revision markers) before anything is published:
#   - v1.1: blockmaster, blockvolume and sw-block each report the draft
#     format's marker LAB BUILD(swblock_v11_format) (product build tag
#     swblock_v11_format);
#   - v1.0: none of them reports it;
#   - empty: allowed only for a build that is not a lab build: neither lab
#     tag (swblock_lab_bigvol, swblock_v11_format) in TAGS, and no LAB BUILD
#     marker in any daemon's version line (a build tagged through GOFLAGS or
#     made elsewhere shows only there). So no lab run takes a store format
#     silently.
# Each daemon's -version line is kept in OUT/build.version, and the format
# in OUT/store.format.
# PINNED_PRODUCT_BUILD selects the shared clean builder for a build from
# source. Its compiler configuration is recorded in OUT/product.go-env.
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
  if [ -n "${PINNED_PRODUCT_BUILD:-}" ]; then
    [ -z "$TAGS" ] || { echo "the pinned product build does not accept build tags" >&2; exit 2; }
    dirty=$(git -C "$SRC" status --porcelain --untracked-files=all)
    [ -z "$dirty" ] || { echo "the pinned product checkout is dirty" >&2; exit 2; }
    export GOFLAGS= GOENV=off GOWORK=off
    bash "$PINNED_PRODUCT_BUILD" "$SRC" "$OUT" > "$OUT/product.go-env"
    [ "$(git -C "$SRC" rev-parse HEAD)" = "$head" ] || { echo "product HEAD changed during the build" >&2; exit 2; }
    dirty=$(git -C "$SRC" status --porcelain --untracked-files=all)
    [ -z "$dirty" ] || { echo "the product checkout changed during the build" >&2; exit 2; }
  else
    for b in blockmaster blockvolume sw-block; do (cd "$SRC" && go build ${TAGS:+-tags "$TAGS"} -o "$OUT/$b" ./cmd/$b); done
  fi
  d="$SRC/.runner-v3ctl-$$"; mkdir "$d"; tail -n +2 "$V3CTL" > "$d/main.go"
  (cd "$SRC" && go build -o "$OUT/v3ctl" "./$(basename "$d")"); rm -r "$d"
  echo "binaries $OUT: built on this host"
fi
FMT=${STORE_FORMAT:-}
# SW_STORE_FORMAT is the runner's own setting (the pack checks every daemon
# start against it): it fills an empty STORE_FORMAT, and must agree with a
# set one. by-build (the pack checks each launch against its own build's
# store.format) leaves STORE_FORMAT as this build's own.
if [ -n "${SW_STORE_FORMAT:-}" ] && [ "$SW_STORE_FORMAT" != by-build ]; then
  [ -z "$FMT" ] || [ "$FMT" = "$SW_STORE_FORMAT" ] || { echo "store format '$FMT' disagrees with the runner's SW_STORE_FORMAT '$SW_STORE_FORMAT': nothing published" >&2; exit 2; }
  FMT=$SW_STORE_FORMAT
fi
case "$FMT" in ''|v1.0|v1.1) ;; *) echo "store format '$FMT': v1.1, v1.0 or empty" >&2; exit 2 ;; esac
versions=""; lab=""
case ",$TAGS," in *,swblock_lab_bigvol,*|*,swblock_v11_format,*) lab=1 ;; esac
for b in blockmaster blockvolume sw-block; do
  v=$("$OUT/$b" -version 2>&1) || { echo "$b -version failed: $v: nothing published" >&2; exit 2; }
  v=$(printf '%s\n' "$v" | head -1)
  versions="$versions$b: $v
"
  case "$v" in *"LAB BUILD("*) lab=1 ;; esac
  case "$FMT:$v" in
    v1.1:*"LAB BUILD(swblock_v11_format)"*) ;;
    v1.1:*) echo "store format v1.1, but $b is not built for it (no LAB BUILD(swblock_v11_format) in '$v'; build with -tags ...,swblock_v11_format): nothing published" >&2; exit 2 ;;
    v1.0:*"LAB BUILD(swblock_v11_format)"*) echo "store format v1.0, but $b is built for the draft v1.1 format ('$v'): nothing published" >&2; exit 2 ;;
  esac
done
if [ -n "$lab" ] && [ -z "$FMT" ]; then
  echo "a lab build (a lab tag or a LAB BUILD marker) must say its store format: STORE_FORMAT=v1.1 (with the swblock_v11_format tag) or v1.0: nothing published" >&2; exit 2
fi
printf '%s' "$versions" > "$OUT/build.version"
[ -z "$FMT" ] || echo "$FMT" > "$OUT/store.format"
printf '%s' "$versions"
echo "store format: ${FMT:-none (not a lab build)}"
echo "$head" > "$OUT/product.sha"
[ -z "$TAGS" ] || echo "$TAGS" > "$OUT/build.tags"
(cd "$OUT" && for b in $BINS; do
  sum=$(sha256sum < "$b") || exit 2
  printf '%s  %s\n' "${sum%% *}" "$b"
done > SHA256SUMS)
cat "$OUT/product.sha" "$OUT/SHA256SUMS"

#!/bin/bash
# build-pair.sh: the two product builds of an upgrade run.
#
#   build-pair.sh RUNNER WORK OLD_SRC NEW_SRC [OLD_PREBUILT] [NEW_PREBUILT] [OLD_TAGS] [NEW_TAGS] [OLD_FORMAT NEW_FORMAT]
#
# WORK/bin/old from the old checkout, WORK/bin/new from the new one, each by
# build-bins.sh: built here, or prebuilt and checked against its OWN
# checkout's commit (a prebuilt new directory whose product.sha names the old
# commit is refused). The two commits must differ: an upgrade from a commit to
# itself proves nothing. OLD_TAGS and NEW_TAGS are each build's go build tags
# (build-bins.sh TAGS; empty: none), for an upgrade to a lab build.
# OLD_FORMAT and NEW_FORMAT, given together, are each build's store format
# (build-bins.sh STORE_FORMAT: v1.1, v1.0 or empty for a release build), so
# each build is checked against its own format: an upgrade from a release
# build to a v1.1 lab build gives "" and v1.1 (with the runner's
# SW_STORE_FORMAT=by-build, which checks every launch against the format of
# the build it belongs to). Without them both builds take STORE_FORMAT from
# the environment, as before.
set -eu
RUNNER=${1:?runner checkout}; WORK=${2:?work dir}; OLD=${3:?old product checkout}; NEW=${4:?new product checkout}
OLDPRE=${5:-}; NEWPRE=${6:-}; OLDTAGS=${7:-}; NEWTAGS=${8:-}
OLDFMT=${STORE_FORMAT:-}; NEWFMT=${STORE_FORMAT:-}
if [ $# -ge 9 ]; then
  [ $# -ge 10 ] || { echo "OLD_FORMAT given without NEW_FORMAT: give both (empty for a release build)" >&2; exit 2; }
  OLDFMT=$9; NEWFMT=${10}
fi
B="$RUNNER/scenarios/v3block/build-bins.sh"
mkdir -p "$WORK/bin"
STORE_FORMAT=$OLDFMT bash "$B" "$OLD" "$RUNNER" "$WORK/bin/old" "$OLDPRE" "$OLDTAGS"
STORE_FORMAT=$NEWFMT bash "$B" "$NEW" "$RUNNER" "$WORK/bin/new" "$NEWPRE" "$NEWTAGS"
o=$(cat "$WORK/bin/old/product.sha"); n=$(cat "$WORK/bin/new/product.sha")
[ "$o" != "$n" ] || { echo "refused: old and new are the same commit $o" >&2; exit 2; }
echo "upgrade: old $o -> new $n"

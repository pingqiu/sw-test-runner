#!/bin/bash
# build-pair.sh: the two product builds of an upgrade run.
#
#   build-pair.sh RUNNER WORK OLD_SRC NEW_SRC [OLD_PREBUILT] [NEW_PREBUILT] [OLD_TAGS] [NEW_TAGS]
#
# WORK/bin/old from the old checkout, WORK/bin/new from the new one, each by
# build-bins.sh: built here, or prebuilt and checked against its OWN
# checkout's commit (a prebuilt new directory whose product.sha names the old
# commit is refused). The two commits must differ: an upgrade from a commit to
# itself proves nothing. OLD_TAGS and NEW_TAGS are each build's go build tags
# (build-bins.sh TAGS; empty: none), for an upgrade to a lab build.
set -eu
RUNNER=${1:?runner checkout}; WORK=${2:?work dir}; OLD=${3:?old product checkout}; NEW=${4:?new product checkout}
OLDPRE=${5:-}; NEWPRE=${6:-}; OLDTAGS=${7:-}; NEWTAGS=${8:-}
B="$RUNNER/scenarios/v3block/build-bins.sh"
mkdir -p "$WORK/bin"
bash "$B" "$OLD" "$RUNNER" "$WORK/bin/old" "$OLDPRE" "$OLDTAGS"
bash "$B" "$NEW" "$RUNNER" "$WORK/bin/new" "$NEWPRE" "$NEWTAGS"
o=$(cat "$WORK/bin/old/product.sha"); n=$(cat "$WORK/bin/new/product.sha")
[ "$o" != "$n" ] || { echo "refused: old and new are the same commit $o" >&2; exit 2; }
echo "upgrade: old $o -> new $n"

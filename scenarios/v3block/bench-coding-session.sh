#!/bin/bash
# bench-coding-session.sh: the steps of benchmark 1's scripted coding session.
#
#   bench-coding-session.sh STEP
#
# v3_op_session (packs/v3block/session.go) runs one step per call, from the
# mounted filesystem of the volume under test, as root, under its own bound,
# with this environment:
#   MOUNT      the mount directory (the current directory)
#   WORKSPACE  the workspace, relative to MOUNT (the clone's directory)
#   ROUND      0 in the setup steps, 1..rounds in the round steps
#   STEP       the step's name (STEP is also the first argument)
# and the scenario's env.NAME params:
#   MIRROR     a LOCAL bare git mirror of the repository (no network)
#   COMMIT     the commit the clone is pinned at
#   NPM_CACHE  a LOCAL npm cache holding every package the lockfile names
#   EDIT_FILE  the file each round edits, relative to the workspace
# The step's exit status is its answer (0 ok, any other refused); nothing
# reads its output to decide. Its output goes to the step's log.
#
# Steps:
#   clone    git clone of MIRROR (through git's transport, not hard links) at COMMIT
#   npm-ci   npm ci from NPM_CACHE only (--offline: a package not cached fails the step)
#   edit     append one line naming the round to EDIT_FILE (the same bytes in every run)
#   build    npm run build (a package with no build script: nothing to do, exit 0)
#   test     npm test
#   commit   git commit of the round's edit
set -eu
step=${1:?step}
: "${MOUNT:?}" "${WORKSPACE:?}" "${ROUND:?}"
ws="$MOUNT/$WORKSPACE"
case "$step" in
  clone)
    : "${MIRROR:?}" "${COMMIT:?}"
    [ ! -e "$ws" ] || { echo "workspace $ws exists" >&2; exit 2; }
    git clone --no-local --no-checkout "$MIRROR" "$ws"
    git -C "$ws" checkout --detach "$COMMIT"
    ;;
  npm-ci)
    : "${NPM_CACHE:?}"
    cd "$ws"
    npm ci --offline --cache "$NPM_CACHE" --no-audit --no-fund
    ;;
  edit)
    : "${EDIT_FILE:?}"
    [ -f "$ws/$EDIT_FILE" ] || { echo "no file $EDIT_FILE in the workspace" >&2; exit 2; }
    printf '// bench round %s\n' "$ROUND" >> "$ws/$EDIT_FILE"
    ;;
  build)
    cd "$ws"
    npm run --if-present build
    ;;
  test)
    cd "$ws"
    npm test
    ;;
  commit)
    git -C "$ws" -c user.name=bench -c user.email=bench@localhost commit -q -a -m "bench round $ROUND"
    ;;
  *)
    echo "unknown step $step" >&2; exit 2
    ;;
esac

#!/bin/bash
# bench-coding-session.sh: the steps of benchmark 1's scripted coding session.
#
#   bench-coding-session.sh STEP
#
# v3_op_session (packs/v3block/session.go) runs one step per call, from the
# mounted filesystem of the volume under test, as root, under its own bound,
# in a network namespace of its own (unshare --net: no interface but the
# loopback this script raises, no route; the volume's NVMe/TCP connection is
# the kernel's, in the host's namespace), with this environment:
#   MOUNT      the mount directory (the current directory)
#   WORKSPACE  the workspace, relative to MOUNT (the clone's directory)
#   ROUND      0 in the setup steps, 1..rounds in the round steps
#   STEP       the step's name (STEP is also the first argument)
#   COMMIT     the full commit id the clone is pinned at (the step's commit param)
#   NPM_CACHE  a LOCAL npm cache holding every package the lockfile names (the step's
#              npm_cache param, its content hashed before and after the session)
# and the scenario's env.NAME params:
#   MIRROR     a LOCAL bare git mirror of the repository (no network)
#   HUSKY      0: git hooks a husky install would add do not run
#   EDIT_FILE  the file each round edits, relative to the workspace
# The step's exit status is its answer (0 ok, any other refused); nothing
# reads its output to decide. Its output goes to the step's log.
#
# Steps:
#   clone      git clone of MIRROR (through git's transport, not hard links), checked out at
#              COMMIT; HEAD must then be COMMIT
#   npm-ci     npm ci from NPM_CACHE only (--offline; and no network in the namespace)
#   edit       append one line naming the round to EDIT_FILE (the same bytes in every run)
#   build      npm run build (a package with no build script fails it; the scenario checks the
#              repository has one before the run)
#   test       npm test
#   commit     git commit of the round's edit
#   net-probe  a TCP connect to PROBE_HOST:PROBE_PORT: exit 0 when it connects, 1 when not
#              (v3_op_session's isolation proof, run outside and inside the namespace)
set -eu
step=${1:?step}
: "${MOUNT:?}" "${WORKSPACE:?}" "${ROUND:?}"
ws="$MOUNT/$WORKSPACE"
# the namespace's loopback (a test may listen on it); in the host's namespace it is up already
ip link set lo up
case "$step" in
  clone)
    : "${MIRROR:?}" "${COMMIT:?}"
    [ ! -e "$ws" ] || { echo "workspace $ws exists" >&2; exit 2; }
    git clone --no-local --no-checkout "$MIRROR" "$ws"
    git -C "$ws" checkout --detach "$COMMIT"
    [ "$(git -C "$ws" rev-parse HEAD)" = "$COMMIT" ] || { echo "HEAD is $(git -C "$ws" rev-parse HEAD), not $COMMIT" >&2; exit 2; }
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
    npm run build
    ;;
  test)
    cd "$ws"
    npm test
    ;;
  commit)
    git -C "$ws" -c user.name=bench -c user.email=bench@localhost commit -q -a -m "bench round $ROUND"
    ;;
  net-probe)
    : "${PROBE_HOST:?}" "${PROBE_PORT:?}"
    ( exec 3<>"/dev/tcp/$PROBE_HOST/$PROBE_PORT" ) 2>/dev/null || exit 1
    ;;
  *)
    echo "unknown step $step" >&2; exit 2
    ;;
esac

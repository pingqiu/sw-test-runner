#!/usr/bin/env bash
# Report BUSY support from the recorded blockmaster build commit.
set -euo pipefail
src=${1:?product source directory}
sha=${2:?product commit}
binary=${3:?serving blockmaster binary}
build=$(go version -m "$binary")
revision=$(printf '%s\n' "$build" | awk '$1 == "build" && $2 ~ /^vcs.revision=/ { sub(/^vcs.revision=/, "", $2); print $2 }')
modified=$(printf '%s\n' "$build" | awk '$1 == "build" && $2 ~ /^vcs.modified=/ { sub(/^vcs.modified=/, "", $2); print $2 }')
if [ "$revision" != "$sha" ]; then
    printf 'blockmaster build revision %s does not match product commit %s\n' "${revision:-missing}" "$sha" >&2
    exit 1
fi
if [ "$modified" != false ]; then
    printf 'blockmaster build is dirty or missing clean VCS evidence (vcs.modified=%s)\n' "${modified:-missing}" >&2
    exit 1
fi
prefix=$(git -C "$src" rev-parse --show-prefix)
proto=$(git -C "$src" show "$sha:${prefix}core/rpc/proto/workspace.proto")
service=$(git -C "$src" show "$sha:${prefix}core/host/master/workspace_service.go")
if printf '%s\n' "$proto" | grep -Eq '(^|[^[:alnum:]_])BUSY[[:space:]]*=[[:space:]]*6;' &&
   printf '%s\n' "$service" | grep -Eq '^[[:space:]]*return nil, leaseRefusal\(.*control\.WorkspaceLeaseRefusal_BUSY[[:space:]]*,'; then
    printf 'true\n'
else
    printf 'false\n'
fi

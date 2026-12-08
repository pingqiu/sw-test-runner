#!/usr/bin/env bash
# Report BUSY support from the recorded blockmaster build commit.
set -euo pipefail
src=${1:?product source directory}
sha=${2:?product commit}
prefix=$(git -C "$src" rev-parse --show-prefix)
proto=$(git -C "$src" show "$sha:${prefix}core/rpc/proto/workspace.proto")
service=$(git -C "$src" show "$sha:${prefix}core/host/master/workspace_service.go")
if printf '%s\n' "$proto" | grep -Eq '(^|[^[:alnum:]_])BUSY[[:space:]]*=[[:space:]]*6;' &&
   printf '%s\n' "$service" | grep -Eq '^[[:space:]]*return nil, leaseRefusal\(.*control\.WorkspaceLeaseRefusal_BUSY[[:space:]]*,'; then
    printf 'true\n'
else
    printf 'false\n'
fi

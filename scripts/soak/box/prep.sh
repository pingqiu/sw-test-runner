#!/bin/bash
# On the box, as root: prepare a fresh box for one soak. Creates only ROOT (src/, bin/), the data filesystem on an
# EMPTY disk when DISK is given (refuses a disk with any signature or partition), /opt/node20 and /srv/bench (the
# workload's mirror and npm cache). Deletes nothing it did not create in this call.
# Usage: prep.sh ROOT PRODUCT_SHA STAGE_DIR [DISK]
#   STAGE_DIR holds swblock and runner.tgz, as copied by the pipeline.
set -u
R=$1; PRODUCT_SHA=$2; IN=$3; DISK=${4:-}
miss() { echo "MISS: $*"; exit 1; }
log() { echo "$(date -u +%FT%TZ) $*"; }
if [ -n "$DISK" ] && ! mountpoint -q "$(dirname "$R")"; then
  [ -z "$(blkid "$DISK" 2>/dev/null)" ] || miss "$DISK has a signature"
  [ -z "$(ls "${DISK}"p[0-9]* 2>/dev/null)" ] || miss "$DISK has partitions"
  mkfs.ext4 -q -L soakdata "$DISK" && mkdir -p "$(dirname "$R")" && mount "$DISK" "$(dirname "$R")" || miss mkfs
fi
mkdir -p "$R/src" "$R/bin"
GO_V=go1.25.14; GO_SHA=a21ae5633a269bcd7e90cf767e48225633795e99d831742cbf3397064fee7712
if ! /usr/local/go/bin/go version 2>/dev/null | grep -q "$GO_V linux/amd64"; then
  curl -fsSL --retry 3 -o "$R/$GO_V.tgz" "https://go.dev/dl/$GO_V.linux-amd64.tar.gz" || miss go download
  echo "$GO_SHA  $R/$GO_V.tgz" | sha256sum -c - >/dev/null || miss go sha256
  [ ! -e /usr/local/go ] || mv /usr/local/go "/usr/local/go.prev-$(date -u +%H%M%S)"
  tar -C /usr/local -xzf "$R/$GO_V.tgz" && ln -sf /usr/local/go/bin/go /usr/local/bin/go
fi
modprobe nvme-tcp && modprobe nvmet && modprobe nvmet-tcp && modprobe nvme_fabrics || miss modprobe
pgrep -a 'weed|blockmaster|blockvolume' && miss "product processes running"
[ -d "$R/src/seaweedfs/.git" ] || git clone -q --filter=blob:none https://github.com/seaweedfs/seaweedfs "$R/src/seaweedfs" || miss clone
git -C "$R/src/seaweedfs" fetch -q origin && git -C "$R/src/seaweedfs" checkout -q --detach "$PRODUCT_SHA" || miss checkout
[ "$(git -C "$R/src/seaweedfs" rev-parse HEAD)" = "$PRODUCT_SHA" ] || miss "HEAD is not $PRODUCT_SHA"
[ ! -d "$R/src/sw-test-runner" ] || mv "$R/src/sw-test-runner" "$R/src/sw-test-runner.prev-$(date -u +%H%M%S)"
mkdir -p "$R/src/sw-test-runner" && tar -xzf "$IN/runner.tgz" -C "$R/src/sw-test-runner" || miss runner tgz
install -m 0755 "$IN/swblock" "$R/bin/swblock"
WEED_V=4.56; WEED_SHA=a8e88eddf8d3d11bcc1ed9da13f005a62f30d2c960d0f33e1ad1c34642223a77
if ! "$R/bin/weed" version 2>/dev/null | grep -q " $WEED_V "; then
  curl -fsSL --retry 3 -o "$R/weed.tgz" "https://github.com/seaweedfs/seaweedfs/releases/download/$WEED_V/linux_amd64.tar.gz" || miss weed download
  echo "$WEED_SHA  $R/weed.tgz" | sha256sum -c - >/dev/null || miss weed sha256
  mkdir -p "$R/weed-x" && tar -xzf "$R/weed.tgz" -C "$R/weed-x" && install -m 0755 "$R/weed-x/weed" "$R/bin/weed"
fi
if [ ! -x /opt/node20/bin/node ]; then
  B=https://nodejs.org/dist/latest-v20.x
  T=$(curl -fsSL $B/SHASUMS256.txt | awk '/linux-x64.tar.xz$/ {print $2}' | head -1)
  W=$(curl -fsSL $B/SHASUMS256.txt | awk '/linux-x64.tar.xz$/ {print $1}' | head -1)
  curl -fsSL -o "/var/tmp/$T" "$B/$T" && [ "$(sha256sum "/var/tmp/$T" | cut -d' ' -f1)" = "$W" ] || miss node
  mkdir -p /opt/node20 && tar -xJf "/var/tmp/$T" -C /opt/node20 --strip-components=1
fi
export PATH=/opt/node20/bin:$PATH
# The workload (the session's build): a mirror at a pinned commit and an npm cache, so it runs offline.
COMMIT=97657445e888403b358df98025b940e16b27cfe9
mkdir -p /srv/bench
[ -d /srv/bench/prism.git ] || git clone -q --mirror https://github.com/PrismJS/prism.git /srv/bench/prism.git || miss mirror
git -C /srv/bench/prism.git cat-file -e "$COMMIT^{commit}" || miss "workload commit not in the mirror"
if [ ! -d /srv/bench/npm-cache ]; then
  W=$R/stage-ws; git clone -q --no-checkout /srv/bench/prism.git "$W" && git -C "$W" checkout -q --detach $COMMIT
  (cd "$W" && npm ci --cache /srv/bench/npm-cache --no-audit --no-fund > "$R/npm-ci.log" 2>&1) || miss "npm ci"
fi
log "go $(go version | cut -d' ' -f3) node $(node --version) weed $WEED_V product $PRODUCT_SHA"
sha256sum "$IN/swblock" "$IN/runner.tgz"
echo PREP-OK

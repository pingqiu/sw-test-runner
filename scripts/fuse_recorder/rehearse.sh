#!/bin/bash
# Real-mount rehearsal of the FUSE recorder on a throwaway Linux box, as root.
#
#   sudo scripts/fuse_recorder/rehearse.sh EXPECT_HOST WEED_COMMIT OUT_DIR [ROWS] [DEADLINE_S]
#
# One weed server (master, volume, filer) on a bridge at 10.200.0.1, in a private /tmp so its unix sockets are not
# reachable from the mounts; two network namespaces nsA (10.200.0.2) and nsB (10.200.0.3) for the two mounts. weed is
# built at WEED_COMMIT with the pinned Go below. Before recording, every fault command of the config is applied and
# undone once in nsA, and the reachability it must cause is checked (a fault that does nothing fails the run). Then the
# recorder writes one history per row and checkers/fuse_mounts.py judges each on its own. Everything is torn down on
# exit, each step status-checked. The bundle is OUT_DIR (rehearse.log with UTC stamps, host facts, weed version,
# histories, verdicts, mount and server logs) plus OUT_DIR.tar.gz and its sha256.
#
# WEED_BIN=path WEED_SHA256=hex: use that prebuilt weed instead of building WEED_COMMIT from the public repository
# (a private tree's build, shipped to the box). Its sha256 must match and its `weed version` must name WEED_COMMIT;
# no Go is downloaded then.
#
# The bundle says what stood for two hosts (FUSE-JUDGE r7): one kernel, two network namespaces.
#
# Two machines: PEER=address PEER_HOST=hostname PEER_KEY=ssh-key (user PEER_USER, default swtest, with sudo) puts mount A
# on that machine, in its own nsA behind a MASQUERADE, and keeps the server, mount B (nsB) and the recorder here. The
# server then listens on this machine's address towards the peer (SELF_IP, default the source address of the route to
# PEER), so the volume URL the master gives out is reachable from both namespaces. weed, agent.py, hostctl.py and
# cells.py are shipped to the peer and their sha256 checked there; A's preflight runs there; both machines are torn
# down and checked. The bundle adds peer-facts (A's round trip to the filer, both chrony states) and the recorder's
# host-clock.jsonl (the two clocks' offset and the ssh round trip at the start and end of each row).
# REC_PARAMS: JSON over scenarios.P for the recorder (e.g. {"reps": {"FC12": 5}}).
# CONTROL_REC=dir: the rec directory of the control binary's session of the same run (run it first); each row whose
# history is there is judged against it (fuse_mounts.py --control). Without it, the arms the control must show
# (FC13 overlap, FC15 unseen) cannot PASS.
set -euo pipefail

EXPECT=${1:?expected hostname}
COMMIT=${2:?weed commit}
OUT=${3:?out dir}
ROWS=${4:-FC1,FC2,FC3,FC4,FC5,FC6,FC7,FC8,FC9,FC10,FC11}
DEADLINE_S=${5:-2400}

GO_VER=1.27.4
GO_SHA=7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840
NET=10.200.0
HERE=$(cd "$(dirname "$0")" && pwd)
RUNNER=$(cd "$HERE/../.." && pwd)
WORK=/var/lib/fuse-rehearse
PEER=${PEER:-}
REC_PARAMS=${REC_PARAMS:-'{}'}
if [ -n "$PEER" ]; then
    : "${PEER_HOST:?PEER needs PEER_HOST}" "${PEER_KEY:?PEER needs PEER_KEY}"
    PEER_USER=${PEER_USER:-swtest}
    SELF_IP=${SELF_IP:-$(ip -4 route get "$PEER" | sed -n 's/.* src \([0-9.]*\).*/\1/p')}
    [ -n "$SELF_IP" ] || { echo "refused: no address of this host towards $PEER" >&2; exit 2; }
    FILER_HOST=$SELF_IP
    SERVER_BIND=-ip.bind=0.0.0.0   # the peer's nsA reaches it through this machine's address
    SSHO=(-i "$PEER_KEY" -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=$WORK/peer_known_hosts
          -o ControlMaster=auto -o "ControlPath=$WORK/peer-%C" -o ControlPersist=900 -o ServerAliveInterval=15)
    onpeer() { ssh "${SSHO[@]}" "$PEER_USER@$PEER" sudo "$@"; }
else
    FILER_HOST=$NET.1
    SERVER_BIND=
fi
onA() {  # onA CMD...: run as root where mount A lives
    if [ -n "$PEER" ]; then onpeer "$(printf '%q ' "$@")"; else "$@"; fi
}

if [ "$(hostname)" != "$EXPECT" ]; then echo "refused: this host is $(hostname), not $EXPECT" >&2; exit 2; fi
if [ "$(id -u)" != 0 ]; then echo "refused: run as root" >&2; exit 2; fi
if [ -e "$OUT" ]; then echo "refused: $OUT exists" >&2; exit 2; fi
mkdir -p "$OUT" "$WORK"
exec > >(tee -a "$OUT/rehearse.log") 2>&1
if [ -n "$PEER" ]; then
    got=$(onpeer hostname) || { echo "refused: ssh to the peer $PEER failed" >&2; exit 2; }
    if [ "$got" != "$PEER_HOST" ]; then echo "refused: the peer $PEER is $got, not $PEER_HOST" >&2; exit 2; fi
fi

step() { echo "== $(date -u +%Y-%m-%dT%H:%M:%SZ) $*"; }
SERVER_PID=
cleanup_failed=0
cleanup() {
    rc=$?
    set +e
    step "cleanup (exit $rc)"
    for d in /mnt/fuse-A /mnt/fuse-B; do
        if grep -q " $d fuse" /proc/mounts; then
            fusermount3 -uz "$d" || { echo "cleanup: unmount $d failed"; cleanup_failed=1; }
        fi
    done
    pkill -KILL -x weed 2>/dev/null
    if [ -n "$SERVER_PID" ]; then wait "$SERVER_PID" 2>/dev/null; fi
    for n in A B; do
        # the veth first: deleting it removes both ends at once, while the namespace's own teardown is asynchronous
        # and leaves v${n}p behind for a while (the next session's `ip link add` then fails with File exists)
        if ip link show "v${n}p" >/dev/null 2>&1; then ip link del "v${n}p" || { echo "cleanup: v${n}p"; cleanup_failed=1; }; fi
        if ip netns list | grep -qw "ns$n"; then ip netns del "ns$n" || { echo "cleanup: netns ns$n"; cleanup_failed=1; }; fi
    done
    if ip link show br-fj >/dev/null 2>&1; then ip link del br-fj || { echo "cleanup: br-fj"; cleanup_failed=1; }; fi
    if pgrep -x weed >/dev/null; then echo "cleanup: weed still running"; cleanup_failed=1; fi
    if grep -q ' /mnt/fuse-[AB] ' /proc/mounts; then echo "cleanup: a mount is left"; cleanup_failed=1; fi
    for v in vAp vBp; do if ip link show "$v" >/dev/null 2>&1; then echo "cleanup: $v left"; cleanup_failed=1; fi; done
    if [ -n "$PEER" ]; then
        # the peer's own teardown, its residue named line by line; any line = failed
        left=$(onpeer bash -s <<EOS
fusermount3 -uz /mnt/fuse-A 2>/dev/null
pkill -KILL -x weed 2>/dev/null
pkill -KILL -f '$WORK/scripts/(agent|hostctl)[.]py' 2>/dev/null
sleep 1
ip link del vAp 2>/dev/null
ip netns del nsA 2>/dev/null
ip link del br-fj 2>/dev/null
iptables -t nat -D POSTROUTING -s $NET.0/24 ! -o br-fj -j MASQUERADE 2>/dev/null
pgrep -x weed >/dev/null && echo "peer: weed still running"
grep -q ' /mnt/fuse-A ' /proc/mounts && echo "peer: mount left"
ip netns list | grep -qw nsA && echo "peer: netns nsA left"
ip link show br-fj >/dev/null 2>&1 && echo "peer: br-fj left"
ip link show vAp >/dev/null 2>&1 && echo "peer: vAp left"
iptables -t nat -S POSTROUTING | grep -q -- "-s $NET.0/24" && echo "peer: MASQUERADE left"
true
EOS
) || left="peer: teardown over ssh failed"
        if [ -n "$left" ]; then echo "cleanup: $left"; cleanup_failed=1; else echo "cleanup: peer clean"; fi
        ssh "${SSHO[@]}" -O exit "$PEER_USER@$PEER" 2>/dev/null
    fi
    echo "cleanup: $([ $cleanup_failed = 0 ] && echo clean || echo FAILED)"
    if [ -d "$OUT" ]; then
        tar -C "$(dirname "$OUT")" -czf "$OUT.tar.gz" "$(basename "$OUT")" && sha256sum "$OUT.tar.gz" | tee "$OUT.tar.gz.sha256"
    fi
    [ $cleanup_failed = 0 ] || exit 3
    exit $rc
}
trap cleanup EXIT

step host
hostname; uname -r; . /etc/os-release; echo "$PRETTY_NAME"; python3 --version; nproc; free -g | head -2

# The package-list refresh takes /var/lib/apt/lists/lock without waiting (DPkg::Lock::Timeout covers only the dpkg
# lock), and a fresh box runs its own first-boot apt: retry while that lock is held, up to 600 s, then fail loudly.
apt_update() {
    local end=$((SECONDS + 600)) out
    while :; do
        out=$(DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 update -qq 2>&1) && return 0
        if ! grep -q -E 'Could not get lock /var/lib/apt/lists/lock|Unable to lock directory /var/lib/apt/lists/' <<<"$out"; then
            echo "$out"; return 1
        fi
        if [ $SECONDS -ge $end ]; then
            echo "$out"; echo "packages: /var/lib/apt/lists/lock still held after 600 s"; return 1
        fi
        sleep 5
    done
}

step packages
apt_update
DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 install -y -qq fuse3 git iptables iproute2 nftables >/dev/null
command -v fusermount3 nsenter iptables nft ss tc
# FC3's delayed arm needs netem; the cloud kernels keep it in the extra modules
modprobe sch_netem 2>/dev/null || { DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 install -y -qq "linux-modules-extra-$(uname -r)" >/dev/null && modprobe sch_netem; }

if [ -n "${WEED_BIN:-}" ]; then
step "weed prebuilt at $COMMIT"
[ -n "${WEED_SHA256:-}" ] || { echo "WEED_BIN needs WEED_SHA256"; exit 1; }
echo "$WEED_SHA256  $WEED_BIN" | sha256sum -c -
install -m 0755 "$WEED_BIN" "$WORK/weed"
"$WORK/weed" version | grep -q "$COMMIT" || { echo "weed version does not name $COMMIT"; exit 1; }
echo "$COMMIT" | tee "$OUT/weed-commit"
else
step "go $GO_VER (sha256 pinned)"
curl -fsSL -o "$WORK/go.tgz" "https://go.dev/dl/go$GO_VER.linux-amd64.tar.gz"
echo "$GO_SHA  $WORK/go.tgz" | sha256sum -c -
rm -rf "$WORK/go" && tar -C "$WORK" -xzf "$WORK/go.tgz"
export PATH=$WORK/go/bin:$PATH GOPATH=$WORK/gopath GOCACHE=$WORK/gocache GOTOOLCHAIN=local
go version

step "weed at $COMMIT"
rm -rf "$WORK/src"
git clone -q --filter=blob:none https://github.com/seaweedfs/seaweedfs "$WORK/src"
git -C "$WORK/src" checkout -q "$COMMIT"
git -C "$WORK/src" rev-parse HEAD | tee "$OUT/weed-commit"
# the commit goes into the binary: the mount record must name it (FUSE-JUDGE r1 section 4)
(cd "$WORK/src/weed" && go build -ldflags "-X github.com/seaweedfs/seaweedfs/weed/util/version.COMMIT=$(git rev-parse HEAD)" -o "$WORK/weed" .)
"$WORK/weed" version | grep -q "$(git -C "$WORK/src" rev-parse HEAD)" || { echo "weed version does not name $COMMIT"; exit 1; }
fi
"$WORK/weed" version | tee "$OUT/weed-version"
sha256sum "$WORK/weed" | tee "$OUT/weed.sha256"

step network
if [ -n "$PEER" ]; then
    echo "two hosts: $(hostname) ($SELF_IP) runs the server, mount B in nsB and the recorder; $PEER_HOST ($PEER) runs mount A in nsA" | tee "$OUT/topology"
else
    echo "one kernel, two network namespaces (nsA, nsB): the two mounts' hosts" | tee "$OUT/topology"
fi
ip link add br-fj type bridge
ip addr add "$NET.1/24" dev br-fj
ip link set br-fj up
i=2
LOCAL_NS="A B"; [ -z "$PEER" ] || LOCAL_NS="B"
for n in $LOCAL_NS; do
    ip netns add "ns$n"
    ip link add "v$n" type veth peer name "v${n}p"
    ip link set "v${n}p" master br-fj up
    ip link set "v$n" netns "ns$n"
    ip -n "ns$n" addr add "$NET.$i/24" dev "v$n"
    ip -n "ns$n" link set "v$n" up
    ip -n "ns$n" link set lo up
    i=$((i + 1))
    mkdir -p "/mnt/fuse-$n"
    # to the server's own address too, when it is not the bridge's
    [ -z "$PEER" ] || ip -n "ns$n" route add default via "$NET.1"
done
if [ -n "$PEER" ]; then
    i=2
    step "peer $PEER_HOST: packages, weed and the agent shipped, nsA behind a MASQUERADE"
    onpeer mkdir -p "$WORK/scripts" /mnt/fuse-A
    for f in "$WORK/weed" "$HERE/agent.py" "$HERE/hostctl.py" "$HERE/cells.py"; do
        dst=$WORK/$(basename "$f"); [ "$(basename "$f")" = weed ] || dst=$WORK/scripts/$(basename "$f")
        ssh "${SSHO[@]}" "$PEER_USER@$PEER" "cat > /tmp/fuse-rehearse-ship" < "$f"
        onpeer install -m 0755 /tmp/fuse-rehearse-ship "$dst"
        want=$(sha256sum "$f" | cut -d' ' -f1)
        got=$(onpeer sha256sum "$dst" | cut -d' ' -f1)
        echo "peer: $dst sha256 $got"
        [ "$got" = "$want" ] || { echo "peer: $dst sha256 mismatch"; exit 1; }
    done
    onpeer rm -f /tmp/fuse-rehearse-ship
    onpeer bash -s <<EOS
set -euo pipefail
$(declare -f apt_update)
apt_update
DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 install -y -qq fuse3 iptables iproute2 nftables >/dev/null
command -v fusermount3 nsenter iptables nft ss tc python3 >/dev/null
modprobe sch_netem 2>/dev/null || { DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 install -y -qq "linux-modules-extra-\$(uname -r)" >/dev/null && modprobe sch_netem; }
sysctl -q -w net.ipv4.ip_forward=1
ip link add br-fj type bridge
ip addr add $NET.1/24 dev br-fj
ip link set br-fj up
ip netns add nsA
ip link add vA type veth peer name vAp
ip link set vAp master br-fj up
ip link set vA netns nsA
ip -n nsA addr add $NET.2/24 dev vA
ip -n nsA link set vA up
ip -n nsA link set lo up
ip -n nsA route add default via $NET.1
iptables -t nat -A POSTROUTING -s $NET.0/24 ! -o br-fj -j MASQUERADE
EOS
    onpeer "$WORK/weed" version | grep -q "$COMMIT" || { echo "peer: weed version does not name $COMMIT"; exit 1; }
fi

step "weed server (private /tmp)"
rm -rf "$WORK/data" && mkdir -p "$WORK/data"
unshare -m --propagation private sh -c "mount -t tmpfs tmpfs /tmp && exec $WORK/weed server -ip=$FILER_HOST $SERVER_BIND -dir=$WORK/data -filer -master.volumeSizeLimitMB=64 -volume.max=40" \
    > "$OUT/server.log" 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 60); do
    if curl -fs "http://$FILER_HOST:8888/" >/dev/null && curl -fs "http://$FILER_HOST:9333/cluster/status" >/dev/null; then break; fi
    sleep 1
done
curl -fs "http://$FILER_HOST:8888/" >/dev/null || { echo "filer did not come up"; exit 1; }
echo probe > "$WORK/probe" && curl -fs -F "file=@$WORK/probe" "http://$FILER_HOST:8888/probe/" >/dev/null && curl -fs "http://$FILER_HOST:8888/probe/probe" | grep -q probe

REMOTE_A=()
[ -z "$PEER" ] || REMOTE_A=(ssh "${SSHO[@]}" "$PEER_USER@$PEER" sudo)
python3 - "$HERE/config.example.json" "$WORK/weed" "$OUT/config.json" "$OUT/server.log" "$FILER_HOST" "$WORK" "${REMOTE_A[@]}" <<'PY'
import json, sys
cfg = json.load(open(sys.argv[1]))
cfg.pop('_comment', None)
cfg['weed'] = sys.argv[2]
cfg['server_log'] = sys.argv[4]   # FC-11 reads the filer's "lost to another session" lines from it
cfg['filer'] = sys.argv[5] + ':8888'
if sys.argv[7:]:
    # mount A on the peer: driven over ssh, with the weed and scripts shipped to the same paths there
    cfg['mounts']['A'].update({'remote': sys.argv[7:], 'python': 'python3', 'scripts': sys.argv[6] + '/scripts',
                               'weed': sys.argv[2], 'fusermount': 'fusermount3'})
json.dump(cfg, open(sys.argv[3], 'w'), indent=1)
PY

reach() {  # reach NS PORT -> 0 if a TCP connect to the filer host succeeds within 3 s (where mount A lives)
    onA ip netns exec "$1" timeout 3 bash -c "exec 3<>/dev/tcp/$FILER_HOST/$2" 2>/dev/null
}
fault() {  # fault KEY: run the config's command for KEY in nsA, where mount A lives
    local argv
    mapfile -t argv < <(python3 - "$OUT/config.json" "$1" <<'PY'
import json, sys
cfg = json.load(open(sys.argv[1]))
m = cfg['mounts']['A']
sub = {'mount': 'A', 'host': 'nsA', 'filer_host': m.get('filer', cfg['filer']).split(':')[0],
       'filer_grpc_port': str(cfg['filer_grpc_port']), 'delay_ms': '200', 'volume_port': str(cfg.get('volume_port', 8080))}
for a in cfg['faults'][sys.argv[2]]:
    print(a.format(**sub))
PY
)
    [ "${#argv[@]}" -gt 0 ] || { echo "preflight: no command for fault $1"; exit 1; }
    onA "${argv[@]}"
}
connect_ms() {  # connect_ms NS PORT -> milliseconds a TCP connect to the filer host takes
    onA ip netns exec "$1" bash -c "s=\$(date +%s%N); exec 3<>/dev/tcp/$FILER_HOST/$2 && echo \$(( (\$(date +%s%N) - s) / 1000000 ))"
}
expect_ms() {  # expect_ms WHAT PORT MIN MAX
    ms=$(connect_ms nsA "$2")
    echo "preflight: $1 port $2 connect ${ms} ms (want $3..$4)"
    [ "$ms" -ge "$3" ] && [ "$ms" -le "$4" ] || { echo "preflight FAILED: $1"; exit 1; }
}
expect() {  # expect WHAT PORT yes|no
    if reach nsA "$2"; then got=yes; else got=no; fi
    echo "preflight: $1 port $2 reachable=$got (want $3)"
    [ "$got" = "$3" ] || { echo "preflight FAILED: $1"; exit 1; }
}

step "preflight: each fault command does what it says"
expect baseline 8888 yes; expect baseline 18888 yes; expect baseline 8080 yes
fault cut; expect cut 8888 no; expect cut 8080 no
fault uncut; expect uncut 8888 yes; expect uncut 8080 yes
# armed, the filer's gRPC port still answers until the volume server has answered once; then it does not
fault cut_reply; expect cut_reply-armed 18888 yes; expect cut_reply 8080 yes; expect cut_reply-after-volume 18888 no
expect cut_reply 8888 yes
fault uncut_reply; expect uncut_reply 18888 yes
for m in reset drop; do
    fault "sub_cut_$m"; expect "sub_cut_$m" 18888 no; expect "sub_cut_$m" 8888 yes; expect "sub_cut_$m" 8080 yes
    fault "sub_restore_$m"; expect "sub_restore_$m" 18888 yes
done
# 200 ms each way: a connect to the gRPC port waits for both (SYN out, SYN-ACK back)
fault sub_delay; expect_ms sub_delay 18888 380 700; expect_ms sub_delay 8888 0 50; expect_ms sub_delay 8080 0 50
fault sub_restore_delay; expect_ms sub_restore_delay 18888 0 50
if onA ip netns exec nsA tc qdisc show dev vA | grep -q netem || onA tc qdisc show dev vAp | grep -q netem; then
    echo "preflight FAILED: netem left on nsA's path"; exit 1
fi
if onA ip netns exec nsA iptables -S | grep -q -- '-j \(DROP\|REJECT\)'; then echo "preflight FAILED: rules left in nsA"; exit 1; fi
if onA ip netns exec nsA nft list tables | grep -q fc12reply; then echo "preflight FAILED: cut_reply's table left in nsA"; exit 1; fi

if [ -n "$PEER" ]; then
    step "peer facts: A's round trip to the filer, both clocks"
    {
        echo "== nsA on $PEER_HOST -> $FILER_HOST (ping -c 20)"; onA ip netns exec nsA ping -c 20 -i 0.2 -q "$FILER_HOST"
        echo "== chrony $(hostname)"; chronyc tracking 2>&1 || echo "no chronyc"
        echo "== chrony $PEER_HOST"; onpeer chronyc tracking 2>&1 || echo "no chronyc"
    } | tee "$OUT/peer-facts"
fi

step "record rows $ROWS (deadline ${DEADLINE_S}s)"
rec_rc=0
python3 -I "$HERE/recorder.py" "$OUT/config.json" "$OUT/rec" --rows "$ROWS" --deadline-s "$DEADLINE_S" --params "$REC_PARAMS" || rec_rc=$?
echo "recorder exit $rec_rc"
cp "$OUT/rec"/*/mount-*.log "$OUT/" 2>/dev/null || true

step judge
IFS=, read -r -a rows <<<"$ROWS"
for r in "${rows[@]}"; do
    h="$OUT/rec/$r/history.jsonl"
    if [ ! -s "$h" ]; then echo "$r: no history"; continue; fi
    ctl=()
    if [ -n "${CONTROL_REC:-}" ]; then
        if [ -s "$CONTROL_REC/$r/history.jsonl" ]; then ctl=(--control "$CONTROL_REC/$r/history.jsonl"); else echo "$r: no control history in $CONTROL_REC"; fi
    fi
    python3 -I "$RUNNER/checkers/fuse_mounts.py" "$h" --checkers "$r" --json "$OUT/rec/$r/verdict.json" "${ctl[@]}" || true
done

step finished
[ "$rec_rc" = 0 ]

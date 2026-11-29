#!/bin/bash
# groups-setup.sh: make a standing box hold two parallel test groups (A and B).
#
# Run once over SSH as root after `seaweed-cloud standing apply`:
#   sudo bash groups-setup.sh GO_VERSION GO_SHA256
# It is idempotent; running it again changes nothing that is already right.
#
# Per group X in {a, b}:
#   - user swX; directory /mnt/X on the local temp disk with run/, tmp/,
#     gocache/ and gopath/ (the temp disk is wiped on every deallocate, so a
#     boot unit recreates them);
#   - network namespace ns-X with only loopback up: each group has a whole
#     port space of its own, so two all-package or -race runs never collide on
#     a port (and gRPC listeners stay below 32768 without slicing).
# Go is installed once to /opt/go-GO_VERSION (OS disk, kept across
# deallocate) from the official tarball, checked against GO_SHA256.
# /usr/local/bin/az1-run X CMD... runs CMD in group X: in ns-X, as swX, with
# HOME/TMPDIR/GOCACHE/GOPATH under /mnt/X, and holds the idle guard's job
# marker /run/standing/job-X while it runs.
set -euo pipefail

GO_VERSION=${1:?usage: groups-setup.sh GO_VERSION GO_SHA256}
GO_SHA256=${2:?usage: groups-setup.sh GO_VERSION GO_SHA256}
[[ $GO_VERSION =~ ^go1\.[0-9]+\.[0-9]+$ ]] || { echo "GO_VERSION must look like go1.25.14" >&2; exit 2; }
[[ $GO_SHA256 =~ ^[0-9a-f]{64}$ ]] || { echo "GO_SHA256 must be 64 hex characters" >&2; exit 2; }
[[ $(id -u) -eq 0 ]] || { echo "run as root" >&2; exit 2; }

# Go toolchain, checked before it is unpacked.
GOROOT=/opt/$GO_VERSION
if [[ ! -x $GOROOT/bin/go ]]; then
	tmp=$(mktemp -d)
	trap 'rm -rf -- "${tmp:?}"' EXIT
	curl -fsSL --retry 3 -o "$tmp/go.tgz" "https://go.dev/dl/$GO_VERSION.linux-amd64.tar.gz"
	echo "$GO_SHA256  $tmp/go.tgz" | sha256sum -c - >/dev/null
	mkdir -p "$tmp/x" && tar -xzf "$tmp/go.tgz" -C "$tmp/x"
	mv "$tmp/x/go" "$GOROOT"
fi
"$GOROOT/bin/go" version

for g in a b; do
	id "sw$g" >/dev/null 2>&1 || useradd --create-home --shell /bin/bash "sw$g"
done

# The boot unit: directories on the temp disk and the two namespaces.
cat >/usr/local/sbin/az1-groups-boot <<'EOF'
#!/bin/bash
set -euo pipefail
for g in a b; do
	install -d -o "sw$g" -g "sw$g" -m 0750 "/mnt/$g"
	for d in run tmp gocache gopath; do install -d -o "sw$g" -g "sw$g" -m 0750 "/mnt/$g/$d"; done
	ip netns list | grep -qw "ns-$g" || ip netns add "ns-$g"
	ip netns exec "ns-$g" ip link set lo up
done
install -d -m 0755 /run/standing
EOF
chmod 0755 /usr/local/sbin/az1-groups-boot
cat >/etc/systemd/system/az1-groups.service <<'EOF'
[Unit]
Description=Two test groups: temp-disk directories and network namespaces
After=local-fs.target network-pre.target
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/sbin/az1-groups-boot
[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --now az1-groups.service

# The runner: one group, its namespace, its user, its directories, the marker.
cat >/usr/local/bin/az1-run <<EOF
#!/bin/bash
set -euo pipefail
g=\${1:?usage: az1-run a|b CMD...}; shift
[[ \$g == a || \$g == b ]] || { echo "group must be a or b" >&2; exit 2; }
(( \$# > 0 )) || { echo "usage: az1-run a|b CMD..." >&2; exit 2; }
marker=/run/standing/job-\$g-\$\$
touch "\$marker"
trap 'rm -f -- "\$marker"' EXIT
ip netns exec "ns-\$g" runuser -u "sw\$g" -- env -i \\
	HOME="/mnt/\$g" TMPDIR="/mnt/\$g/tmp" GOCACHE="/mnt/\$g/gocache" GOPATH="/mnt/\$g/gopath" \\
	GOTOOLCHAIN=local PATH="$GOROOT/bin:/usr/local/bin:/usr/bin:/bin" \\
	bash -c 'cd "\$HOME/run" && exec "\$@"' az1-run "\$@"
EOF
chmod 0755 /usr/local/bin/az1-run
echo "groups ready: az1-run a|b CMD (Go $GO_VERSION at $GOROOT)"

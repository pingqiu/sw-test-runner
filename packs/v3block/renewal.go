package v3block

// L-3, the renewal load (CELLS-L3 r1): synthetic workspace holders, each a
// volume placed in the run's cluster spec on its own server id, registered
// with the loader host's address (the holder host check, refuseWorkspaceHolder
// Host, admits a renewal only from the server's registered host). The
// renewer (v3renew, built in the product checkout) runs on the loader host
// and renews them through the product's own lease guard.
//
// One generator (syntheticVolumes) feeds both the spec (v3_op_spec's
// synthetic_* params) and the renewer's volumes file (v3_renew_volumes), so
// the two cannot disagree on a name, a server id or an address.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	tr "github.com/pingqiu/sw-test-runner"
)

// synthetic is one synthetic holder: its volume, its server id and the data
// and control addresses its binding and heartbeat slot carry (never listened
// on: a synthetic volume serves nothing).
type synthetic struct {
	Volume, Server, Data, Ctrl string
}

// syntheticSizeBytes is a synthetic volume's declared size (the spec needs a
// size for the volume to exist without a CreateVolume call; nothing is ever
// written to it).
const syntheticSizeBytes = 1 << 30

// maxSynthetic bounds the count (the gate's 2N is 2000).
const maxSynthetic = 4000

// syntheticVolumes is the run's synthetic holders: s0001..sNNNN, server
// syn-sNNNN, data and control ports base+2(k-1) and base+2(k-1)+1 on addr.
func syntheticVolumes(count int, addr string, base int) ([]synthetic, error) {
	if count < 1 || count > maxSynthetic {
		return nil, fmt.Errorf("synthetic count %d: 1..%d", count, maxSynthetic)
	}
	if ip := net.ParseIP(addr); ip == nil || ip.To4() == nil || ip.IsUnspecified() {
		return nil, fmt.Errorf("synthetic addr %q: the loader host's IPv4 address (the synthetic servers' registered host)", addr)
	}
	if base < 1024 || base+2*count-1 > 65535 {
		return nil, fmt.Errorf("synthetic base_port %d: %d ports from it must fit below 65536", base, 2*count)
	}
	out := make([]synthetic, 0, count)
	for k := 1; k <= count; k++ {
		v := fmt.Sprintf("s%04d", k)
		p := base + 2*(k-1)
		out = append(out, synthetic{Volume: v, Server: "syn-" + v, Data: net.JoinHostPort(addr, strconv.Itoa(p)), Ctrl: net.JoinHostPort(addr, strconv.Itoa(p+1))})
	}
	return out, nil
}

// withSynthetic adds the synthetic holders to a cluster spec specText wrote:
// each a node (registered with addr: the loader host, the address its calls
// reach the master from) and an RF1 volume of syntheticSizeBytes placed on it,
// replica r1. The real volumes stay first (the spec's order is the process
// faults' numbering).
func withSynthetic(spec string, syn []synthetic) (string, error) {
	i := strings.Index(spec, "volumes:\n")
	if !strings.HasPrefix(spec, "nodes:\n") || i < 0 {
		return "", errors.New("withSynthetic: not a spec specText wrote")
	}
	var nodes, vols strings.Builder
	for _, s := range syn {
		host, _, _ := net.SplitHostPort(s.Data)
		fmt.Fprintf(&nodes, "  - server_id: %s\n    data_addr: %s\n    ctrl_addr: %s\n    addr: %s\n", s.Server, s.Data, s.Ctrl, host)
		fmt.Fprintf(&vols, "  - id: %s\n    size_bytes: %d\n    replication_factor: 1\n    placements:\n      - server_id: %s\n        replica_id: r1\n", s.Volume, syntheticSizeBytes, s.Server)
	}
	return spec[:i] + nodes.String() + spec[i:] + vols.String(), nil
}

// volumesFileText is v3renew's --volumes file for the first count holders.
func volumesFileText(syn []synthetic) string {
	var b strings.Builder
	for _, s := range syn {
		fmt.Fprintf(&b, "%s %s %s %s\n", s.Volume, s.Server, s.Data, s.Ctrl)
	}
	return b.String()
}

// syntheticParams reads the synthetic_* params (count 0: none).
func syntheticParams(act tr.Action) ([]synthetic, error) {
	n := optionalParam(act, "synthetic_count")
	if n == "" || n == "0" {
		return nil, nil
	}
	count, err := strconv.Atoi(n)
	if err != nil {
		return nil, fmt.Errorf("synthetic_count %q", n)
	}
	base, err := strconv.Atoi(optionalParam(act, "synthetic_base_port"))
	if err != nil {
		return nil, fmt.Errorf("synthetic_base_port %q", optionalParam(act, "synthetic_base_port"))
	}
	return syntheticVolumes(count, optionalParam(act, "synthetic_addr"), base)
}

// v3RenewVolumes writes the renewer's volumes file on its node: the first
// count of the run's synthetic holders (the same generator as the spec).
// Params: synthetic_count (the spec's), count (this file's, at most that),
// synthetic_addr, synthetic_base_port, path.
func v3RenewVolumes(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, err := opNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("v3_renew_volumes: %w", err)
	}
	syn, err := syntheticParams(act)
	if err != nil || syn == nil {
		return nil, fmt.Errorf("v3_renew_volumes: %v (synthetic_count, synthetic_addr, synthetic_base_port required)", err)
	}
	count, err := strconv.Atoi(optionalParam(act, "count"))
	if err != nil || count < 1 || count > len(syn) {
		return nil, fmt.Errorf("v3_renew_volumes: count %q: 1..%d (the spec's synthetic_count)", optionalParam(act, "count"), len(syn))
	}
	path := requireParam(act, actx, "path")
	if !strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("v3_renew_volumes: path %q: an absolute path", path)
	}
	for _, cmd := range specWriteCmds(path, volumesFileText(syn[:count])) {
		if _, stderr, code, err := node.Run(ctx, cmd); err != nil || code != 0 {
			return nil, fmt.Errorf("v3_renew_volumes: write %s: %s %v", path, firstLine(stderr), err)
		}
	}
	return map[string]string{"value": strconv.Itoa(count)}, nil
}

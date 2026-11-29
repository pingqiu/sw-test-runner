package v3block

// v3_run_plan: one run's ports, work directory and NVMe NQN prefix, derived
// from port_base and the run's tag, so that concurrent runs on one host share
// nothing the product can see. The engine resolves {{ var }} one level and
// has no arithmetic, so a scenario cannot compute these itself; this action
// computes them and sets them as vars before anything uses them.
//
// Params:
//   port_base    the first port of this run's block (required)
//   volumes      the name pool the cluster spec declares (sizes the block)
//   run_tag      the run's tag, [a-z0-9]{1,32}; empty: the run id with its
//                dashes removed
//   work_prefix  the work directory is work_prefix + tag (default /root/m1-run-)
//   nqn_base     the NQN prefix is nqn_base + tag + "-"
//                (default nqn.2026-11.io.seaweedfs:op-)
//
// Ports, P = port_base, n = len(volumes):
//   P+0 weed master    P+1 weed volume    P+2 weed filer    P+3 blockmaster
//   P+10 .. P+10n+7    the holders (v3_op_spec with base_port P)
//   P+10000 .. P+10002 the weed master, volume and filer gRPC ports
//                      (SeaweedFS's port+10000; the typed ops find the filer's
//                      HTTP port as its gRPC port - 10000)
// Two runs are disjoint when their port_base values differ by at least the
// block (10n+8) and all lie within 10000 - (10n+8) of each other.
//
// A tag has no dash, so no run's NQN prefix is a prefix of another run's
// (the teardown deletes the kernel controllers by prefix).
//
// It refuses a var it would set that is already set to another value: those
// come from port_base and the tag only, never from a fixed value.
//
// Concurrency (DAG F5): everything another run on the same host could
// collide with is derived here, from port_base and the tag alone, and set
// as a var:
//   listeners   every listener the run opens, "NAMESPACE/ADDRESS/PORT"
//               space separated, NAMESPACE "-" for the root namespace (a
//               later topology adds rows in a network namespace); the
//               claim phase bind-tests each before any daemon starts
//               (m0-own.sh preflight)
//   slots       the 1000-port slots the run's ports touch (its block and its
//               gRPC ports), space separated: the claim phase holds an
//               exclusive claim on each for the run's life (m0-own.sh
//               claim), so two runs whose ports overlap never both start
//   subnet      10.88.S.0/24, S = the first slot mod 256: the address space
//               a namespace of this run may use
//   netns_name  "cut-" + tag, and nft_table the same: refused if present
// The NQN prefix, the work directory and the NVMe devices (resolved from
// the subsystem NQN at each use, never kept by index) are the run's too.

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	tr "github.com/pingqiu/sw-test-runner"
)

var runTagRe = regexp.MustCompile(`^[a-z0-9]{1,32}$`)

// runPlan computes the vars of one run.
func runPlan(portBase, volumes int, tag, workPrefix, nqnBase string) (map[string]string, error) {
	if !runTagRe.MatchString(tag) {
		return nil, fmt.Errorf("run tag %q is not [a-z0-9]{1,32}", tag)
	}
	if volumes < 1 {
		return nil, fmt.Errorf("no volumes")
	}
	block := 10*volumes + 8
	if portBase < 1024 || block > 10000 || portBase+10002 > 65535 {
		return nil, fmt.Errorf("port_base %d with %d volumes: the run needs %d..%d and %d..%d", portBase, volumes,
			portBase, portBase+block-1, portBase+10000, portBase+10002)
	}
	if !strings.HasPrefix(workPrefix, "/") || !strings.HasPrefix(nqnBase, "nqn.") {
		return nil, fmt.Errorf("work_prefix %q must be absolute and nqn_base %q an NQN", workPrefix, nqnBase)
	}
	p := func(k int) string { return strconv.Itoa(portBase + k) }
	slots, listeners := runSlots(portBase, block), runListeners(portBase, volumes)
	return map[string]string{
		"listeners":        strings.Join(listeners, " "),
		"slots":            strings.Join(slots, " "),
		"subnet":           fmt.Sprintf("10.88.%d.0/24", (portBase/slotPorts)%256),
		"netns_name":       "cut-" + tag,
		"nft_table":        "cut-" + tag,
		"run_tag":          tag,
		"work":             workPrefix + tag,
		"nqn_prefix":       nqnBase + tag + "-",
		"weed_master_port": p(0), "weed_volume_port": p(1), "weed_filer_port": p(2), "master_port": p(3),
		"holder_base_port":      p(0),
		"weed_master_grpc_port": p(10000), "weed_volume_grpc_port": p(10001), "weed_filer_grpc_port": p(10002),
	}, nil
}

func v3RunPlan(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	pb, err := strconv.Atoi(strings.TrimSpace(act.Params["port_base"]))
	if err != nil {
		return nil, fmt.Errorf("v3_run_plan: port_base: %w", err)
	}
	tag := act.Params["run_tag"]
	if tag == "" {
		tag = strings.ReplaceAll(actx.Vars["run_id"], "-", "")
	}
	wp, nb := act.Params["work_prefix"], act.Params["nqn_base"]
	if wp == "" {
		wp = "/root/m1-run-"
	}
	if nb == "" {
		nb = "nqn.2026-11.io.seaweedfs:op-"
	}
	vars, err := runPlan(pb, len(strings.Fields(act.Params["volumes"])), tag, wp, nb)
	if err != nil {
		return nil, fmt.Errorf("v3_run_plan: %w", err)
	}
	if cut := strings.Fields(act.Params["cut_volumes"]); len(cut) > 0 {
		if err := cutPlan(vars, pb, strings.Fields(act.Params["volumes"]), cut); err != nil {
			return nil, fmt.Errorf("v3_run_plan: %w", err)
		}
	}
	for k := range vars {
		if actx.Vars[k] != "" && actx.Vars[k] != vars[k] {
			return nil, fmt.Errorf("v3_run_plan: %s is already set (%q): it comes from port_base and the run tag only", k, actx.Vars[k])
		}
	}
	for k, v := range vars {
		actx.Vars[k] = v
	}
	actx.Log("  v3_run_plan: tag %s, work %s, ports %s..%d and %s..%s", tag, vars["work"], vars["weed_master_port"],
		pb+10*len(strings.Fields(act.Params["volumes"]))+7, vars["weed_master_grpc_port"], vars["weed_filer_grpc_port"])
	return map[string]string{"value": tag}, nil
}

// cutPlan adds the T8 topology to a run's vars (param cut_volumes: the
// volumes whose first host, host 0, lives in the run's network namespace
// netns_name; DAG F4). From the run's slot S (the subnet's):
//
//	cut_root_addr  10.88.S.1, the root end of the veth: blockmaster and weed
//	               listen here, so the namespace reaches them through the
//	               link a cut drops, and the root's holders as well
//	cut_ns_addr    10.88.S.2, the namespace's end: host 0's data and ctrl
//	veth_root, veth_ns  cv<S>r and cv<S>n, the pair's names (15 bytes max)
//	cut_listeners  the listeners that exist only once the namespace is up:
//	               the daemons on cut_root_addr (root namespace), host 0's
//	               data and ctrl on cut_ns_addr and its status and NVMe on
//	               the namespace's loopback (namespace netns_name)
//
// listeners keeps only the rows bound in the root namespace on 127.0.0.1
// before the namespace exists: every other host's.
func cutPlan(vars map[string]string, portBase int, pool, cut []string) error {
	slot := (portBase / slotPorts) % 256
	root, ns, netns := fmt.Sprintf("10.88.%d.1", slot), fmt.Sprintf("10.88.%d.2", slot), vars["netns_name"]
	index := map[string]int{}
	for i, n := range pool {
		index[n] = i
	}
	isCut := map[int]bool{}
	for _, n := range cut {
		i, ok := index[n]
		if !ok {
			return fmt.Errorf("cut volume %q is not in volumes", n)
		}
		isCut[i] = true
	}
	row := func(n, addr string, port int) string { return n + "/" + addr + "/" + strconv.Itoa(port) }
	var keep, later []string
	for _, k := range []int{0, 1, 2, 3, 10000, 10001, 10002} {
		later = append(later, row("-", root, portBase+k))
	}
	for i := range pool {
		for k := 0; k < 8; k++ {
			port := portBase + (i+1)*10 + k
			switch {
			case !isCut[i] || k >= 4: // another volume, or the move target (host 1): the root
				keep = append(keep, row("-", "127.0.0.1", port))
			case k < 2: // host 0's data and ctrl, on the namespace's address
				later = append(later, row(netns, ns, port))
			default: // host 0's status and NVMe, on the namespace's loopback
				later = append(later, row(netns, "127.0.0.1", port))
			}
		}
	}
	vars["listeners"], vars["cut_listeners"] = strings.Join(keep, " "), strings.Join(later, " ")
	// The cut's ports (m0-own.sh cut): the root's servers host 0 dials
	// (blockmaster, weed and their gRPC ports), host 0's data and ctrl that
	// the master dials, and the probe's port (blockmaster's).
	var server, host []string
	for _, k := range []int{0, 1, 2, 3, 10000, 10001, 10002} {
		server = append(server, strconv.Itoa(portBase+k))
	}
	for i := range pool {
		if isCut[i] {
			host = append(host, strconv.Itoa(portBase+(i+1)*10), strconv.Itoa(portBase+(i+1)*10+1))
		}
	}
	vars["cut_server_ports"], vars["cut_host_ports"], vars["cut_probe_port"] = strings.Join(server, ","), strings.Join(host, ","), strconv.Itoa(portBase+3)
	vars["cut_root_addr"], vars["cut_ns_addr"] = root, ns
	vars["veth_root"], vars["veth_ns"] = fmt.Sprintf("cv%dr", slot), fmt.Sprintf("cv%dn", slot)
	vars["cut_volumes"] = strings.Join(cut, " ")
	// host 0's server of each cut volume (specVolumes: a-<name>), for the
	// cut's record: the checkers place a write on host 0 by its volume's start.
	servers := make([]string, len(cut))
	for i, n := range cut {
		servers[i] = "a-" + n
	}
	vars["cut_servers"] = strings.Join(servers, " ")
	return nil
}

// slotPorts is the size of the slot a run claims: runs are given port_base
// values at least this far apart (scenarios/v3block/m2-faults.yaml).
const slotPorts = 1000

// runSlots lists the slots the run's ports touch: its block [P, P+block) and
// its gRPC ports [P+10000, P+10002].
func runSlots(portBase, block int) []string {
	seen, out := map[int]bool{}, []string{}
	for _, r := range [][2]int{{portBase, portBase + block - 1}, {portBase + 10000, portBase + 10002}} {
		for s := r[0] / slotPorts; s <= r[1]/slotPorts; s++ {
			if !seen[s] {
				seen[s] = true
				out = append(out, strconv.Itoa(s))
			}
		}
	}
	return out
}

// runListeners lists every listener of the run as NAMESPACE/ADDRESS/PORT
// (namespace "-": the root): weed master, volume and filer and their gRPC
// ports, blockmaster, and for each volume its two hosts' data, ctrl,
// status and NVMe listeners (the layout of specVolumes).
func runListeners(portBase, volumes int) []string {
	l := func(port int) string { return "-/127.0.0.1/" + strconv.Itoa(port) }
	out := []string{l(portBase), l(portBase + 1), l(portBase + 2), l(portBase + 3),
		l(portBase + 10000), l(portBase + 10001), l(portBase + 10002)}
	for i := 0; i < volumes; i++ {
		for k := 0; k < 8; k++ {
			out = append(out, l(portBase+(i+1)*10+k))
		}
	}
	return out
}

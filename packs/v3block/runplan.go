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
//   spares       a count (default 0): that many spare volume names, set as
//                var spare_volumes (f001, f002, ... three digits), which the
//                cluster spec declares too (after the generator's pool) and
//                the generator takes as fresh names (v3_gen_run spares); the
//                block and the listeners hold volumes and spares together,
//                so volumes + spares is at most 999
//   listen_volumes  the volumes of volumes whose holders will listen (default:
//                all of them): listeners holds the daemons' rows and these
//                volumes' only, each at its index in volumes. A declared-only
//                volume never starts a holder and its ports lie in the claimed
//                slots, so it needs no bind test; and the rows of 999 volumes
//                (about 144 KB) are above the kernel's 128 KiB bound on one
//                argument or environment string (MAX_ARG_STRLEN), so a
//                preflight given them could not start
//   run_tag      the run's tag, [a-z0-9]{1,32}; empty: the run id with its
//                dashes removed
//   work_prefix  the work directory is work_prefix + tag (default /root/m1-run-)
//   nqn_base     the NQN prefix is nqn_base + tag + "-"
//                (default nqn.2026-11.io.seaweedfs:op-)
//
// Ports, P = port_base, n = len(volumes) + spares:
//   P+0 weed master    P+1 weed volume    P+2 weed filer    P+3 blockmaster
//   P+4 (cut_volumes only) the TCP relay to blockmaster on the veth's root end
//   P+5 (cut_groups 2 only) group B's relay (groupPlan)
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
	"slices"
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
	spares, err := spareVolumes(strings.Fields(act.Params["volumes"]), act.Params["spares"])
	if err != nil {
		return nil, fmt.Errorf("v3_run_plan: %w", err)
	}
	n := len(strings.Fields(act.Params["volumes"])) + len(spares)
	vars, err := runPlan(pb, n, tag, wp, nb)
	if err != nil {
		return nil, fmt.Errorf("v3_run_plan: %w", err)
	}
	if len(spares) > 0 {
		vars["spare_volumes"] = strings.Join(spares, " ")
	}
	if listen, ok := act.Params["listen_volumes"]; ok {
		if len(strings.Fields(act.Params["cut_volumes"])) > 0 {
			return nil, fmt.Errorf("v3_run_plan: listen_volumes with cut_volumes: the cut topology lists its own listeners")
		}
		if len(spares) > 0 {
			return nil, fmt.Errorf("v3_run_plan: listen_volumes with spares: a spare's holder starts during the run and listens too")
		}
		rows, err := listenRows(pb, strings.Fields(act.Params["volumes"]), strings.Fields(listen))
		if err != nil {
			return nil, fmt.Errorf("v3_run_plan: %w", err)
		}
		vars["listeners"] = strings.Join(rows, " ")
	}
	if cut := strings.Fields(act.Params["cut_volumes"]); len(cut) > 0 {
		if err := cutPlan(vars, pb, strings.Fields(act.Params["volumes"]), cut); err != nil {
			return nil, fmt.Errorf("v3_run_plan: %w", err)
		}
		off, err := cutRelayOff(act.Params["cut_relay"])
		if err != nil {
			return nil, fmt.Errorf("v3_run_plan: %w", err)
		}
		if off {
			noRelayPlan(vars, pb)
		}
		switch g := act.Params["cut_groups"]; {
		case g == "":
		case g != "2":
			return nil, fmt.Errorf("v3_run_plan: cut_groups %q: 2 (groups A and B) or empty", g)
		case off:
			return nil, fmt.Errorf("v3_run_plan: cut_groups with cut_relay false: each group dials blockmaster through its own relay")
		default:
			if err := groupPlan(vars, pb, strings.Fields(act.Params["volumes"]), cut); err != nil {
				return nil, fmt.Errorf("v3_run_plan: %w", err)
			}
		}
	} else if act.Params["cut_groups"] != "" {
		return nil, fmt.Errorf("v3_run_plan: cut_groups without cut_volumes: the groups split host 0's volumes")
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
		pb+10*n+7, vars["weed_master_grpc_port"], vars["weed_filer_grpc_port"])
	return map[string]string{"value": tag}, nil
}

// maxVolumes is the most volumes a run's block holds (10n+8 <= 10000).
const maxVolumes = 999

// spareVolumes names the run's spares: count (empty: none) names f001..,
// none of them one of volumes, and volumes and spares together at most
// maxVolumes.
func spareVolumes(volumes []string, count string) ([]string, error) {
	if strings.TrimSpace(count) == "" {
		return nil, nil
	}
	k, err := strconv.Atoi(strings.TrimSpace(count))
	if err != nil || k < 0 || len(volumes)+k > maxVolumes {
		return nil, fmt.Errorf("spares %q: a count from 0 to %d (with %d volumes, at most %d in all)", count, maxVolumes-len(volumes), len(volumes), maxVolumes)
	}
	var out []string
	for i := 1; i <= k; i++ {
		n := fmt.Sprintf("f%03d", i)
		if slices.Contains(volumes, n) {
			return nil, fmt.Errorf("spare %s is one of volumes", n)
		}
		out = append(out, n)
	}
	return out, nil
}

// cutPlan adds the T8 topology to a run's vars (param cut_volumes: the
// volumes whose first host, host 0, lives in the run's network namespace
// netns_name; DAG F4). From the run's slot S (the subnet's):
//
//	cut_root_addr  10.88.S.1, the root end of the veth: weed and the relay
//	               listen here, so the namespace reaches them through the
//	               link a cut drops, and the root's holders reach weed there
//	cut_relay_port P+4: the run's TCP relay (scenarios/v3block/tcp-relay.py,
//	               launched by m0-own.sh spawn) on cut_root_addr, to
//	               blockmaster on 127.0.0.1:P+3 (blockmaster refuses a
//	               non-loopback listener without mutual TLS); single-host
//	               runs only, a two-host run needs mutual TLS instead
//	cut_master     cut_root_addr:cut_relay_port, the master address host 0's
//	               holders dial (v3_op_spec cut_master)
//	cut_ns_addr    10.88.S.2, the namespace's end: host 0's data, ctrl, NVMe
//	veth_root, veth_ns  cv<S>r and cv<S>n, the pair's names (15 bytes max)
//	cut_listeners  the listeners that exist only once the namespace is up:
//	               weed and the relay on cut_root_addr (root namespace),
//	               host 0's data, ctrl and NVMe on cut_ns_addr and its
//	               status on the namespace's loopback (namespace netns_name)
//
// listeners keeps only the rows bound in the root namespace on 127.0.0.1
// before the namespace exists: blockmaster's and every other host's.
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
	// blockmaster stays on the root's loopback: it refuses a non-loopback
	// listener without mutual TLS (cmd/blockmaster/main.go:197,
	// core/host/master/journal_isolation.go:175-190). Host 0 reaches it
	// through the run's TCP relay (scenarios/v3block/tcp-relay.py) on the
	// veth's root end, port P+4 (a free port of the slot). weed accepts a
	// non-loopback listener and stays on the root end.
	relay := portBase + 4
	keep := []string{row("-", "127.0.0.1", portBase+3)}
	var later []string
	for _, k := range []int{0, 1, 2, 10000, 10001, 10002} {
		later = append(later, row("-", root, portBase+k))
	}
	later = append(later, row("-", root, relay))
	for i := range pool {
		for k := 0; k < 8; k++ {
			port := portBase + (i+1)*10 + k
			switch {
			case !isCut[i] || k >= 4: // another volume, or the move target (host 1): the root
				keep = append(keep, row("-", "127.0.0.1", port))
			case k != 2: // host 0's data, ctrl and NVMe, on the namespace's address
				later = append(later, row(netns, ns, port))
			default: // host 0's status, on the namespace's loopback
				later = append(later, row(netns, "127.0.0.1", port))
			}
		}
	}
	vars["listeners"], vars["cut_listeners"] = strings.Join(keep, " "), strings.Join(later, " ")
	// The cut's ports (m0-own.sh cut, which drops by port, never by
	// address): the root's servers host 0 dials (the relay to blockmaster,
	// weed and its gRPC ports), host 0's data and ctrl that the master
	// dials, and the probe's port (the relay's). Never host 0's NVMe or
	// status port.
	var server, host []string
	for _, k := range []int{0, 1, 2, 4, 10000, 10001, 10002} {
		server = append(server, strconv.Itoa(portBase+k))
	}
	for i := range pool {
		if isCut[i] {
			host = append(host, strconv.Itoa(portBase+(i+1)*10), strconv.Itoa(portBase+(i+1)*10+1))
		}
	}
	vars["cut_server_ports"], vars["cut_host_ports"], vars["cut_probe_port"] = strings.Join(server, ","), strings.Join(host, ","), strconv.Itoa(relay)
	vars["cut_root_addr"], vars["cut_ns_addr"] = root, ns
	// The relay (cut_relay_port on the root end, to blockmaster on the
	// root's loopback) and the master address host 0's holders dial.
	vars["cut_relay_port"], vars["cut_master"] = strconv.Itoa(relay), root+":"+strconv.Itoa(relay)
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

// groupPlan splits the T8 topology into two groups for the failover cell
// (L-6; v3_run_plan cut_groups 2, opt-in: without it the plan is cutPlan's
// alone). Host 0's holders (cut_volumes, in order) halve into group A (the
// first K) and group B (the last K), K = N/4 of the N volumes, so the other
// N/2 are bystanders on the root. Each group dials blockmaster through its
// own relay on the veth's root end: group A the run's relay (P+4), group B
// a second one (P+5, a free port of the slot). Per group G (a, b):
//
//	cut_group_G         its volumes
//	cut_master_G        cut_root_addr:its relay port (v3_op_spec)
//	cut_server_ports_G  its relay port only: the group's cut drops its link
//	                    to blockmaster and nothing else (weed and the filer
//	                    stay reachable: the declared DEVIATION)
//	cut_host_ports_G    its holders' data and ctrl ports
//	cut_probe_port_G    its relay port (the probe that proves its cut)
//
// and cut_relay_port_b, group B's relay port (group A's is cut_relay_port).
// Relay B's listener joins cut_listeners and its port cut_server_ports (a
// whole-host cut drops both relays). Refused unless cut_volumes is half of
// volumes, an even count, each volume and each cut volume named once and
// every cut volume one of volumes (the groups never overlap: a holder in
// both would dial relay B and be cut with group A).
func groupPlan(vars map[string]string, portBase int, pool, cut []string) error {
	if len(cut)%2 != 0 || 2*len(cut) != len(pool) {
		return fmt.Errorf("cut_groups 2 with %d cut volumes of %d: two groups of K = N/4 need cut_volumes to be half of volumes, an even count", len(cut), len(pool))
	}
	index := map[string]int{}
	for i, n := range pool {
		if _, dup := index[n]; dup {
			return fmt.Errorf("cut_groups 2: volume %q is named twice in volumes", n)
		}
		index[n] = i
	}
	inCut := map[string]bool{}
	for _, n := range cut {
		if _, ok := index[n]; !ok {
			return fmt.Errorf("cut_groups 2: cut volume %q is not in volumes", n)
		}
		if inCut[n] {
			return fmt.Errorf("cut_groups 2: cut volume %q is named twice in cut_volumes: groups A and B must not overlap", n)
		}
		inCut[n] = true
	}
	root, k := vars["cut_root_addr"], len(cut)/2
	for _, g := range []struct {
		name  string
		vols  []string
		relay int
	}{{"a", cut[:k], portBase + 4}, {"b", cut[k:], portBase + 5}} {
		var host []string
		for _, n := range g.vols {
			i := index[n]
			host = append(host, strconv.Itoa(portBase+(i+1)*10), strconv.Itoa(portBase+(i+1)*10+1))
		}
		r := strconv.Itoa(g.relay)
		vars["cut_group_"+g.name], vars["cut_master_"+g.name] = strings.Join(g.vols, " "), root+":"+r
		vars["cut_server_ports_"+g.name], vars["cut_host_ports_"+g.name], vars["cut_probe_port_"+g.name] = r, strings.Join(host, ","), r
	}
	b := strconv.Itoa(portBase + 5)
	vars["cut_relay_port_b"] = b
	vars["cut_listeners"] += " -/" + root + "/" + b
	vars["cut_server_ports"] += "," + b
	return nil
}

// noRelayPlan is the T8 topology without the relay (v3_run_plan cut_relay
// false): blockmaster under mutual TLS listens on the veth's root end
// itself, port P+3 (with the four TLS flags it may listen off loopback:
// docs/operator-guide.md:56-61), and host 0 dials it there. So its
// listener row moves from the root's loopback to cut_root_addr (bound once
// the namespace is up), the relay's row and cut_relay_port go, the cut
// drops the master's port in place of the relay's, its probe dials the
// master's port, and cut_master is cut_root_addr:P+3. Every other value is
// cutPlan's.
func noRelayPlan(vars map[string]string, portBase int) {
	root, master, relay := vars["cut_root_addr"], strconv.Itoa(portBase+3), strconv.Itoa(portBase+4)
	var keep, later []string
	for _, r := range strings.Fields(vars["listeners"]) {
		if r != "-/127.0.0.1/"+master {
			keep = append(keep, r)
		}
	}
	for _, r := range strings.Fields(vars["cut_listeners"]) {
		if r != "-/"+root+"/"+relay {
			later = append(later, r)
		}
	}
	later = append([]string{"-/" + root + "/" + master}, later...)
	ports := strings.Split(vars["cut_server_ports"], ",")
	for i, p := range ports {
		if p == relay {
			ports[i] = master
		}
	}
	vars["listeners"], vars["cut_listeners"] = strings.Join(keep, " "), strings.Join(later, " ")
	vars["cut_server_ports"], vars["cut_probe_port"], vars["cut_master"] = strings.Join(ports, ","), master, root+":"+master
	delete(vars, "cut_relay_port")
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

// listenRows is runListeners of the daemons and of the listen volumes
// only, each volume's rows at its index in volumes; a listen volume that is
// not one of volumes, or named twice, is refused.
func listenRows(portBase int, volumes, listen []string) ([]string, error) {
	if len(listen) == 0 {
		return nil, fmt.Errorf("listen_volumes is empty")
	}
	index := map[string]int{}
	for i, n := range volumes {
		index[n] = i
	}
	all := runListeners(portBase, len(volumes))
	rows := append([]string{}, all[:7]...)
	seen := map[string]bool{}
	for _, n := range listen {
		i, ok := index[n]
		if !ok || seen[n] {
			return nil, fmt.Errorf("listen volume %q is not one of volumes, or named twice", n)
		}
		seen[n] = true
		rows = append(rows, all[7+8*i:7+8*i+8]...)
	}
	return rows, nil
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

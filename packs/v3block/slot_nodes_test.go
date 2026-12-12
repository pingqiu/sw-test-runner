package v3block

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

// slotSpecCtx runs v3_op_spec for w1 and w2 on a scenario with nodes h1,
// h2 and h3 (the master's), with the extra params given, every command
// answered 0 by a node that records them.
func slotSpecCtx(t *testing.T, extra map[string]string) (*tr.ActionContext, *argLimitNode, error) {
	t.Helper()
	node := &argLimitNode{}
	old := opNode
	opNode = func(*tr.ActionContext, string) (runner, error) { return node, nil }
	t.Cleanup(func() { opNode = old })
	h, err := tr.OpenHistory(filepath.Join(t.TempDir(), "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...any) {},
		Nodes: map[string]tr.NodeRunner{"h1": nil, "h2": nil, "h3": nil}}
	// The spec is written for real on Linux (argLimitNode runs bash): a
	// path of the test's own.
	spec := filepath.ToSlash(filepath.Join(t.TempDir(), "spec", "cluster-spec.yaml"))
	params := map[string]string{"volumes": "w1 w2", "spec_path": spec}
	maps.Copy(params, extra)
	_, err = v3OpSpec(context.Background(), actx, tr.Action{Node: "h3", Params: params})
	return actx, node, err
}

// slot_nodes and slot_addrs put slot a of every volume on one node and
// address and slot b on another: the cluster spec registers each host at
// its node's address, and the volume's state names each host's node.
func TestSpecPutsTheTwoSlotsOnTwoNodes(t *testing.T) {
	actx, _, err := slotSpecCtx(t, map[string]string{"slot_nodes": "h1 h2", "slot_addrs": "10.0.0.1 10.0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"w1", "w2"} {
		v, err := loadVolume(actx, name)
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range []struct{ node, addr string }{{"h1", "10.0.0.1:"}, {"h2", "10.0.0.2:"}} {
			h := v.Hosts[i]
			if h.Node != want.node {
				t.Fatalf("%s slot %d: node %q, want %q", name, i, h.Node, want.node)
			}
			for _, a := range []string{h.Data, h.Ctrl} {
				if !strings.HasPrefix(a, want.addr) {
					t.Fatalf("%s slot %d: endpoint %q not on %s", name, i, a, want.addr)
				}
			}
			// Status and NVMe stay on the node's loopback: the holder
			// refuses an external bind of either without a flag.
			for _, a := range []string{h.Status, h.NVMe} {
				if !strings.HasPrefix(a, "127.0.0.1:") {
					t.Fatalf("%s slot %d: node-local endpoint %q off loopback", name, i, a)
				}
			}
		}
	}
	// The ports are the ones a one-host spec uses: only the address moves.
	one, _, err := slotSpecCtx(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := loadVolume(actx, "w2")
	o, _ := loadVolume(one, "w2")
	for i := range v.Hosts {
		if portOf(v.Hosts[i].Data) != portOf(o.Hosts[i].Data) || portOf(v.Hosts[i].NVMe) != portOf(o.Hosts[i].NVMe) {
			t.Fatalf("slot %d ports %s/%s, one-host %s/%s", i, v.Hosts[i].Data, v.Hosts[i].NVMe, o.Hosts[i].Data, o.Hosts[i].NVMe)
		}
	}
	if spec := specText([]*opVolume{v}); !strings.Contains(spec, "data_addr: 10.0.0.2:") || !strings.Contains(spec, "data_addr: 10.0.0.1:") {
		t.Fatalf("spec does not register both nodes' addresses:\n%s", spec)
	}
}

// Without slot params the spec and every volume's state are what they were:
// endpoints on 127.0.0.1 and no node in the state's JSON.
func TestSpecWithoutSlotNodesIsUnchanged(t *testing.T) {
	actx, _, err := slotSpecCtx(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"w1", "w2"} {
		raw := actx.Vars[volVar(name)]
		if strings.Contains(raw, `"node"`) {
			t.Fatalf("%s state names a node: %s", name, raw)
		}
		var v opVolume
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatal(err)
		}
		for _, h := range v.Hosts {
			for _, a := range []string{h.Data, h.Ctrl, h.Status, h.NVMe} {
				if !strings.HasPrefix(a, "127.0.0.1:") {
					t.Fatalf("%s endpoint %q", name, a)
				}
			}
		}
	}
}

// v3_op_spec refuses slot params it cannot honour.
func TestSpecRefusesBadSlotNodes(t *testing.T) {
	for name, extra := range map[string]map[string]string{
		"one slot":           {"slot_nodes": "h1", "slot_addrs": "10.0.0.1"},
		"nodes without addr": {"slot_nodes": "h1 h2"},
		"unknown node":       {"slot_nodes": "h1 h9", "slot_addrs": "10.0.0.1 10.0.0.2"},
		"same node twice":    {"slot_nodes": "h1 h1", "slot_addrs": "10.0.0.1 10.0.0.2"},
		"same address twice": {"slot_nodes": "h1 h2", "slot_addrs": "10.0.0.1 10.0.0.1"},
		"loopback address":   {"slot_nodes": "h1 h2", "slot_addrs": "127.0.0.1 10.0.0.2"},
		"not an address":     {"slot_nodes": "h1 h2", "slot_addrs": "10.0.0.1 host-b"},
		"with a netns cut": {"slot_nodes": "h1 h2", "slot_addrs": "10.0.0.1 10.0.0.2",
			"cut_volumes": "w1", "cut_netns": "ns0", "cut_addr": "10.9.0.2", "cut_master": "10.9.0.1:9180"},
	} {
		if _, _, err := slotSpecCtx(t, extra); err == nil {
			t.Errorf("%s: v3_op_spec accepted %v", name, extra)
		}
	}
}

// The volume's actions run on the node of the host they address: an attach
// on its host param's slot, a holder kill on its volume's current slot, any
// other action on the volume's current slot; without slot nodes, where the
// step says. Through the registered handlers (driven), so the routing is
// the one a scenario runs.
func TestDrivenActionsRunOnTheSlotsNode(t *testing.T) {
	actx, _, err := slotSpecCtx(t, map[string]string{"slot_nodes": "h1 h2", "slot_addrs": "10.0.0.1 10.0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	// Every node the declared executor resolves is refused: the action
	// stops before it runs anything, and the name it asked for is the
	// routing under test.
	opNode = func(_ *tr.ActionContext, name string) (runner, error) {
		mu.Lock()
		asked = append(asked, name)
		mu.Unlock()
		return nil, errNodeAsked
	}
	ask := func(action string, params map[string]string) string {
		mu.Lock()
		asked = nil
		mu.Unlock()
		h := driven
		if action == "v3_op_restart" {
			h = func(string) tr.ActionHandlerFunc { return v3OpRestart }
		}
		_, _ = h(action)(context.Background(), actx, tr.Action{Action: action, Node: "h3", Params: params})
		mu.Lock()
		defer mu.Unlock()
		if len(asked) == 0 {
			t.Fatalf("%s %v: no node asked for", action, params)
		}
		return asked[0]
	}
	cases := []struct {
		action string
		params map[string]string
		want   string
	}{
		{"v3_op_attach", map[string]string{"volume": "w1", "host": "1"}, "h2"},
		{"v3_op_attach", map[string]string{"volume": "w1", "host": "0"}, "h1"},
		{"v3_op_stop", map[string]string{"volume": "w1"}, "h1"},
		{"v3_op_move", map[string]string{"volume": "w1"}, "h1"},
		{"v3_op_kill", map[string]string{"process": "blockvolume:1"}, "h1"},
		{"v3_op_kill", map[string]string{"process": "blockmaster"}, "h3"},
	}
	for _, c := range cases {
		if got := ask(c.action, c.params); got != c.want {
			t.Errorf("%s %v: ran on %q, want %q", c.action, c.params, got, c.want)
		}
	}
	// After a move the volume's current host is slot b: its actions and its
	// holder's kill run on h2.
	v, _ := loadVolume(actx, "w2")
	v.Cur = 1
	saveVolume(actx, v)
	if got := ask("v3_op_stop", map[string]string{"volume": "w2"}); got != "h2" {
		t.Errorf("stop of a volume held on slot b ran on %q, want h2", got)
	}
	if got := ask("v3_op_kill", map[string]string{"process": "blockvolume:1"}); got != "h2" {
		t.Errorf("kill of a holder on slot b ran on %q, want h2", got)
	}
	// A param is read as the action reads it: host and process are not
	// vars params, so a run var of that name is not the step's. With w1
	// on slot a and a stale run var host=1, the attach renders slot a's
	// argv and so must run on h1; a kill without a process param names
	// no holder and runs where its step says.
	actx.Vars["host"], actx.Vars["process"] = "1", "blockvolume:1"
	if got := ask("v3_op_attach", map[string]string{"volume": "w1"}); got != "h1" {
		t.Errorf("attach with a stale run var host=1 ran on %q, want h1 (the slot it renders)", got)
	}
	if got := ask("v3_op_kill", map[string]string{}); got != "h3" {
		t.Errorf("kill without a process param, a stale run var process, ran on %q, want the step's h3", got)
	}
	delete(actx.Vars, "host")
	delete(actx.Vars, "process")
	// v3_op_kill declares process, not volume: a run var volume naming
	// another volume's slot is no param of it. Explicit blockmaster runs
	// where its step says; explicit blockvolume:1 (w2, now on slot b) on h2.
	actx.Vars["volume"] = "w1"
	if got := ask("v3_op_kill", map[string]string{"process": "blockmaster"}); got != "h3" {
		t.Errorf("kill blockmaster with a run var volume=w1 ran on %q, want the step's h3", got)
	}
	if got := ask("v3_op_kill", map[string]string{"process": "blockvolume:1"}); got != "h2" {
		t.Errorf("kill blockvolume:1 with a run var volume=w1 ran on %q, want h2 (w2's slot)", got)
	}
	delete(actx.Vars, "volume")
	// A holder restart (v3_op_restart, through v3_op_restart_holder) runs on
	// its holder's slot node.
	if got := ask("v3_op_restart", map[string]string{"process": "blockvolume:1"}); got != "h2" {
		t.Errorf("restart of a holder on slot b ran on %q, want h2", got)
	}
	// Without slot nodes: the step's node.
	one, _, err := slotSpecCtx(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	opNode = func(_ *tr.ActionContext, name string) (runner, error) {
		mu.Lock()
		asked = append(asked, name)
		mu.Unlock()
		return nil, errNodeAsked
	}
	actx = one
	if got := ask("v3_op_attach", map[string]string{"volume": "w1", "host": "1"}); got != "h3" {
		t.Errorf("one-host attach ran on %q, want the step's h3", got)
	}
}

// The attach a two-node run launches, rendered: on the slot's node, data
// and ctrl on the slot's address, status and NVMe on its loopback with no
// external-bind flag, and the guest connect to that loopback.
func TestTwoNodeAttachRendersLoopbackNodeSurfaces(t *testing.T) {
	nodes := map[string]*eqNode{}
	for _, n := range []string{"h1", "h2", "h3"} {
		nodes[n] = &eqNode{rules: attachRules(map[string][]eqAnswer{"ss -Hltnp": {{}, {out: strings.NewReplacer("20012", "20016", "20013", "20017").Replace(ownListeners)}}})}
		nodes[n].n = make([]int, len(nodes[n].rules))
	}
	old := opNode
	opNode = func(_ *tr.ActionContext, name string) (runner, error) {
		n := nodes[name]
		if n == nil {
			return nil, fmt.Errorf("node %q", name)
		}
		return &declared.SimHost{Inner: n}, nil
	}
	t.Cleanup(func() { opNode = old })
	h, err := tr.OpenHistory(filepath.Join(t.TempDir(), "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	vars := eqBaseVars()
	vars["guest_connect_variant"] = "csi_plain"
	actx := &tr.ActionContext{History: h, Vars: vars, Log: func(string, ...any) {},
		Nodes: map[string]tr.NodeRunner{"h1": nil, "h2": nil, "h3": nil}}
	vs := eqVolumes()
	if err := placeOnNodes(vs, []string{"h1", "h2"}, []string{"10.0.0.1", "10.0.0.2"}, map[string]bool{"h1": true, "h2": true, "h3": true}); err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		saveVolume(actx, v)
	}
	out, err := driven("v3_op_attach")(context.Background(), actx, tr.Action{Action: "v3_op_attach", Node: "h3", Params: map[string]string{"volume": "v1", "host": "1"}})
	if err != nil {
		t.Fatalf("attach: %v %v", out, err)
	}
	if len(nodes["h1"].calls) != 0 || len(nodes["h3"].calls) != 0 {
		t.Fatalf("commands off the slot's node: h1 %q, h3 %q", nodes["h1"].calls, nodes["h3"].calls)
	}
	var launch, connect string
	for _, c := range nodes["h2"].calls {
		if strings.Contains(c, "setsid") {
			launch = c
		}
		if strings.Contains(c, "nvme-fabrics") {
			connect = c
		}
	}
	for _, want := range []string{"--data-addr 10.0.0.2:20014", "--ctrl-addr 10.0.0.2:20015", "--status-addr 127.0.0.1:20016", "--nvme-listen 127.0.0.1:20017"} {
		if !strings.Contains(launch, want) {
			t.Errorf("launch lacks %q:\n%s", want, launch)
		}
	}
	if strings.Contains(launch, "allow-external") {
		t.Errorf("launch opts into an external bind:\n%s", launch)
	}
	if !strings.Contains(connect, "traddr=127.0.0.1,trsvcid=20017") {
		t.Errorf("guest connect %q, want the slot node's loopback", connect)
	}
	v, _ := loadVolume(actx, "v1")
	if v.Cur != 1 || v.PID != "5555" {
		t.Fatalf("after the attach: cur %d pid %q", v.Cur, v.PID)
	}
}

var errNodeAsked = errNodeAskedT("node asked")

type errNodeAskedT string

func (e errNodeAskedT) Error() string { return string(e) }

// hostNode, the node every Go-side reader of a holder (healthy, faults,
// holder exit, host return, maintenance wait, resource samples) looks at
// it with: the host's slot node when it has one, else the node given; an
// unknown slot node refuses every command rather than reading another
// host.
func TestHostNodeIsTheSlotsNode(t *testing.T) {
	step, slot := &eqNode{}, &eqNode{}
	old := opNode
	opNode = func(_ *tr.ActionContext, name string) (runner, error) {
		if name == "h2" {
			return slot, nil
		}
		return nil, fmt.Errorf("no node %q", name)
	}
	t.Cleanup(func() { opNode = old })
	actx := &tr.ActionContext{Vars: map[string]string{}}
	if n := hostNode(actx, step, vsHost{Status: "127.0.0.1:20012"}); n != runner(step) {
		t.Fatalf("no slot node: %T, want the node given", n)
	}
	if n := hostNode(actx, step, vsHost{Status: "127.0.0.1:20016", Node: "h2"}); n != runner(slot) {
		t.Fatalf("slot node h2: %T, want h2's", n)
	}
	n := hostNode(actx, step, vsHost{Node: "h9"})
	if _, _, _, err := n.Run(context.Background(), "true"); err == nil || len(step.calls) != 0 {
		t.Fatalf("unknown slot node: err %v, step node ran %q", err, step.calls)
	}
}

// A reader end to end: v3_op_holder_exit of a holder on slot b reads its
// exit on h2, never on the step's node.
func TestHolderExitReadsOnTheSlotsNode(t *testing.T) {
	nodes := map[string]*eqNode{"h1": {}, "h2": {}, "h3": {}}
	old := opNode
	opNode = func(_ *tr.ActionContext, name string) (runner, error) {
		if n := nodes[name]; n != nil {
			return n, nil
		}
		return nil, fmt.Errorf("node %q", name)
	}
	t.Cleanup(func() { opNode = old })
	h, err := tr.OpenHistory(filepath.Join(t.TempDir(), "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	actx := &tr.ActionContext{History: h, Vars: eqBaseVars(), Log: func(string, ...any) {},
		Nodes: map[string]tr.NodeRunner{"h1": nil, "h2": nil, "h3": nil}}
	v := startedVolume()
	v.Hosts = append(v.Hosts, vsHost{Server: "b-v1", Data: "10.0.0.2:21014", Ctrl: "10.0.0.2:21015", Status: "127.0.0.1:21016", NVMe: "127.0.0.1:21017", Node: "h2"})
	v.Hosts[0].Node = "h1"
	v.Cur = 1
	saveVolume(actx, v)
	_, _ = v3OpHolderExit(context.Background(), actx, tr.Action{Node: "h3", Params: map[string]string{"volume": "v1", "wait_seconds": "0"}})
	read := func(n string) bool {
		for _, c := range nodes[n].calls {
			if strings.Contains(c, "5001") || strings.Contains(c, ".exit") {
				return true
			}
		}
		return false
	}
	if !read("h2") || read("h1") || read("h3") {
		t.Fatalf("holder reads: h1 %v, h2 %v, h3 %v; want h2 only (h3 calls %q)", read("h1"), read("h2"), read("h3"), nodes["h3"].calls)
	}
}

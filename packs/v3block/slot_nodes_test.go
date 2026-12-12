package v3block

import (
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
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
	params := map[string]string{"volumes": "w1 w2", "spec_path": "/r/spec/cluster-spec.yaml"}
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
			for _, a := range []string{h.Data, h.Ctrl, h.Status, h.NVMe} {
				if !strings.HasPrefix(a, want.addr) {
					t.Fatalf("%s slot %d: endpoint %q not on %s", name, i, a, want.addr)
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
		_, _ = driven(action)(context.Background(), actx, tr.Action{Action: action, Node: "h3", Params: params})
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

var errNodeAsked = errNodeAskedT("node asked")

type errNodeAskedT string

func (e errNodeAskedT) Error() string { return string(e) }

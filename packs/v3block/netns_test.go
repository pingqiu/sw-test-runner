package v3block

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

// The T8 topology in the run plan (DAG F4): host 0 of each cut volume in the
// run's namespace, the daemons on the veth's root end; the listeners split
// into those bound before the namespace exists (root, loopback) and those
// that exist only with it, each listener in exactly one.
func TestCutPlanPlacesHost0InTheNamespace(t *testing.T) {
	vars, err := runPlan(21000, 2, "t8a", "/w-", "nqn.x:")
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Fields(vars["listeners"])
	if err := cutPlan(vars, 21000, []string{"v1", "v2"}, []string{"v1"}); err != nil {
		t.Fatal(err)
	}
	if vars["cut_root_addr"] != "10.88.21.1" || vars["cut_ns_addr"] != "10.88.21.2" || vars["veth_root"] != "cv21r" || vars["veth_ns"] != "cv21n" {
		t.Fatalf("addresses and links: %v", vars)
	}
	before, later := strings.Fields(vars["listeners"]), strings.Fields(vars["cut_listeners"])
	want := []string{"-/10.88.21.1/21000", "-/10.88.21.1/21001", "-/10.88.21.1/21002", "-/10.88.21.1/21003",
		"-/10.88.21.1/31000", "-/10.88.21.1/31001", "-/10.88.21.1/31002",
		"cut-t8a/10.88.21.2/21010", "cut-t8a/10.88.21.2/21011", "cut-t8a/127.0.0.1/21012", "cut-t8a/127.0.0.1/21013"}
	if strings.Join(later, " ") != strings.Join(want, " ") {
		t.Fatalf("cut listeners %v, want %v", later, want)
	}
	ports := map[string]int{}
	for _, l := range append(before, later...) {
		ports[l[strings.LastIndex(l, "/")+1:]]++
	}
	for _, l := range all {
		if p := l[strings.LastIndex(l, "/")+1:]; ports[p] != 1 {
			t.Errorf("port %s listed %d times across the two lists", p, ports[p])
		}
	}
	if len(before)+len(later) != len(all) {
		t.Errorf("%d + %d listeners, the plan has %d", len(before), len(later), len(all))
	}
	for _, l := range before {
		if !strings.HasPrefix(l, "-/127.0.0.1/") {
			t.Errorf("a listener bound before the namespace is not the root's loopback: %s", l)
		}
	}
	// Red: a cut volume outside the pool is refused.
	if err := cutPlan(map[string]string{"netns_name": "cut-x"}, 21000, []string{"v1"}, []string{"v9"}); err == nil {
		t.Fatal("a cut volume outside the pool accepted")
	}
}

// v3_op_spec's placement: host 0 of a cut volume gets the namespace, its data
// and ctrl on the namespace's address (same ports), its status and NVMe on
// the namespace's loopback; host 1 and the other volumes are unchanged; a bad
// namespace or address is refused.
func TestPlaceInNetns(t *testing.T) {
	vs, _ := specVolumes([]string{"v1", "v2"}, 21000, "nqn.x:")
	if err := placeInNetns(vs, []string{"v1"}, "cut-t8a", "10.88.21.2"); err != nil {
		t.Fatal(err)
	}
	h := vs[0].Hosts[0]
	if h.Netns != "cut-t8a" || h.Data != "10.88.21.2:21010" || h.Ctrl != "10.88.21.2:21011" || h.Status != "127.0.0.1:21012" || h.NVMe != "127.0.0.1:21013" {
		t.Fatalf("host 0: %+v", h)
	}
	if vs[0].Hosts[1].Netns != "" || vs[1].Hosts[0].Netns != "" || vs[1].Hosts[0].Data != "127.0.0.1:21020" {
		t.Fatalf("other hosts changed: %+v %+v", vs[0].Hosts[1], vs[1].Hosts[0])
	}
	for _, c := range []struct{ ns, addr string }{{"", "10.88.21.2"}, {"a b", "10.88.21.2"}, {"cut-x", "nowhere"}, {"cut-x", "::1"}} {
		vs, _ := specVolumes([]string{"v1"}, 21000, "nqn.x:")
		if err := placeInNetns(vs, []string{"v1"}, c.ns, c.addr); err == nil {
			t.Errorf("namespace %q address %q accepted", c.ns, c.addr)
		}
	}
	if err := placeInNetns(vs, []string{"v9"}, "cut-x", "10.88.21.2"); err == nil {
		t.Error("a cut volume not in the spec accepted")
	}
}

// The declared steps that address host 0's own endpoints run inside its
// namespace: a read's device scan and its I/O; the master's view (the
// observation's chunk show and workspace show) is read from the root
// namespace. Green: host 0 in the namespace; red control: the same volume in
// the root namespace runs nothing inside one.
func TestHost0StepsRunInsideTheNamespace(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	run := func(netns string) []string {
		vs := eqVolumes()
		vs[0].Hosts[0].Netns = netns
		c := eqCase{name: "read", params: map[string]string{"volume": "v1", "lbas": "7"}, vols: vs,
			rules: []eqRule{{"subsysnqn", []eqAnswer{{out: scanOne}}}, {"skip=", []eqAnswer{{out: sum + "\n"}}}}}
		r := runEq(t, blockActions.Handler("v3_op_read"), c, true)
		if r.err != nil {
			t.Fatalf("%s: %v", netns, r.err)
		}
		return r.calls
	}
	inside := run("cut-x")
	var scan, io bool
	for _, c := range inside {
		in := strings.Contains(c, "ip netns exec cut-x sh -c")
		if strings.Contains(c, "subsysnqn") {
			scan = true
			if !in {
				t.Errorf("host 0's device scan ran outside its namespace: %s", c)
			}
		}
		if strings.Contains(c, "skip=") {
			io = true
			if !in {
				t.Errorf("host 0's read ran outside its namespace: %s", c)
			}
		}
	}
	if !scan || !io {
		t.Fatalf("no scan or no read among %q", inside)
	}
	for _, c := range run("") {
		if strings.Contains(c, "ip netns exec") {
			t.Errorf("a volume in the root namespace ran a command inside one: %s", c)
		}
	}
}

// The T8 scenario builds host 0 before any daemon: the claim, the root
// preflight (the namespace absent), netns-up, the namespace's preflight, then
// the store, whose daemons listen on the veth's root end like the master;
// host 0 is placed by v3_op_spec from the same plan; every action is
// registered.
func TestT8ScenarioBuildsHost0FirstAndRegistersItsActions(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/t8-netcut.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	actions.RegisterSystemActions(r)
	RegisterPack(r)
	var order []string
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if !r.Has(a.Action) {
				t.Errorf("phase %s: action %s is not registered", p.Name, a.Action)
			}
			cmd := a.Params["cmd"]
			for _, k := range [][2]string{{" claim ", "claim"}, {" preflight ", "preflight"}, {" netns-up ", "netns-up"},
				{`spawn "$WORK" "$TOK" weed-master`, "weed-master"}, {`spawn "$WORK" "$TOK" blockmaster`, "blockmaster"}} {
				if strings.Contains(cmd, k[0]) {
					order = append(order, k[1])
				}
			}
			if a.Action == "v3_run_plan" && a.Params["cut_volumes"] != "{{ cut_volumes }}" {
				t.Errorf("v3_run_plan without cut_volumes: %v", a.Params)
			}
			if a.Action == "v3_op_spec" && (a.Params["cut_netns"] != "{{ netns_name }}" || a.Params["cut_addr"] != "{{ cut_ns_addr }}") {
				t.Errorf("v3_op_spec does not place host 0 from the plan: %v", a.Params)
			}
		}
	}
	if got := strings.Join(order, " "); got != "claim preflight netns-up preflight weed-master blockmaster" {
		t.Fatalf("order %q", got)
	}
	for _, k := range []string{"master", "filer"} {
		if !strings.HasPrefix(s.Env[k], "{{ cut_root_addr }}:") {
			t.Errorf("env %s %q is not on the veth's root end", k, s.Env[k])
		}
	}
	pool := " " + s.Env["pool"] + " "
	for _, v := range strings.Fields(s.Env["cut_volumes"]) {
		if !strings.Contains(pool, " "+v+" ") {
			t.Errorf("cut volume %s not in the pool", v)
		}
	}
}

// The cut's bounds in the T8 scenario: the barrier is checks.json's recovery
// regrant row (one number, read from there), and the fail-safe exceeds the
// longest cut plus that barrier, as m0-own.sh cut requires.
func TestT8ScenarioCutBounds(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/t8-netcut.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var checks struct {
		Recovery []struct {
			Term    string `json:"term"`
			Seconds int    `json:"seconds"`
		} `json:"recovery"`
	}
	b, err := os.ReadFile("product/checks.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &checks); err != nil {
		t.Fatal(err)
	}
	regrant := -1
	for _, r := range checks.Recovery {
		if r.Term == "regrant" {
			regrant = r.Seconds
		}
	}
	atoi := func(k string) int {
		n, err := strconv.Atoi(s.Env[k])
		if err != nil {
			t.Fatalf("env %s %q", k, s.Env[k])
		}
		return n
	}
	if regrant < 0 || atoi("regrant_seconds") != regrant {
		t.Fatalf("regrant_seconds %s, checks.json regrant %d", s.Env["regrant_seconds"], regrant)
	}
	if atoi("cut_failsafe_seconds") <= atoi("cut_max_seconds")+atoi("regrant_seconds") {
		t.Fatalf("the fail-safe %s s does not exceed the longest cut %s s plus the barrier %s s", s.Env["cut_failsafe_seconds"], s.Env["cut_max_seconds"], s.Env["regrant_seconds"])
	}
}

// The cut and the uncut decode their own answers: ok only on exit 0 with
// outcome ok and this run's table; refused on exit 2 with outcome refused;
// anything else unknown. The record names the fault (net_cut:<netns>) for C0's
// restore rule, and the cut's proof is in the result.
func TestNetCutDecodesItsAnswer(t *testing.T) {
	vars := map[string]string{"netns_name": "cut-t8a", "nft_table": "cut-t8a", "cut_root_addr": "10.88.21.1", "cut_probe_port": "21003",
		"cut_server_ports": "21000,21001", "cut_host_ports": "21010,21011", "own_script": "/r/m0-own.sh", "owner": "tok"}
	ans := func(outcome, table string, code int) eqAnswer {
		return eqAnswer{out: `{"outcome":"` + outcome + `","table":"` + table + `","at_ns":5,"failsafe_pid":9,"failsafe_seconds":300,"probe":"timeout","error":""}` + "\n", code: code}
	}
	params := map[string]string{"failsafe_seconds": "300", "max_cut_seconds": "120", "barrier_seconds": "65"}
	for _, c := range []struct {
		name string
		a    eqAnswer
		want string
	}{
		{"ok", ans("ok", "cut-t8a", 0), tr.OutcomeOK},
		{"refused", ans("refused", "cut-t8a", 2), tr.OutcomeRefused},
		{"unknown", ans("unknown", "cut-t8a", 1), tr.OutcomeUnknown},
		{"ok with another table", ans("ok", "cut-other", 0), tr.OutcomeUnknown},
		{"ok with the wrong exit", ans("ok", "cut-t8a", 1), tr.OutcomeUnknown},
		{"no answer", eqAnswer{out: "boom", code: 1}, tr.OutcomeUnknown},
	} {
		r := runEq(t, blockActions.Handler("v3_op_fault_apply_net"), eqCase{name: c.name, params: params, vars: vars,
			rules: []eqRule{{" cut ", []eqAnswer{c.a}}}}, true)
		if r.err != nil {
			t.Fatalf("%s: %v", c.name, r.err)
		}
		if r.ret["value"] != c.want {
			t.Errorf("%s: %v, want %s", c.name, r.ret, c.want)
		}
		if len(r.calls) != 1 || !strings.Contains(r.calls[0], "m0-own.sh cut /w tok cut-t8a cut-t8a 10.88.21.1 300 120 65 21003 21000,21001 21010,21011") {
			t.Errorf("%s: command %q", c.name, r.calls)
		}
		inv := r.records[0]
		if inv.Verb != "fault_apply" || inv.Op != "Env.NetCut" || inv.Args["fault_key"] != "net_cut:cut-t8a" {
			t.Errorf("%s: invocation %+v", c.name, inv)
		}
	}
	r := runEq(t, blockActions.Handler("v3_op_fault_restore_net"), eqCase{name: "uncut", vars: vars,
		rules: []eqRule{{" uncut ", []eqAnswer{ans("ok", "cut-t8a", 0)}}}}, true)
	if r.err != nil || r.ret["value"] != tr.OutcomeOK || r.records[0].Verb != "fault_restore" || r.records[0].Args["fault_key"] != "net_cut:cut-t8a" {
		t.Fatalf("uncut: %v %v %+v", r.ret, r.err, r.records)
	}
}

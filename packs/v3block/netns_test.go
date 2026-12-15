package v3block

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
	// weed on the root end, the relay (P+4) beside it; blockmaster stays on
	// the root's loopback (a row of listeners).
	want := []string{"-/10.88.21.1/21000", "-/10.88.21.1/21001", "-/10.88.21.1/21002",
		"-/10.88.21.1/31000", "-/10.88.21.1/31001", "-/10.88.21.1/31002", "-/10.88.21.1/21004",
		"cut-t8a/10.88.21.2/21010", "cut-t8a/10.88.21.2/21011", "cut-t8a/127.0.0.1/21012", "cut-t8a/10.88.21.2/21013"}
	if strings.Join(later, " ") != strings.Join(want, " ") {
		t.Fatalf("cut listeners %v, want %v", later, want)
	}
	if before[0] != "-/127.0.0.1/21003" {
		t.Fatalf("blockmaster is not on the root's loopback: %v", before)
	}
	if vars["cut_relay_port"] != "21004" || vars["cut_master"] != "10.88.21.1:21004" || vars["cut_probe_port"] != "21004" {
		t.Fatalf("the relay: port %q, host 0's master %q, the probe %q", vars["cut_relay_port"], vars["cut_master"], vars["cut_probe_port"])
	}
	// The cut drops by port: the relay's and weed's, host 0's data and
	// ctrl; never blockmaster's own port (only the relay reaches it), host
	// 0's NVMe (21013) or status (21012).
	if vars["cut_server_ports"] != "21000,21001,21002,21004,31000,31001,31002" || vars["cut_host_ports"] != "21010,21011" {
		t.Fatalf("cut ports %q / %q", vars["cut_server_ports"], vars["cut_host_ports"])
	}
	ports := map[string]int{}
	for _, l := range append(before, later...) {
		ports[l[strings.LastIndex(l, "/")+1:]]++
	}
	for _, l := range append(all, "-/10.88.21.1/21004") {
		if p := l[strings.LastIndex(l, "/")+1:]; ports[p] != 1 {
			t.Errorf("port %s listed %d times across the two lists", p, ports[p])
		}
	}
	if len(before)+len(later) != len(all)+1 {
		t.Errorf("%d + %d listeners, the plan has %d and the relay", len(before), len(later), len(all))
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
// the namespace's loopback, its NVMe on the namespace's address (the guest
// dials it from the root); host 1 and the other volumes are unchanged; a bad
// namespace or address is refused.
func TestPlaceInNetns(t *testing.T) {
	vs, _ := specVolumes([]string{"v1", "v2"}, 21000, "nqn.x:")
	if err := placeInNetns(vs, []string{"v1"}, "cut-t8a", "10.88.21.2", "10.88.21.1:21004"); err != nil {
		t.Fatal(err)
	}
	h := vs[0].Hosts[0]
	if h.Netns != "cut-t8a" || h.Data != "10.88.21.2:21010" || h.Ctrl != "10.88.21.2:21011" || h.Status != "127.0.0.1:21012" || h.NVMe != "10.88.21.2:21013" {
		t.Fatalf("host 0: %+v", h)
	}
	// Its holder dials the relay; the spec registers the relay's address
	// (the peer the master sees) beside data and ctrl.
	if h.Master != "10.88.21.1:21004" || h.Peer != "127.0.0.1:21010" {
		t.Fatalf("host 0's master %q, peer %q", h.Master, h.Peer)
	}
	if o := vs[0].Hosts[1]; o.Netns != "" || o.Master != "" || o.Peer != "" || vs[1].Hosts[0].Netns != "" || vs[1].Hosts[0].Data != "127.0.0.1:21020" || vs[1].Hosts[0].Master != "" {
		t.Fatalf("other hosts changed: %+v %+v", vs[0].Hosts[1], vs[1].Hosts[0])
	}
	for _, c := range []struct{ ns, addr, master string }{{"", "10.88.21.2", "10.88.21.1:21004"}, {"a b", "10.88.21.2", "10.88.21.1:21004"},
		{"cut-x", "nowhere", "10.88.21.1:21004"}, {"cut-x", "::1", "10.88.21.1:21004"},
		{"cut-x", "10.88.21.2", ""}, {"cut-x", "10.88.21.2", "10.88.21.1"}, {"cut-x", "10.88.21.2", "127.0.0.1:21003"}} {
		vs, _ := specVolumes([]string{"v1"}, 21000, "nqn.x:")
		if err := placeInNetns(vs, []string{"v1"}, c.ns, c.addr, c.master); err == nil {
			t.Errorf("namespace %q address %q master %q accepted", c.ns, c.addr, c.master)
		}
	}
	if err := placeInNetns(vs, []string{"v9"}, "cut-x", "10.88.21.2", "10.88.21.1:21004"); err == nil {
		t.Error("a cut volume not in the spec accepted")
	}
}

// v3_op_spec's cluster spec registers host 0 with the relay's address too
// (addr 127.0.0.1:port beside its data_addr and ctrl_addr on the
// namespace's address): through the relay its calls reach the master from
// 127.0.0.1, which the holder-host identity check compares with the
// registry's hosts. Every other node has no addr line.
func TestSpecRegistersHost0WithTheRelaysAddress(t *testing.T) {
	vs, _ := specVolumes([]string{"v1", "v2"}, 21000, "nqn.x:")
	if err := placeInNetns(vs, []string{"v1"}, "cut-t8a", "10.88.21.2", "10.88.21.1:21004"); err != nil {
		t.Fatal(err)
	}
	spec := specText(vs)
	want := "  - server_id: a-v1\n    data_addr: 10.88.21.2:21010\n    ctrl_addr: 10.88.21.2:21011\n    addr: 127.0.0.1:21010\n  - server_id: b-v1\n"
	if !strings.Contains(spec, want) {
		t.Fatalf("the spec does not register host 0 with the relay's address:\n%s", spec)
	}
	if strings.Count(spec, "\n    addr: ") != 1 {
		t.Fatalf("an addr line on another node:\n%s", spec)
	}
}

// The relay (scenarios/v3block/tcp-relay.py) copies both ways, and the
// server behind it sees the relay's own address (127.0.0.1) as the peer:
// the reason the scenario registers host 0 with that address. Its upstream
// refusing a connect closes the client's connection.
func TestTCPRelayCopiesBothWays(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python")
		}
	}
	up, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	peers := make(chan string, 4)
	go func() {
		for {
			c, err := up.Accept()
			if err != nil {
				return
			}
			peers <- c.RemoteAddr().(*net.TCPAddr).IP.String()
			go func(c net.Conn) {
				defer c.Close()
				b := make([]byte, 64)
				n, _ := c.Read(b)
				c.Write(append([]byte("echo:"), b[:n]...))
			}(c)
		}
	}()
	free := func() int {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}
	start := func(target int) (int, func()) {
		port := free()
		cmd := exec.Command(py, "-I", "../../scenarios/v3block/tcp-relay.py", "127.0.0.1", strconv.Itoa(port), "127.0.0.1", strconv.Itoa(target))
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 100; i++ {
			if c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
				c.Close()
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		return port, func() { cmd.Process.Kill(); cmd.Wait() }
	}
	port, stop := start(up.Addr().(*net.TCPAddr).Port)
	defer stop()
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(c)
	if err != nil || string(b) != "echo:hello" {
		t.Fatalf("through the relay: %q %v", b, err)
	}
	// The readiness dial above made one upstream connection too.
	for i := 0; i < 2; i++ {
		select {
		case p := <-peers:
			if p != "127.0.0.1" {
				t.Fatalf("the server saw peer %s, not the relay's 127.0.0.1", p)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no upstream connection")
		}
	}
	// Red: an upstream that refuses: the client's connection is closed.
	port2, stop2 := start(free())
	defer stop2()
	c2, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port2))
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	c2.SetDeadline(time.Now().Add(10 * time.Second))
	if b, err := io.ReadAll(c2); err != nil || len(b) != 0 {
		t.Fatalf("an upstream refusing: %q %v, want the connection closed", b, err)
	}
}

// Host 0's status endpoint is read inside its namespace (a cut through its
// status address), while the guest (a read's device scan and its I/O) runs
// in the root namespace even for host 0: the kernel's NVMe/TCP reconnect after
// a holder restart comes from init_net, so a guest inside the namespace would
// hang at every heal. Red controls: a host-0 read that ran inside the
// namespace, or a status read that did not, fail; a root volume runs nothing
// inside one.
func TestHost0StatusInsideGuestInRoot(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	run := func(action, netns string, params map[string]string, rules []eqRule) []string {
		vs := eqVolumes()
		vs[0].Hosts[0].Netns = netns
		c := eqCase{name: action, params: params, vols: vs, rules: rules}
		r := runEq(t, blockActions.Handler(action), c, true)
		if r.err != nil {
			t.Fatalf("%s %s: %v", action, netns, r.err)
		}
		return r.calls
	}
	readRules := []eqRule{{"subsysnqn", []eqAnswer{{out: scanOne}}}, {"skip=", []eqAnswer{{out: sum + "\n"}}}}
	var scan, io bool
	for _, c := range run("v3_op_read", "cut-x", map[string]string{"volume": "v1", "lbas": "7"}, readRules) {
		scan, io = scan || strings.Contains(c, "subsysnqn"), io || strings.Contains(c, "skip=")
		if strings.Contains(c, "ip netns exec") {
			t.Errorf("host 0's guest ran inside the namespace: %s", c)
		}
	}
	if !scan || !io {
		t.Fatal("no scan or no read")
	}
	cut := run("v3_op_cut", "cut-x", map[string]string{"volume": "v1"}, []eqRule{{"ops chunk cut", []eqAnswer{{out: "{}"}}}})
	if len(cut) != 1 || !strings.Contains(cut[0], "ip netns exec cut-x sh -c") || !strings.Contains(cut[0], "ops chunk cut") {
		t.Errorf("host 0's cut through its status address ran outside its namespace: %q", cut)
	}
	for _, c := range run("v3_op_cut", "", map[string]string{"volume": "v1"}, []eqRule{{"ops chunk cut", []eqAnswer{{out: "{}"}}}}) {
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
				{`spawn "$WORK" "$TOK" weed-master`, "weed-master"}, {`spawn "$WORK" "$TOK" blockmaster`, "blockmaster"},
				{`spawn "$WORK" "$TOK" relay-master $RP -- python3 -I "$RELAY" $IP $RP 127.0.0.1 $MP`, "relay"}} {
				if strings.Contains(cmd, k[0]) {
					order = append(order, k[1])
				}
			}
			if a.Action == "v3_run_plan" && a.Params["cut_volumes"] != "{{ cut_volumes }}" {
				t.Errorf("v3_run_plan without cut_volumes: %v", a.Params)
			}
			if a.Action == "v3_op_spec" && (a.Params["cut_netns"] != "{{ netns_name }}" || a.Params["cut_addr"] != "{{ cut_ns_addr }}" || a.Params["cut_master"] != "{{ cut_master }}") {
				t.Errorf("v3_op_spec does not place host 0 from the plan: %v", a.Params)
			}
			if strings.Contains(cmd, "bin/blockmaster\" --listen") && !strings.Contains(cmd, "--listen 127.0.0.1:$MP") {
				t.Errorf("blockmaster not on the root's loopback: %s", cmd)
			}
			if a.Action == "v3_run_header" && a.Params["deviation"] != "{{ deviation }}" {
				t.Errorf("the run header does not record the deviation: %v", a.Params)
			}
		}
	}
	if got := strings.Join(order, " "); got != "claim preflight netns-up preflight weed-master blockmaster relay" {
		t.Fatalf("order %q", got)
	}
	if s.Env["master"] != "127.0.0.1:{{ master_port }}" || s.Env["filer"] != "{{ cut_root_addr }}:{{ weed_filer_grpc_port }}" {
		t.Errorf("env master %q (the root's loopback), filer %q (the veth's root end)", s.Env["master"], s.Env["filer"])
	}
	// The architect's condition, word for word, in the scenario and so in
	// the run header.
	if s.Env["deviation"] != "the holder-host identity check (INV-AUTH-HOLDER-IDENTITY-001) is not exercised; host 0 is registered with the relay's address too" {
		t.Errorf("deviation %q", s.Env["deviation"])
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
// anything else unknown. The record names the fault (net_cut:host0) for C0's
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
		if inv.Verb != "fault_apply" || inv.Op != "Env.NetCut" || inv.Args["fault_key"] != "net_cut:host0" {
			t.Errorf("%s: invocation %+v", c.name, inv)
		}
	}
	r := runEq(t, blockActions.Handler("v3_op_fault_restore_net"), eqCase{name: "uncut", vars: vars,
		rules: []eqRule{{" uncut ", []eqAnswer{ans("ok", "cut-t8a", 0)}}}}, true)
	if r.err != nil || r.ret["value"] != tr.OutcomeOK || r.records[0].Verb != "fault_restore" || r.records[0].Args["fault_key"] != "net_cut:host0" {
		t.Fatalf("uncut: %v %v %+v", r.ret, r.err, r.records)
	}
}

// The ONE host label (checks.json net_cut): host0 for a holder in the
// namespace, host1 for one in the root, in a run with the T8 topology;
// nothing in a run without it. A write and a read of a host volume carry it
// (args.host), an observation names it with its identity-checked serving
// answer (result.host, serving, pid, start); a run without the topology runs
// no serving step and records no host.
func TestHostLabelAndServingObservation(t *testing.T) {
	vs := eqVolumes()
	if hostLabel(&tr.ActionContext{Vars: map[string]string{}}, vs[0]) != "" {
		t.Fatal("a host label without the topology")
	}
	topo := &tr.ActionContext{Vars: map[string]string{cutSpecVar: "cut-x"}}
	vs[0].Hosts[0].Netns = "cut-x"
	if hostLabel(topo, vs[0]) != "host0" || hostLabel(topo, vs[1]) != "host1" {
		t.Fatalf("labels %q %q", hostLabel(topo, vs[0]), hostLabel(topo, vs[1]))
	}
	vs[0].Cur = 1 // moved to its second host, in the root namespace
	if hostLabel(topo, vs[0]) != "host1" {
		t.Fatal("a moved volume keeps host0")
	}

	sum := strings.Repeat("ab", 32)
	serving := eqAnswer{out: `{"host":"host0","serving":true,"pid":42,"start":"777"}` + "\n"}
	run := func(action string, params map[string]string, topology bool, rules []eqRule) eqRun {
		vs := eqVolumes()
		vars := map[string]string{}
		if topology {
			vs[0].Hosts[0].Netns = "cut-x"
			vars[cutSpecVar] = "cut-x"
		}
		r := runEq(t, blockActions.Handler(action), eqCase{name: action, params: params, vols: vs, vars: vars, rules: rules}, true)
		if r.err != nil {
			t.Fatalf("%s: %v", action, r.err)
		}
		return r
	}
	readRules := []eqRule{{"subsysnqn", []eqAnswer{{out: scanOne}}}, {"skip=", []eqAnswer{{out: sum + "\n"}}}}
	if r := run("v3_op_read", map[string]string{"volume": "v1", "lbas": "7"}, true, readRules); r.records[0].Args["host"] != "host0" {
		t.Errorf("read of host 0's volume: args %v", r.records[0].Args)
	}
	if r := run("v3_op_read", map[string]string{"volume": "v1", "lbas": "7"}, false, readRules); r.records[0].Args["host"] != nil {
		t.Errorf("read without the topology records a host: %v", r.records[0].Args)
	}
	obsRules := []eqRule{{"holder_serving", nil}, {"/status/durable", []eqAnswer{{out: "{}"}}}, {"namePattern", []eqAnswer{{out: "[]"}}}, {"python3", []eqAnswer{{out: "[]"}}}}
	obsRules[0] = eqRule{"FrontendPrimaryReady", []eqAnswer{serving}} // a token of the serving script's text
	r := run("v3_op_observe", map[string]string{"volume": "v1"}, true, obsRules)
	res := r.records[0].Result
	if res["host"] != "host0" || res["serving"] != true || fmt.Sprint(res["pid"]) != "42" || res["start"] != "777" {
		t.Fatalf("the serving observation: %v", res)
	}
	var inside bool
	for _, c := range r.calls {
		if strings.Contains(c, "FrontendPrimaryReady") {
			inside = strings.Contains(c, "ip netns exec cut-x sh -c")
		}
	}
	if !inside {
		t.Error("host 0's serving read ran outside its namespace")
	}
	r = run("v3_op_observe", map[string]string{"volume": "v1"}, false, obsRules)
	if _, ok := r.records[0].Result["serving"]; ok {
		t.Errorf("an observation without the topology ran the serving step: %v", r.records[0].Result)
	}
}

// Host 0's holder dials the relay (--master volume.master) and binds its
// NVMe on the namespace's address with --allow-external-nvme-bind (the
// target refuses a non-loopback bind otherwise); a holder in the root
// namespace dials config.master and keeps the loopback-only default.
func TestHost0HolderDialsTheRelayAndBindsNVMeOutside(t *testing.T) {
	launch := func(netns, master string) string {
		vs := eqVolumes()
		vs[0].Hosts[0].Netns, vs[0].Hosts[0].Master = netns, master
		r := runEq(t, blockActions.Handler("v3_op_attach"), eqCase{name: "attach", params: map[string]string{"volume": "v1"}, vars: map[string]string{"guest_connect_variant": "csi_plain"}, vols: vs, rules: attachRules(nil)}, false)
		if r.err != nil {
			t.Fatalf("attach %q: %v", netns, r.err)
		}
		for _, c := range r.calls {
			// The launch, not the store-format check's -version read before it.
			if strings.Contains(c, "/blockvolume ") && !strings.HasSuffix(c, " -version") {
				return c
			}
		}
		t.Fatalf("attach %q launched no holder: %q", netns, r.calls)
		return ""
	}
	c := launch("cut-x", "10.88.21.1:21004")
	if !strings.Contains(c, "--master 10.88.21.1:21004 ") || strings.Contains(c, "127.0.0.1:9333") || !strings.Contains(c, "--allow-external-nvme-bind") {
		t.Errorf("host 0's holder: %s", c)
	}
	c = launch("", "")
	if !strings.Contains(c, "--master 127.0.0.1:9333 ") || strings.Contains(c, "--allow-external-nvme-bind") {
		t.Errorf("a root holder: %s", c)
	}
}

// The heal gates on C0, C1 and NH (C5 has no refusal to judge in a heal),
// and a healthy look follows the reconnect control's holder restart before
// the cut, so C6 times that restart to it.
func TestT8ScenarioGatesAndHealthyAfterTheReconnect(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/t8-netcut.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if s.Env["checkers"] != "C0,C1,NH" {
		t.Errorf("checkers %q", s.Env["checkers"])
	}
	var seq []string
	for _, p := range s.Phases {
		if p.Name == "sequence" {
			for _, a := range p.Actions {
				seq = append(seq, a.Action)
			}
		}
	}
	got := strings.Join(seq, " ")
	if !strings.Contains(got, "v3_op_restart_holder v3_op_read v3_op_healthy v3_op_fault_apply_net") {
		t.Fatalf("no healthy look between the reconnect control and the cut: %s", got)
	}
	// Past the fence: the sleep, a read of host 0's volume, then the write,
	// each with the short I/O bound; the span check before the end.
	if !strings.Contains(got, "exec v3_op_read v3_op_write v3_op_observe v3_op_observe v3_op_cut_look v3_op_fault_restore_net") {
		t.Fatalf("no read past the fence before the write: %s", got)
	}
	if !strings.Contains(got, "v3_op_observe exec exec") {
		t.Fatalf("no span check and read gate at the end: %s", got)
	}
	fence := 0
	for _, p := range s.Phases {
		for i, a := range p.Actions {
			if a.Action == "exec" && strings.HasPrefix(a.Params["cmd"], "sleep ") {
				for _, b := range p.Actions[i+1 : i+3] {
					if b.Params["io_seconds"] != "{{ past_fence_io_seconds }}" || b.Params["lbas"] == "written" || b.Params["expect"] != "not_ok" {
						t.Errorf("past the fence without the short bound on one lba: %v", b.Params)
					}
					fence++
				}
			}
			if strings.Contains(a.Params["cmd"], "cut-span-check.py") && a.Params["env.MARGIN"] != "{{ heal_wait_seconds }}" {
				t.Errorf("the span check's margin: %v", a.Params)
			}
		}
	}
	if fence != 2 {
		t.Fatalf("%d steps past the fence", fence)
	}
	// The cut's longest stay inside it, with the short bounds: the proven
	// cut (3 s probe), the sleep, the two short I/Os, plus 20 s of the quick
	// steps, under ctrl_loss_tmo 180 minus the heal's time.
	atoi := func(k string) int { n, _ := strconv.Atoi(s.Env[k]); return n }
	if est := 3 + atoi("past_fence_seconds") + 2*atoi("past_fence_io_seconds") + 20; est > 180-atoi("heal_wait_seconds") {
		t.Fatalf("the cut's estimated span %d s exceeds 180 - %d s", est, atoi("heal_wait_seconds"))
	}
}

// The span check (scenarios/v3block/cut-span-check.py) passes a cut inside
// ctrl_loss_tmo minus the margin, and fails, naming it, a longer one or one
// it cannot measure (no connect read back, no ok uncut).
func TestCutSpanCheck(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python")
		}
	}
	hist := func(tmo string, cut, uncut int64) string {
		var b strings.Builder
		b.WriteString(`{"seq":1,"kind":"complete","verb":"attach","volume":"v1","outcome":"ok","result":{"guest_connect_effective":{"values":{"ctrl_loss_tmo":"` + tmo + `"}}}}` + "\n")
		b.WriteString(fmt.Sprintf(`{"seq":2,"kind":"complete","verb":"fault_apply","op":"Env.NetCut","outcome":"ok","result":{"at_ns":%d}}`+"\n", cut))
		if uncut > 0 {
			b.WriteString(fmt.Sprintf(`{"seq":3,"kind":"complete","verb":"fault_restore","op":"Env.NetUncut","outcome":"ok","result":{"at_ns":%d}}`+"\n", uncut))
		}
		p := filepath.Join(t.TempDir(), "h.jsonl")
		if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	run := func(p string) (string, int) {
		out, err := exec.Command(py, "-I", "../../scenarios/v3block/cut-span-check.py", p, "v1", "95").CombinedOutput()
		if e, ok := err.(*exec.ExitError); ok {
			return string(out), e.ExitCode()
		}
		return string(out), 0
	}
	const s = int64(1e9)
	if out, code := run(hist("180", 100*s, 170*s)); code != 0 {
		t.Errorf("a 70 s cut under 180 - 95: %d %s", code, out)
	}
	if out, code := run(hist("180", 100*s, 309*s)); code != 1 || !strings.Contains(out, "cut span check FAILED") || !strings.Contains(out, "209.0 s") {
		t.Errorf("run 2's 209 s cut: %d %s", code, out)
	}
	if out, code := run(hist("", 100*s, 170*s)); code != 1 || !strings.Contains(out, "cannot be made") {
		t.Errorf("no connect read back: %d %s", code, out)
	}
	if out, code := run(hist("180", 100*s, 0)); code != 1 || !strings.Contains(out, "cannot be made") {
		t.Errorf("no ok uncut: %d %s", code, out)
	}
	// Every cut of a random run is checked: a first short cut and a second
	// too long one fails on the second.
	two := hist("180", 100*s, 150*s)
	b, _ := os.ReadFile(two)
	b = append(b, []byte(fmt.Sprintf(`{"seq":4,"kind":"complete","verb":"fault_apply","op":"Env.NetCut","outcome":"ok","result":{"at_ns":%d}}`+"\n"+
		`{"seq":5,"kind":"complete","verb":"fault_restore","op":"Env.NetUncut","outcome":"ok","result":{"at_ns":%d}}`+"\n", 200*s, 300*s))...)
	if err := os.WriteFile(two, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := run(two); code != 1 || !strings.Contains(out, "cut 2 of 2 lasted 100.0 s") {
		t.Errorf("two cuts, the second too long: %d %s", code, out)
	}
	// Malformed cuts fail wherever they fall: after a valid pair, a cut or
	// an uncut without its at_ns (or with one that is not a whole positive
	// time); a cut while another is open; an uncut with no cut open; an
	// uncut earlier than its cut, or at its very time (a span that is not
	// positive measures nothing).
	pair := func(cut, uncut string) string {
		return `{"seq":4,"kind":"complete","verb":"fault_apply","op":"Env.NetCut","outcome":"ok","result":{` + cut + `}}` + "\n" +
			`{"seq":5,"kind":"complete","verb":"fault_restore","op":"Env.NetUncut","outcome":"ok","result":{` + uncut + `}}` + "\n"
	}
	for name, tail := range map[string]string{
		"a cut without at_ns":         pair(``, `"at_ns":300000000000`),
		"an uncut without at_ns":      pair(`"at_ns":200000000000`, ``),
		"a cut at_ns not a number":    pair(`"at_ns":"soon"`, `"at_ns":300000000000`),
		"an uncut at_ns not whole":    pair(`"at_ns":200000000000`, `"at_ns":3.5`),
		"a cut while another is open": `{"seq":4,"kind":"complete","verb":"fault_apply","op":"Env.NetCut","outcome":"ok","result":{"at_ns":200000000000}}` + "\n" + pair(`"at_ns":210000000000`, `"at_ns":220000000000`),
		"an uncut with no cut open":   `{"seq":4,"kind":"complete","verb":"fault_restore","op":"Env.NetUncut","outcome":"ok","result":{"at_ns":200000000000}}` + "\n",
		"an uncut before its cut":     pair(`"at_ns":300000000000`, `"at_ns":250000000000`),
		"an uncut at its cut's time":  pair(`"at_ns":300000000000`, `"at_ns":300000000000`),
	} {
		p := hist("180", 100*s, 150*s)
		b, _ := os.ReadFile(p)
		if err := os.WriteFile(p, append(b, []byte(tail)...), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, code := run(p); code != 1 || !strings.Contains(out, "malformed cuts") {
			t.Errorf("%s after a valid pair: %d %s", name, code, out)
		}
	}
}

// Without the relay (cut_relay false: blockmaster under mutual TLS on the
// veth's root end), each host is registered by the address its calls come
// from: host 0 by its own data address (no addr line), every host in the
// root namespace with addr on the veth's root end. cut_relay is true (the
// default) or false; anything else is refused.
func TestSpecWithoutTheRelayRegistersEachHostByItsPeer(t *testing.T) {
	vs, _ := specVolumes([]string{"v1", "v2"}, 21000, "nqn.x:")
	if err := placeInNetns(vs, []string{"v1"}, "cut-t8a", "10.88.21.2", "10.88.21.1:21004"); err != nil {
		t.Fatal(err)
	}
	registerByPeer(vs, "10.88.21.1:21004")
	if vs[0].Hosts[0].Peer != "" || vs[0].Hosts[0].Master != "10.88.21.1:21004" || vs[0].Hosts[1].Peer != "10.88.21.1:21014" {
		t.Fatalf("v1 hosts %+v", vs[0].Hosts)
	}
	want := strings.Join([]string{"  - server_id: a-v1", "    data_addr: 10.88.21.2:21010", "    ctrl_addr: 10.88.21.2:21011",
		"  - server_id: b-v1", "    data_addr: 127.0.0.1:21014", "    ctrl_addr: 127.0.0.1:21015", "    addr: 10.88.21.1:21014",
		"  - server_id: a-v2", "    data_addr: 127.0.0.1:21020", "    ctrl_addr: 127.0.0.1:21021", "    addr: 10.88.21.1:21020", ""}, "\n")
	if spec := specText(vs); !strings.Contains(spec, want) {
		t.Fatalf("spec without the relay:\n%s", spec)
	}
	for v, off := range map[string]bool{"": false, "true": false, "false": true} {
		if got, err := cutRelayOff(v); err != nil || got != off {
			t.Errorf("cut_relay %q: %v %v", v, got, err)
		}
	}
	for _, bad := range []string{"no", "False", "{{ cut_relay }}"} {
		if _, err := cutRelayOff(bad); err == nil {
			t.Errorf("cut_relay %q accepted", bad)
		}
	}
}

// Without the relay the master listens on the veth's root end (P+3): its
// row moves from the root's loopback to the namespace-time listeners, the
// relay's row and port go, and the cut drops and probes the master's port;
// every other value is the relay plan's.
func TestNoRelayPlanCutsTheMastersOwnPort(t *testing.T) {
	relay, err := runPlan(21000, 2, "t8a", "/w-", "nqn.x:")
	if err != nil {
		t.Fatal(err)
	}
	if err := cutPlan(relay, 21000, []string{"v1", "v2"}, []string{"v1"}); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{}
	for k, v := range relay {
		vars[k] = v
	}
	noRelayPlan(vars, 21000)
	want := []string{"-/10.88.21.1/21003", "-/10.88.21.1/21000", "-/10.88.21.1/21001", "-/10.88.21.1/21002",
		"-/10.88.21.1/31000", "-/10.88.21.1/31001", "-/10.88.21.1/31002",
		"cut-t8a/10.88.21.2/21010", "cut-t8a/10.88.21.2/21011", "cut-t8a/127.0.0.1/21012", "cut-t8a/10.88.21.2/21013"}
	if got := vars["cut_listeners"]; got != strings.Join(want, " ") {
		t.Fatalf("cut listeners %q", got)
	}
	if strings.Contains(vars["listeners"], "/21003") || strings.Contains(vars["listeners"]+vars["cut_listeners"], "/21004") {
		t.Fatalf("listeners %q / %q", vars["listeners"], vars["cut_listeners"])
	}
	if vars["cut_server_ports"] != "21000,21001,21002,21003,31000,31001,31002" || vars["cut_probe_port"] != "21003" || vars["cut_master"] != "10.88.21.1:21003" {
		t.Fatalf("cut ports %q, probe %q, master %q", vars["cut_server_ports"], vars["cut_probe_port"], vars["cut_master"])
	}
	if _, has := vars["cut_relay_port"]; has {
		t.Fatal("cut_relay_port kept")
	}
	for k, v := range relay {
		switch k {
		case "listeners", "cut_listeners", "cut_server_ports", "cut_probe_port", "cut_master", "cut_relay_port":
		default:
			if vars[k] != v {
				t.Errorf("%s changed: %q -> %q", k, v, vars[k])
			}
		}
	}
	if n := len(strings.Fields(vars["listeners"])) + len(strings.Fields(vars["cut_listeners"])); n != len(strings.Fields(relay["listeners"]))+len(strings.Fields(relay["cut_listeners"]))-1 {
		t.Fatalf("%d listeners: the relay plan's less the relay", n)
	}
}

// Host 0's write with a shortened I/O bound (io_seconds): the holder's
// HeadLSN is read inside its namespace (its status endpoint is on the
// namespace's loopback) right before and right after the write, which the
// guest issues from the root namespace; both bounds are recorded.
func TestHost0WriteLSNReadInsideItsNamespace(t *testing.T) {
	head := func(lsn int) eqAnswer {
		return eqAnswer{out: fmt.Sprintf(`{"Volumes":[{"VolumeID":"v1","ReplicaID":"r1","Path":"/d/v1.bin","Impl":"walstore","StoreID":"aa11","Epoch":3,"EndpointVersion":1,"FrontierKnown":true,"HeadLSN":%d}]}`, lsn)}
	}
	vs := eqVolumes()
	vs[0].Hosts[0].Netns = "cut-x"
	rules := append(append(genOK("v1", "r1", 7), eqRule{"subsysnqn", []eqAnswer{{out: scanOne}}}, eqRule{"dd if=", []eqAnswer{{}}}),
		eqRule{"status/durable", []eqAnswer{head(4700), head(4711)}})
	run := runDev(t, blockActions.Handler("v3_op_write"), devCase{eqCase: eqCase{name: "host0", vols: vs,
		vars:   map[string]string{cutSpecVar: "cut-x"},
		params: map[string]string{"volume": "v1", "round": "r1", "lbas": "7", "io_seconds": "15"}, rules: rules}})
	if run.err != nil {
		t.Fatal(run.err)
	}
	var order []string
	for _, c := range run.calls {
		switch {
		case strings.Contains(c, "status/durable"):
			if !strings.Contains(c, "ip netns exec cut-x sh -c") {
				t.Errorf("host 0's LSN read ran outside its namespace: %s", c)
			}
			order = append(order, "lsn")
		case strings.Contains(c, "dd if="):
			if strings.Contains(c, "ip netns exec") {
				t.Errorf("the guest's write ran inside the namespace: %s", c)
			}
			order = append(order, "dd")
		}
	}
	if got := strings.Join(order, " "); got != "lsn dd lsn" {
		t.Fatalf("the LSN reads do not bracket the write: %s", got)
	}
	var done *tr.HistoryRecord
	for i := range run.records {
		if run.records[i].Kind == tr.HistoryComplete {
			done = &run.records[i]
		}
	}
	if done == nil || done.Outcome != tr.OutcomeOK || done.Result["lsn_before"] != float64(4700) || done.Result["lsn_after"] != float64(4711) {
		t.Fatalf("the write's completion: %+v", done)
	}
}

// expect "not_ok" is a device step's only: a create (a variant step) and
// an observation (a sequence) declaring it are refused before anything
// runs or is recorded.
func TestExpectNotOKRefusedOffDeviceSteps(t *testing.T) {
	for _, c := range []struct{ action, volume string }{{"v3_op_create", "tgt"}, {"v3_op_observe", "v1"}} {
		r := runEq(t, blockActions.Handler(c.action), eqCase{name: c.action, params: map[string]string{"volume": c.volume, "expect": "not_ok"}}, true)
		if r.err == nil || !strings.Contains(r.err.Error(), "is a device step's") {
			t.Errorf("%s with expect not_ok: %v", c.action, r.err)
		}
		for _, rec := range r.records {
			if rec.Kind != tr.HistoryEnd {
				t.Errorf("%s with expect not_ok recorded %+v", c.action, rec)
			}
		}
		if len(r.calls) != 0 {
			t.Errorf("%s with expect not_ok ran %q", c.action, r.calls)
		}
	}
}

// expect not_ok at run time: a read of host 0's volume (the cut host)
// declaring it runs and records it; the same read of a volume on host 1,
// or in a run without the topology, is refused before anything runs (the
// action's not_ok_when: volume.host equals host0). C0 is the binding rule.
func TestExpectNotOKOnlyOnTheCutHost(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	rules := []eqRule{{"subsysnqn", []eqAnswer{{out: scanOne}}}, {"skip=", []eqAnswer{{out: sum + "\n"}}}}
	read := func(netns string, topology bool) eqRun {
		vs := eqVolumes()
		vs[0].Hosts[0].Netns = netns
		vars := map[string]string{}
		if topology {
			vars[cutSpecVar] = "cut-x"
		}
		return runEq(t, blockActions.Handler("v3_op_read"), eqCase{name: "read", vols: vs, vars: vars,
			params: map[string]string{"volume": "v1", "lbas": "7", "expect": "not_ok"}, rules: rules}, true)
	}
	if r := read("cut-x", true); r.err != nil || r.records[0].Args["expect"] != "not_ok" || r.records[0].Args["host"] != "host0" {
		t.Fatalf("host 0: %v %+v", r.err, r.records)
	}
	for name, r := range map[string]eqRun{"host 1": read("", true), "no topology": read("", false)} {
		if r.err == nil || !strings.Contains(r.err.Error(), "not_ok_when does not hold") || len(r.calls) != 0 {
			t.Errorf("%s: %v (calls %q)", name, r.err, r.calls)
		}
	}
}

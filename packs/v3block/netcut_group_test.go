package v3block

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The failover cell's grouped cut (v3_op_fault_apply_net grouped true): the
// same m0-own.sh cut given the groups' ports, the probe ports a comma
// separated list (each relay proven by its own probe), and the record naming
// the cut set and the relay ports proven. grouped false is the whole-host
// cut exactly as before: the same command and a record without the two
// fields. The heal (v3_op_fault_restore_net grouped true) proves the same
// relay ports.
func TestNetCutGroupedNamesItsGroupsAndProbePorts(t *testing.T) {
	vars := map[string]string{"netns_name": "cut-l6a", "nft_table": "cut-l6a", "cut_root_addr": "10.88.21.1", "cut_probe_port": "21004",
		"cut_server_ports": "21000,21001,21002,21004,31000,31001,31002,21005", "cut_host_ports": "21010,21011,21020,21021",
		"cut_volumes": "v001 v002", "cut_servers": "a-v001 a-v002", "own_script": "/r/m0-own.sh", "owner": "tok"}
	ok := eqAnswer{out: `{"outcome":"ok","table":"cut-l6a","at_ns":5,"failsafe_pid":9,"failsafe_seconds":300,"probe":"21004:timeout,21005:timeout","error":""}` + "\n"}
	base := map[string]string{"failsafe_seconds": "300", "max_cut_seconds": "120", "barrier_seconds": "65"}
	grouped := map[string]string{"grouped": "true", "group_volumes": "v001 v002", "group_server_ports": "21004,21005",
		"group_host_ports": "21010,21011,21020,21021", "group_probe_ports": "21004,21005"}
	for k, v := range base {
		grouped[k] = v
	}
	r := runEq(t, blockActions.Handler("v3_op_fault_apply_net"), eqCase{name: "grouped", params: grouped, vars: vars, rules: []eqRule{{" cut ", []eqAnswer{ok}}}}, true)
	if r.err != nil || r.ret["value"] != tr.OutcomeOK {
		t.Fatalf("grouped cut: %v %v", r.ret, r.err)
	}
	if len(r.calls) != 1 || !strings.Contains(r.calls[0], "m0-own.sh cut /w tok cut-l6a cut-l6a 10.88.21.1 300 120 65 21004,21005 21004,21005 21010,21011,21020,21021") {
		t.Fatalf("grouped cut command %q", r.calls)
	}
	inv := r.records[0]
	if inv.Args["cut_set"] != "v001 v002" || inv.Args["probe_ports"] != "21004,21005" || inv.Args["fault_key"] != "net_cut:host0" {
		t.Fatalf("grouped cut record %+v", inv.Args)
	}
	proven := false
	for _, rec := range r.records {
		if rec.Kind == "complete" && rec.Result["probe"] == "21004:timeout,21005:timeout" {
			proven = true
		}
	}
	if !proven {
		t.Fatalf("the cut's proof not recorded: %+v", r.records)
	}

	r = runEq(t, blockActions.Handler("v3_op_fault_apply_net"), eqCase{name: "whole host", params: base, vars: vars, rules: []eqRule{{" cut ", []eqAnswer{ok}}}}, true)
	if r.err != nil || len(r.calls) != 1 ||
		!strings.Contains(r.calls[0], "m0-own.sh cut /w tok cut-l6a cut-l6a 10.88.21.1 300 120 65 21004 21000,21001,21002,21004,31000,31001,31002,21005 21010,21011,21020,21021") {
		t.Fatalf("whole-host cut: %v %q", r.err, r.calls)
	}
	if _, has := r.records[0].Args["cut_set"]; has {
		t.Fatalf("whole-host cut record carries cut_set: %+v", r.records[0].Args)
	}
	if _, has := r.records[0].Args["probe_ports"]; has {
		t.Fatalf("whole-host cut record carries probe_ports: %+v", r.records[0].Args)
	}

	heal := eqAnswer{out: `{"outcome":"ok","table":"cut-l6a","at_ns":7,"failsafe_pid":9,"failsafe_seconds":300,"probe":"21004:open,21005:refused","error":""}` + "\n"}
	r = runEq(t, blockActions.Handler("v3_op_fault_restore_net"), eqCase{name: "grouped heal", params: map[string]string{"grouped": "true", "group_probe_ports": "21004,21005"},
		vars: vars, rules: []eqRule{{" uncut ", []eqAnswer{heal}}}}, true)
	if r.err != nil || r.ret["value"] != tr.OutcomeOK || len(r.calls) != 1 || !strings.Contains(r.calls[0], "m0-own.sh uncut /w tok cut-l6a cut-l6a 10.88.21.1 21004,21005") ||
		r.records[0].Args["probe_ports"] != "21004,21005" {
		t.Fatalf("grouped heal: %v %v %q %+v", r.ret, r.err, r.calls, r.records)
	}
	r = runEq(t, blockActions.Handler("v3_op_fault_restore_net"), eqCase{name: "whole-host heal", vars: vars, rules: []eqRule{{" uncut ", []eqAnswer{heal}}}}, true)
	if r.err != nil || len(r.calls) != 1 || !strings.HasSuffix(strings.TrimSpace(r.calls[0]), "10.88.21.1 21004") {
		t.Fatalf("whole-host heal: %v %q", r.err, r.calls)
	}
	if _, has := r.records[0].Args["probe_ports"]; has {
		t.Fatalf("whole-host heal record carries probe_ports: %+v", r.records[0].Args)
	}
}

// m0-own.sh's multi-port proof: probe_ports answers the bare answer for one
// port (the single-port call as before) and PORT:answer for each of a list;
// all_answered holds only when every answer is one of those wanted, so a
// list with one relay not proven is not proven. Run on the script's own
// function text with probe stubbed.
func TestOwnScriptProvesEachProbePort(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	src, err := os.ReadFile("../../scenarios/v3block/m0-own.sh")
	if err != nil {
		t.Fatal(err)
	}
	var fns []string
	for _, name := range []string{"probe_ports", "all_answered"} {
		m := regexp.MustCompile(`(?ms)^` + name + `\(\) \{\n.*?^\}\n`).Find(src)
		if m == nil {
			t.Fatalf("no %s in m0-own.sh", name)
		}
		fns = append(fns, string(m))
	}
	// probe NETNS ADDR PORT stubbed: port 1 open, 2 timeout, 3 refused, 4 timeout.
	stub := "probe() { case $3 in 1) echo open ;; 2|4) echo timeout ;; 3) echo refused ;; *) echo other:7 ;; esac; }\n"
	run := func(script string) string {
		out, err := exec.Command(bash, "-c", stub+strings.Join(fns, "")+script).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", script, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, c := range []struct{ ports, want string }{
		{"2", "timeout"}, {"1", "open"}, {"2,4", "2:timeout,4:timeout"}, {"2,1", "2:timeout,1:open"}, {"9", "other:7"},
	} {
		if got := run(`probe_ports ns 10.0.0.1 ` + c.ports); got != c.want {
			t.Errorf("probe_ports %s = %q, want %q", c.ports, got, c.want)
		}
	}
	for _, c := range []struct {
		answers, want string
		ok            bool
	}{
		{"timeout", "timeout", true}, {"open", "timeout", false}, {"2:timeout,4:timeout", "timeout", true},
		{"2:timeout,1:open", "timeout", false}, {"1:open,3:refused", "open refused", true}, {"1:open,2:timeout", "open refused", false},
		{"other:7", "timeout", false}, {"9:other:7", "timeout", false}, {"", "timeout", false},
	} {
		got := run(`all_answered "` + c.answers + `" ` + c.want + ` && echo yes || echo no`)
		if (got == "yes") != c.ok {
			t.Errorf("all_answered %q %s = %s, want ok %v", c.answers, c.want, got, c.ok)
		}
	}
}

package v3block

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

var host0Argv = []string{"/w/bin/blockvolume", "--master", "10.88.21.1:21004", "--volume-lock-dir-test-only", "/w/root/a-v1.locks",
	"--server-id", "a-v1", "--volume-id", "v1", "--data-addr", "10.88.21.2:21010", "--ctrl-addr", "10.88.21.2:21011",
	"--status-addr", "127.0.0.1:21012", "--durable-root", "/w/root/a-v1", "--nvme-listen", "10.88.21.2:21013",
	"--allow-external-nvme-bind", "--master-tls-cert", "/w/tls/a-v1.crt", "--master-tls-key", "/w/tls/a-v1.key", "--master-ca", "/w/tls/ca.crt"}

// The probe's command line is host 0's with every listener on the spare
// loopback ports, the durable root and lock directory in the scratch, and
// no external NVMe bind; its server id, certificate and master unchanged.
func TestProbeArgv(t *testing.T) {
	got, err := probeArgv(host0Argv, []string{"21090", "21091", "21092", "21093"}, "/w/root/identity-probe.1")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/w/bin/blockvolume", "--master", "10.88.21.1:21004", "--volume-lock-dir-test-only", "/w/root/identity-probe.1/locks",
		"--server-id", "a-v1", "--volume-id", "v1", "--data-addr", "127.0.0.1:21090", "--ctrl-addr", "127.0.0.1:21091",
		"--status-addr", "127.0.0.1:21092", "--durable-root", "/w/root/identity-probe.1/root", "--nvme-listen", "127.0.0.1:21093",
		"--master-tls-cert", "/w/tls/a-v1.crt", "--master-tls-key", "/w/tls/a-v1.key", "--master-ca", "/w/tls/ca.crt"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("probe argv\n%v\nwant\n%v", got, want)
	}
	for _, c := range []struct {
		argv  []string
		ports []string
	}{
		{host0Argv, []string{"21090", "21091", "21092"}},
		{host0Argv, []string{"21090", "21091", "21092", "40000"}},
		{host0Argv, []string{"21090", "21091", "x", "21093"}},
		{append(append([]string{}, host0Argv...), "--data-addr", "10.88.21.2:21010"), []string{"21090", "21091", "21092", "21093"}},
		{host0Argv[:len(host0Argv)-12], []string{"21090", "21091", "21092", "21093"}}, // no --nvme-listen
		{[]string{"/w/bin/blockvolume", "--data-addr"}, []string{"21090", "21091", "21092", "21093"}},
	} {
		if _, err := probeArgv(c.argv, c.ports, "/s"); err == nil {
			t.Errorf("accepted %v %v", c.argv, c.ports)
		}
	}
}

func probeVolume() *opVolume {
	b, _ := json.Marshal(host0Argv)
	return &opVolume{Name: "v1", Epoch: 3, Cur: 0, PID: "4242", PIDStart: "999", Hosts: []vsHost{
		{Server: "a-v1", Data: "10.88.21.2:21010", Ctrl: "10.88.21.2:21011", Status: "127.0.0.1:21012", NVMe: "10.88.21.2:21013", Netns: "cut-t8a"},
		{Server: "b-v1", Data: "127.0.0.1:21014", Ctrl: "127.0.0.1:21015", Status: "127.0.0.1:21016", NVMe: "127.0.0.1:21017"}},
		Extra: map[string]string{"launch_argv": string(b)}}
}

func runProbe(t *testing.T, node *fakeNode, v *opVolume, wait string) (map[string]string, error, []tr.HistoryRecord) {
	t.Helper()
	actx, p := deadlineCtx(t, node)
	actx.Vars[cutSpecVar] = "cut-t8a"
	actx.Vars["own_script"], actx.Vars["owner"] = "/w/m0-own.sh", "tok"
	saveVolume(actx, v)
	out, err := v3OpIdentityProbe(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "ports": "21090 21091 21092 21093", "wait_seconds": wait}})
	_ = actx.History.Close()
	var obs []tr.HistoryRecord
	for _, r := range historyRecords(t, p) {
		if r.Kind == tr.HistoryObserve && r.Verb == "identity_probe" {
			obs = append(obs, r)
		}
	}
	return out, err, obs
}

func probeStatus(reason string) string {
	return `{"VolumeID":"v1","Epoch":3,"Healthy":false,"AuthorityRole":"unknown","FrontendPrimaryReady":false,"NotReadyReason":"lease_not_held","MasterWait":{"Reason":"` + reason + `","Detail":"RenewWorkspaceLease: server id a-v1 is registered on host 10.88.21.2 but connects from 10.88.21.1","SinceMs":5}}`
}

// ssHolding is one ss -Hltnp line: pid listening on 127.0.0.1:port.
func ssHolding(port, pid string) string {
	return `LISTEN 0 4096 127.0.0.1:` + port + ` 0.0.0.0:* users:(("blockvolume",pid=` + pid + `,fd=7))` + "\n"
}

// probeNode is the probe's fake host: spawn publishes pid 6161, the ledger
// records start 55 for it, /proc answers proc in turn, the status port is
// held as ss says, the status answers status, the log is log.
func probeNode(proc []fakeAnswer, ss, status fakeAnswer, log fakeAnswer) *fakeNode {
	return (&fakeNode{}).on(" spawn ", ok("6161\n")).on("awk -v p=6161", ok("55\n")).on("/proc/6161/stat", proc...).
		on("ss -Hltnp", ss).on("127.0.0.1:21092/status?volume=v1", status).on("tail -n 200", log).on("mkdir -p", ok(""))
}

// The master's wrong_host refusal on the probe's own status (its status port
// held by the probe's pid before and after the read): ok, recorded with its
// reason and detail; the probe ran in the root namespace (no netns) on the
// spare ports through the ledger, with the ledger's recorded start, and was
// killed by that identity and its scratch removed.
func TestIdentityProbeSeesWrongHost(t *testing.T) {
	node := probeNode([]fakeAnswer{ok("start 55"), ok("start 55"), ok("start 55"), ok("start 55"), ok("absent")},
		ok(ssHolding("21092", "6161")), ok(probeStatus("identity refused: wrong_host")), ok(""))
	out, err, obs := runProbe(t, node, probeVolume(), "5")
	if err != nil || out["value"] != tr.OutcomeOK || len(obs) != 1 {
		t.Fatalf("%v %v %+v", out, err, obs)
	}
	r := obs[0].Result
	if r["server"] != "a-v1" || r["pid"] != "6161" || r["start"] != "55" || r["reason"] != "identity refused: wrong_host" || r["source"] != "status" ||
		!strings.Contains(r["detail"].(string), "connects from 10.88.21.1") {
		t.Fatalf("record %+v", r)
	}
	var launch string
	for _, c := range node.calls {
		if strings.Contains(c, " spawn ") {
			launch = c
		}
		if strings.Contains(c, "setsid") {
			t.Fatalf("a bare wrapper launch: %s", c)
		}
		if strings.Contains(c, "netns") {
			t.Fatalf("a probe command ran in a namespace: %s", c)
		}
	}
	if !strings.Contains(launch, "bash /w/m0-own.sh spawn /w tok identity-probe-a-v1 --log /w/root/identity-probe.") ||
		!strings.Contains(launch, "127.0.0.1:21090") || strings.Contains(launch, "allow-external-nvme-bind") || !strings.Contains(launch, "a-v1.crt") {
		t.Fatalf("launch %s", launch)
	}
	if !node.issued("6161") || !node.issued("KILL") || !node.issued("rm -rf -- /w/root/identity-probe.") {
		t.Fatalf("the probe was not stopped and its scratch removed: %v", node.calls)
	}
}

// Any other answer is not the check shown live: another identity refusal or
// a serving probe is refused; an exit whose log (read successfully) names
// wrong_host is ok, one whose log cannot be read unknown; a probe that never
// shows a master wait is unknown.
func TestIdentityProbeOtherAnswers(t *testing.T) {
	serving := `{"VolumeID":"v1","Epoch":3,"Healthy":true,"AuthorityRole":"primary","FrontendPrimaryReady":true}`
	held := ok(ssHolding("21092", "6161"))
	live := []fakeAnswer{ok("start 55")}
	exits := []fakeAnswer{ok("start 55"), ok("absent")}
	for _, c := range []struct {
		name   string
		proc   []fakeAnswer
		status fakeAnswer
		log    fakeAnswer
		want   string
	}{
		{"unregistered", live, ok(probeStatus("identity refused: unregistered")), ok(""), tr.OutcomeRefused},
		{"admitted", live, ok(serving), ok(""), tr.OutcomeRefused},
		{"exited, log names it", exits, fakeAnswer{code: 7}, ok("x\nRenewWorkspaceLease: wrong_host\n"), tr.OutcomeOK},
		{"exited without it", exits, fakeAnswer{code: 7}, ok("x\nblockvolume: exiting status=1 reason=other\n"), tr.OutcomeRefused},
		{"exited, log unreadable", exits, fakeAnswer{code: 7}, fakeAnswer{out: "wrong_host", code: 1}, tr.OutcomeUnknown},
		{"never answers", live, fakeAnswer{code: 7}, ok(""), tr.OutcomeUnknown},
	} {
		node := probeNode(c.proc, held, c.status, c.log)
		out, err, obs := runProbe(t, node, probeVolume(), "1")
		if err != nil || out["value"] != c.want || len(obs) != 1 {
			t.Errorf("%s: %v %v %+v", c.name, out, err, obs)
		}
		if !node.issued("rm -rf -- /w/root/identity-probe.") {
			t.Errorf("%s: scratch not removed", c.name)
		}
	}
}

// A status answer the probe does not own is never evidence: a foreign
// listener on the status port (a probe that lost its bind would read
// another process's wrong_host), an unbound port, or an unreadable listener
// table give no ok and no status read at all.
func TestIdentityProbeOwnsItsStatusAnswer(t *testing.T) {
	wrong := ok(probeStatus("identity refused: wrong_host"))
	for _, c := range []struct {
		name string
		ss   fakeAnswer
		port string
	}{
		{"foreign listener", ok(ssHolding("21092", "7777")), "foreign"},
		{"failed bind, port unbound", ok(""), ""},
		{"listener table unreadable", fakeAnswer{code: 1}, "unreadable"},
	} {
		node := probeNode([]fakeAnswer{ok("start 55")}, c.ss, wrong, ok(""))
		out, err, obs := runProbe(t, node, probeVolume(), "1")
		if err != nil || out["value"] == tr.OutcomeOK || len(obs) != 1 {
			t.Errorf("%s: %v %v %+v", c.name, out, err, obs)
			continue
		}
		if node.issued("127.0.0.1:21092/status") {
			t.Errorf("%s: the status was read from a port the probe does not hold", c.name)
		}
		if got, _ := obs[0].Result["status_port"].(string); got != c.port {
			t.Errorf("%s: status_port %q, want %q", c.name, got, c.port)
		}
	}
	// The port changes hands between the ownership check and the read: the
	// answer is dropped (no ok).
	node := probeNode([]fakeAnswer{ok("start 55")}, ok(ssHolding("21092", "6161")), wrong, ok(""))
	node.rules[3].answers = []fakeAnswer{ok(ssHolding("21092", "6161")), ok(ssHolding("21092", "7777"))}
	if out, _, _ := runProbe(t, node, probeVolume(), "1"); out["value"] == tr.OutcomeOK {
		t.Error("an answer read while the port changed hands was taken as the probe's")
	}
}

// A volume not served by host 0 in its namespace is refused with no command.
func TestIdentityProbeNeedsHost0(t *testing.T) {
	v := probeVolume()
	v.Cur = 1
	node := &fakeNode{}
	if _, err, _ := runProbe(t, node, v, "1"); err == nil || len(node.calls) != 0 {
		t.Fatalf("%v %v", err, node.calls)
	}
}

// The probe's custody: a launch that fails or answers no pid records
// unknown and starts nothing else; a ledger tuple or identity that cannot be
// read is unknown (ledger-owned: the teardown stops it); a pid whose start
// changed after publication (a replacement) is never adopted: no signal and
// no status read; without the run's ledger nothing is started.
func TestIdentityProbeCustody(t *testing.T) {
	for _, c := range []struct {
		name   string
		spawn  fakeAnswer
		ledger fakeAnswer
		proc   fakeAnswer
		own    bool
		value  string
		detail string
	}{
		{"launch refused", fakeAnswer{errOut: "ledger append failed", code: 1}, ok("55\n"), ok("start 55"), true, tr.OutcomeUnknown, "ledger append failed"},
		{"no pid", ok(""), ok("55\n"), ok("start 55"), true, tr.OutcomeUnknown, "none is left unowned"},
		{"ledger tuple unreadable", ok("6161\n"), fakeAnswer{code: 2}, ok("start 55"), true, tr.OutcomeUnknown, "recorded identity"},
		{"identity unreadable", ok("6161\n"), ok("55\n"), fakeAnswer{code: 3}, true, tr.OutcomeUnknown, "the teardown stops it"},
		{"replaced after publication", ok("6161\n"), ok("55\n"), ok("start 99"), true, tr.OutcomeRefused, ""},
		{"no ledger", ok("6161\n"), ok("55\n"), ok("start 55"), false, tr.OutcomeUnknown, "no run ledger"},
	} {
		node := (&fakeNode{}).on(" spawn ", c.spawn).on("awk -v p=6161", c.ledger).on("/proc/6161/stat", c.proc).
			on("ss -Hltnp", ok(ssHolding("21092", "6161"))).on("127.0.0.1:21092/status", ok(probeStatus("identity refused: wrong_host"))).
			on("tail -n 200", ok("")).on("mkdir -p", ok(""))
		actx, p := deadlineCtx(t, node)
		actx.Vars[cutSpecVar] = "cut-t8a"
		if c.own {
			actx.Vars["own_script"], actx.Vars["owner"] = "/w/m0-own.sh", "tok"
		}
		saveVolume(actx, probeVolume())
		out, err := v3OpIdentityProbe(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "ports": "21090 21091 21092 21093", "wait_seconds": "1"}})
		_ = actx.History.Close()
		var obs []tr.HistoryRecord
		for _, r := range historyRecords(t, p) {
			if r.Kind == tr.HistoryObserve && r.Verb == "identity_probe" {
				obs = append(obs, r)
			}
		}
		if err != nil || out["value"] != c.value || len(obs) != 1 {
			t.Errorf("%s: %v %v %+v", c.name, out, err, obs)
			continue
		}
		if d, _ := obs[0].Result["detail"].(string); !strings.Contains(d, c.detail) {
			t.Errorf("%s: detail %q", c.name, d)
		}
		if node.issued("setsid") || node.issued("KILL") || node.issued("127.0.0.1:21092/status") {
			t.Errorf("%s: acted on an unowned, unidentified or replaced pid: %v", c.name, node.calls)
		}
		if !node.issued("rm -rf -- /w/root/identity-probe.") && c.own {
			t.Errorf("%s: scratch not removed", c.name)
		}
	}
}

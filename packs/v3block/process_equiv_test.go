package v3block

// Equivalence of the declared process actions (v3_op_attach, v3_op_kill,
// v3_op_restart) with the Go handlers they replaced (frozen_process_test.go):
// both run on the same scripted node answers, and the test requires the
// identical commands in the same order, history records (the clock aside),
// return value, log lines and runner state (vars). Two clocks are set
// aside: a log path's launch time (<server>.<unix ns>.log, the same
// function of the clock in both) and a poll's repeat count (consecutive
// repeats of one command count once). The recovery clock (nowFn) is fixed.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

var launchClock = regexp.MustCompile(`\.[0-9]{16,20}\.log`)

// procView is one run as compared: its parts as JSON, the launch clock
// replaced, and a daemon's store-format check (its -version read before the
// launch, store_format.go) left out: it is the runner's check of the
// binary, not a step of the operation.
func procView(r eqRun) map[string]string {
	r.calls = squeeze(withoutVersionReads(r.calls))
	out := map[string]string{}
	for what, v := range map[string]any{"return": r.ret, "records": r.records, "commands": r.calls, "vars": r.vars, "logs": r.logs} {
		b, _ := json.MarshalIndent(v, "", " ")
		out[what] = launchClock.ReplaceAllString(string(b), ".<ns>.log")
	}
	return out
}

func withoutVersionReads(calls []string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasSuffix(c, "/blockvolume -version") || strings.HasSuffix(c, "/blockmaster -version") {
			continue
		}
		out = append(out, c)
	}
	return out
}

func checkProcEquivalentTo(t *testing.T, rep reporter, action string, frozen tr.ActionHandlerFunc, cases []eqCase) {
	t.Helper()
	defer func(f func() time.Time) { nowFn = f }(nowFn)
	at := time.Unix(1800000000, 0)
	nowFn = func() time.Time { return at }
	h := registered(action)
	for _, c := range cases {
		// The frozen handlers read no connect back: the cases run the plain
		// connect unless they name one, and the declared run's read-back (its
		// command, its result field, the run's guest_connect record) is the
		// one deliberate addition, set aside here and tested on its own.
		if _, named := c.vars["guest_connect_variant"]; !named {
			vars := map[string]string{"guest_connect_variant": "csi_plain"}
			for k, v := range c.vars {
				vars[k] = v
			}
			c.vars = vars
		}
		declaredCase := c
		c.afterCommand = nil
		want, got := runEq(t, frozen, c, false), runEq(t, h, declaredCase, false)
		got = withoutReadback(got)
		if (want.err == nil) != (got.err == nil) {
			rep.Errorf("%s %s: error %v, frozen %v", action, c.name, got.err, want.err)
			continue
		}
		if want.err != nil && len(got.records) > 1 {
			rep.Errorf("%s %s: a runner error recorded %v", action, c.name, got.records)
		}
		if want.err == nil && len(want.records) < 2 {
			rep.Errorf("%s %s: the case recorded no operation", action, c.name)
		}
		w, g := procView(want), procView(got)
		for _, what := range []string{"return", "records", "commands", "vars", "logs"} {
			if w[what] != g[what] {
				rep.Errorf("%s %s: %s differ\nfrozen:   %s\ndeclared: %s", action, c.name, what, w[what], g[what])
			}
		}
	}
}

// registered is the handler the pack registers for action (v3_op_restart is
// a Go handler that runs the declared v3_op_restart_holder for a holder).
func registered(action string) tr.ActionHandlerFunc {
	if action == "v3_op_restart" {
		return v3OpRestart
	}
	return blockActions.Handler(action)
}

func checkProcEquivalent(t *testing.T, action string, frozen tr.ActionHandlerFunc, cases []eqCase) {
	t.Helper()
	checkProcEquivalentTo(t, t, action, frozen, cases)
}

// The holder of v1 at host 0 (ports 20010..20013) as the scripted node sees
// it: pid 5555 started 200, listening on its status and NVMe ports.
const ownListeners = "LISTEN 0 4096 127.0.0.1:20012 0.0.0.0:* users:((\"blockvolume\",pid=5555,fd=9))\nLISTEN 0 4096 127.0.0.1:20013 0.0.0.0:* users:((\"blockvolume\",pid=5555,fd=10))"

func statusOf(vol string, epoch int, healthy bool) eqAnswer {
	b, _ := json.Marshal(map[string]any{"VolumeID": vol, "Epoch": epoch, "Healthy": healthy, "AuthorityRole": "primary", "FrontendPrimaryReady": true})
	return eqAnswer{out: string(b)}
}

// attachRules is a good attach of v1, with the named rule's answers
// replaced (a rule not there is put first).
func attachRules(over map[string][]eqAnswer) []eqRule {
	base := []eqRule{
		{"v3ctl", []eqAnswer{{out: `{"outcome":"ok","volume":"tgt","layout_id":"` + eqLayout + `","store_ready":true,"call_ns":1}`}}},
		{"ss -Hltnp", []eqAnswer{{}, {out: ownListeners}}},
		{"mkdir -p", []eqAnswer{{}}},
		{"setsid", []eqAnswer{{out: "5555\n"}}},
		{"/proc/5555", []eqAnswer{{out: "start 200\n"}}},
		{"/own.sh record", []eqAnswer{{}}},
		{"/status?volume=v1", []eqAnswer{statusOf("v1", 1, true)}},
		{"/status?volume=tgt", []eqAnswer{statusOf("tgt", 1, true)}},
		{"nvme-fabrics", []eqAnswer{{}}},
		{"subsysnqn", []eqAnswer{{out: scanOne}}},
	}
	var extra []eqRule
	for k, as := range over {
		found := false
		for i := range base {
			if base[i].match == k {
				base[i].answers, found = as, true
			}
		}
		if !found {
			extra = append(extra, eqRule{k, as})
		}
	}
	return append(extra, base...)
}

func TestDeclaredAttachEquivalent(t *testing.T) {
	p := map[string]string{"volume": "v1"}
	with := func(kv ...string) map[string]string {
		out := map[string]string{"volume": "v1"}
		for i := 0; i+1 < len(kv); i += 2 {
			out[kv[i]] = kv[i+1]
		}
		return out
	}
	tgtListeners := strings.NewReplacer("20012", "20022", "20013", "20023").Replace(ownListeners)
	// (the ownership script's cases: TestDeclaredAttachLaunchesOwned)
	cases := []eqCase{
		{name: "ok", params: p, rules: attachRules(nil)},
		{name: "ok, layout resolved first", params: map[string]string{"volume": "tgt"}, rules: attachRules(map[string][]eqAnswer{"ss -Hltnp": {{}, {out: tgtListeners}}})},
		{name: "resolve refused", params: map[string]string{"volume": "tgt"}, rules: attachRules(map[string][]eqAnswer{"v3ctl": {{out: `{"outcome":"refused","volume":"tgt","error":"not created\nyet"}`, code: 1}}})},
		{name: "resolve garbage", params: map[string]string{"volume": "tgt"}, rules: attachRules(map[string][]eqAnswer{"v3ctl": {{out: "panic", code: 2}}})},
		{name: "resolve not run", params: map[string]string{"volume": "tgt"}, rules: attachRules(map[string][]eqAnswer{"v3ctl": {{err: broken}}})},
		{name: "an endpoint is held", params: p, rules: attachRules(map[string][]eqAnswer{"ss -Hltnp": {{out: "LISTEN 0 4096 127.0.0.1:20011 0.0.0.0:* users:((\"x\",pid=7,fd=3),(\"y\",pid=8,fd=4))"}}})},
		{name: "an endpoint is held by no one ss names", params: p, rules: attachRules(map[string][]eqAnswer{"ss -Hltnp": {{out: "LISTEN 0 4096 [::]:20010 [::]:*"}}})},
		{name: "ss fails", params: p, rules: attachRules(map[string][]eqAnswer{"ss -Hltnp": {{errOut: "ss: no\nmore", code: 1}}})},
		{name: "mkdir fails", params: p, rules: attachRules(map[string][]eqAnswer{"mkdir -p": {{errOut: "denied", code: 1}}})},
		{name: "launch fails", params: p, rules: attachRules(map[string][]eqAnswer{"setsid": {{errOut: "no pid file x\nmore", code: 1}}})},
		{name: "launch answers no pid", params: p, rules: attachRules(map[string][]eqAnswer{"setsid": {{out: "pid?"}}})},
		{name: "exits at once", params: p, rules: attachRules(map[string][]eqAnswer{"/proc/5555": {{out: "absent\n"}}})},
		{name: "identity unreadable", params: p, rules: attachRules(map[string][]eqAnswer{"/proc/5555": {{errOut: "x", code: 3}}})},
		// "recorded as owned" is a deliberate change (review P1): with the
		// ownership script the declared attach launches through the owning
		// launcher; its own test below (TestDeclaredAttachLaunchesOwned).
		// "ownership not recorded" is a deliberate change (review P1): the
		// declared attach stops and reaps the unowned child; its own test
		// below (TestDeclaredAttachStopsAChildItCannotOwn).
		{name: "exits before serving", params: p, rules: attachRules(map[string][]eqAnswer{"/proc/5555": {{out: "start 200\n"}, {out: "absent\n"}}})},
		{name: "not healthy, bound 0", params: with("ready_seconds", "0"), rules: attachRules(map[string][]eqAnswer{"/status?volume=v1": {statusOf("v1", 1, false)}})},
		{name: "another volume answers, bound 0", params: with("ready_seconds", "0"), rules: attachRules(map[string][]eqAnswer{"/status?volume=v1": {statusOf("v9", 1, true)}})},
		{name: "status not json, bound 0", params: with("ready_seconds", "0"), rules: attachRules(map[string][]eqAnswer{"/status?volume=v1": {{out: "<html>"}}})},
		{name: "status a string epoch, bound 0", params: with("ready_seconds", "0"), rules: attachRules(map[string][]eqAnswer{"/status?volume=v1": {{out: `{"VolumeID":"v1","Epoch":"1","Healthy":true,"AuthorityRole":"primary","FrontendPrimaryReady":true}`}}})},
		{name: "status keys in another case", params: p, rules: attachRules(map[string][]eqAnswer{"/status?volume=v1": {{out: `{"volumeid":"v1","epoch":2,"healthy":true,"authorityRole":"primary","FRONTENDPRIMARYREADY":true}`}}})},
		{name: "listeners another's, bound 0", params: with("ready_seconds", "0"), rules: attachRules(map[string][]eqAnswer{"ss -Hltnp": {{}, {out: strings.ReplaceAll(ownListeners, "5555", "777")}}})},
		{name: "ready on the second look", params: with("ready_seconds", "3"), rules: attachRules(map[string][]eqAnswer{"/status?volume=v1": {statusOf("v1", 1, false), statusOf("v1", 2, true)}})},
		{name: "connect fails", params: p, rules: attachRules(map[string][]eqAnswer{"nvme-fabrics": {{errOut: "invalid\nx", code: 1}}})},
		{name: "device scan unreadable", params: p, rules: attachRules(map[string][]eqAnswer{"subsysnqn": {{errOut: "boom", code: 3}}})},
		{name: "host 1", params: with("host", "1"), rules: attachRules(map[string][]eqAnswer{"ss -Hltnp": {{}, {out: strings.NewReplacer("20012", "20016", "20013", "20017").Replace(ownListeners)}}})},
		{name: "host out of range", params: with("host", "2"), rules: attachRules(nil)},
		{name: "host not a number", params: with("host", "x"), rules: attachRules(nil)},
		{name: "lock directories", params: p, vars: map[string]string{"lock_dirs_test_only": "true"}, rules: attachRules(nil)},
		{name: "a declared guest connect variant", params: p, vars: map[string]string{"guest_connect_variant": "fast_faults"},
			rules: attachRules(map[string][]eqAnswer{"fast_io_fail_tmo kato": {{out: "ctrl nvme3\nctrl_loss_tmo 60\nfast_io_fail_tmo 5\nkato 5\nreconnect_delay 10\nend\n"}}})},
		{name: "an undeclared guest connect", params: p, vars: map[string]string{"guest_connect_variant": "nope"}, rules: attachRules(nil)},
		{name: "durable_blocks given", params: with("durable_blocks", "64"), rules: attachRules(nil)},
		{name: "durable_blocks not a number", params: with("durable_blocks", "many"), rules: attachRules(nil)},
		{name: "expected refusal recorded", params: with("expect", "refused"), rules: attachRules(nil)},
	}
	// A recorded epoch: ready only above it.
	at3 := eqVolumes()
	at3[0].Epoch, at3[0].PID, at3[0].PIDStart = 3, "4242", "100"
	cases = append(cases,
		eqCase{name: "at the recorded epoch, bound 0", params: with("ready_seconds", "0"), vols: at3, rules: attachRules(map[string][]eqAnswer{"/status?volume=v1": {statusOf("v1", 3, true)}})},
		eqCase{name: "above the recorded epoch", params: p, vols: at3, rules: attachRules(map[string][]eqAnswer{"/status?volume=v1": {statusOf("v1", 4, true)}})},
	)
	cases = append(cases, commonErrorCases(p, attachRules(nil))...)
	checkProcEquivalent(t, "v3_op_attach", v3OpAttachFrozen, cases)
}

// The attach's invocation names its holder's periodic capture interval
// (--chunk-capture-interval), the default 0 when the step names none: an
// unknown cut's placement (the product reader's head_commit row) counts a
// holder with capture on as one whose HEAD a scheduled cut may move.
func TestAttachRecordsItsCaptureInterval(t *testing.T) {
	for _, tc := range []struct{ param, want string }{{"", "0"}, {"5m", "5m"}} {
		p := map[string]string{"volume": "v1", "guest_connect_variant": "csi_plain"}
		if tc.param != "" {
			p["chunk_capture_interval"] = tc.param
		}
		r := runEq(t, blockActions.Handler("v3_op_attach"), eqCase{name: "capture", params: p, vars: map[string]string{"guest_connect_variant": "csi_plain"}, rules: attachRules(nil)}, false)
		var got, sched, maint any = "(no invoke)", "(no invoke)", "(no invoke)"
		for _, rec := range r.records {
			if rec.Kind == tr.HistoryInvoke && rec.Verb == "attach" {
				got, sched, maint = rec.Args["chunk_capture_interval"], rec.Args["chunk_snapshot_schedule"], rec.Args["chunk_maintenance_interval"]
			}
		}
		if maint != "1h" {
			t.Errorf("param %q: the attach invoke records chunk_maintenance_interval %v, want the default 1h", tc.param, maint)
		}
		if got != tc.want || sched != "off" {
			t.Errorf("param %q: the attach invoke records chunk_capture_interval %v (want %q), chunk_snapshot_schedule %v (want off: the holder runs --chunk-snapshot-schedule off)", tc.param, got, tc.want, sched)
		}
	}
}

// faultVols: v1's holder runs as pid 4242 (start 100) at epoch 3; with
// killed, the runner killed it (its command line recorded).
func faultVols(killed bool) []*opVolume {
	vs := eqVolumes()
	vs[0].PID, vs[0].PIDStart, vs[0].Epoch = "4242", "100", 3
	vs[0].Extra = map[string]string{"intent": intentHeld}
	if killed {
		b, _ := json.Marshal(holderArgv)
		vs[0].Extra["killed_pid"], vs[0].Extra["argv"] = "4242", string(b)
	}
	vs[1].PID, vs[1].PIDStart = "4343", "300"
	return vs
}

func faultVars(t *testing.T, extra map[string]string) map[string]string {
	pol, err := parseUnit(testUnit)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(pol)
	out := map[string]string{specOrderVar: "v1 tgt", unitPolicyVar: string(b)}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func TestDeclaredKillEquivalent(t *testing.T) {
	vars := faultVars(t, nil)
	kill := func(name string, rules []eqRule, extra ...string) eqCase {
		p := map[string]string{"process": name, "kill_seconds": "1"}
		for i := 0; i+1 < len(extra); i += 2 {
			p[extra[i]] = extra[i+1]
		}
		return eqCase{name: name, params: p, vars: vars, vols: faultVols(false), rules: rules}
	}
	sent := eqAnswer{out: "sent " + cmdline(holderArgv) + "\n"}
	named := func(c eqCase, n string) eqCase { c.name = n; return c }
	cases := []eqCase{
		named(kill("blockvolume:0", []eqRule{{"kill -KILL", []eqAnswer{sent}}, {"/proc/4242", []eqAnswer{{out: "absent\n"}}}}), "holder ok"),
		named(kill("blockvolume:1", []eqRule{{"kill -KILL", []eqAnswer{sent}}, {"/proc/4343", []eqAnswer{{out: "absent\n"}}}}), "second holder ok"),
		named(kill("blockvolume:0", []eqRule{{"kill -KILL", []eqAnswer{sent}}, {"/proc/4242", []eqAnswer{{out: "start 100\n"}}}}, "kill_seconds", "0"), "still running"),
		named(kill("blockvolume:0", []eqRule{{"kill -KILL", []eqAnswer{sent}}, {"/proc/4242", []eqAnswer{{errOut: "x", code: 3}}}}, "kill_seconds", "0"), "unreadable after"),
		named(kill("blockvolume:0", []eqRule{{"kill -KILL", []eqAnswer{sent}}, {"/proc/4242", []eqAnswer{{out: "start 999\n"}}}}), "recycled pid"),
		named(kill("blockvolume:0", []eqRule{{"kill -KILL", []eqAnswer{{out: "gone\n"}}}}), "gone"),
		named(kill("blockvolume:0", []eqRule{{"kill -KILL", []eqAnswer{{errOut: "denied", code: 3}}}}), "identity unreadable"),
		named(kill("blockvolume:0", []eqRule{{"kill -KILL", []eqAnswer{{errOut: "no perm\nx", code: 4}}}}), "kill fails"),
		named(kill("blockvolume:0", []eqRule{{"kill -KILL", []eqAnswer{{out: "what"}}}}), "odd answer"),
		named(kill("blockvolume:0", []eqRule{{"kill -KILL", []eqAnswer{{err: broken}}}}), "not run"),
		named(kill("blockvolume:0", []eqRule{{"kill -KILL", []eqAnswer{{out: "sent !!"}}}, {"/proc/4242", []eqAnswer{{out: "absent\n"}}}}), "argv unreadable"),
		named(kill("blockmaster", []eqRule{{"cat /w/owned", []eqAnswer{{out: masterLedger}}}, {"kill -KILL", []eqAnswer{{out: "sent " + cmdline(masterArgv)}}}, {"/proc/77", []eqAnswer{{out: "absent\n"}}}}), "master by the ledger"),
		named(kill("blockmaster", []eqRule{{"cat /w/owned", []eqAnswer{{errOut: "no such file", code: 1}}}}), "ledger unreadable"),
		named(kill("blockmaster", []eqRule{{"cat /w/owned", []eqAnswer{{out: "77 blockmaster\n"}}}}), "ledger malformed"),
		named(kill("blockmaster", []eqRule{{"cat /w/owned", []eqAnswer{{out: "11 50 weed-master\n"}}}}), "no master in the ledger"),
		named(kill("blockvolume:2", nil), "no such index"),
		named(kill("nfs", nil), "unknown name"),
		named(kill("", nil), "no name"),
		named(kill("blockvolume:-0", nil), "signed index"),
		named(kill("blockvolume:0", []eqRule{{"kill -KILL", []eqAnswer{sent}}, {"/proc/4242", []eqAnswer{{out: "absent\n"}}}}, "expect", "refused"), "expected refusal recorded"),
		named(kill("blockvolume:0", nil, "expect", "ok"), "bad expect"),
	}
	noHolder := kill("blockvolume:0", nil)
	noHolder.name, noHolder.vols = "no holder recorded", eqVolumes()
	noStart := kill("blockvolume:0", nil)
	noStart.name = "no start time recorded"
	noStart.vols = faultVols(false)
	noStart.vols[0].PIDStart = ""
	master := kill("blockmaster", []eqRule{{"kill -KILL", []eqAnswer{{out: "sent " + cmdline(masterArgv)}}}, {"/proc/77", []eqAnswer{{out: "absent\n"}}}})
	master.name = "master from its record"
	b, _ := json.Marshal(faultProc{Name: "blockmaster", PID: "77", Start: "700"})
	master.vars = faultVars(t, map[string]string{masterVar: string(b)})
	cases = append(cases, noHolder, noStart, master)
	cases = append(cases, eqCase{name: "no history", params: map[string]string{"process": "blockvolume:0"}, vars: vars, vols: faultVols(false), noHistory: true},
		eqCase{name: "missing configuration", params: map[string]string{"process": "blockvolume:0"}, vars: faultVars(t, map[string]string{"filer": ""}), vols: faultVols(false)})
	checkProcEquivalent(t, "v3_op_kill", v3OpKillFrozen, cases)
}

func TestDeclaredRestartEquivalent(t *testing.T) {
	vars := faultVars(t, nil)
	// (with the ownership script the restart launches through the owning launcher: TestRestartHolderWithItsOwnCommandLine)
	restartRules := func(over map[string][]eqAnswer) []eqRule {
		base := []eqRule{
			{"/proc/4242", []eqAnswer{{out: "absent\n"}}},
			{"ss -Hltnp", []eqAnswer{{}, {out: ownListeners}}},
			{"mkdir -p", []eqAnswer{{}}},
			{"setsid", []eqAnswer{{out: "5555\n"}}},
			{"/proc/5555", []eqAnswer{{out: "start 200\n"}}},
			{"/own.sh record", []eqAnswer{{}}},
			{"/status?volume=v1", []eqAnswer{statusOf("v1", 3, true)}},
			{"nvme-fabrics", []eqAnswer{{}}},
			{"subsysnqn", []eqAnswer{{out: scanOne}}},
		}
		for k, as := range over {
			for i := range base {
				if base[i].match == k {
					base[i].answers = as
				}
			}
		}
		return base
	}
	c := func(name string, rules []eqRule, killed bool, extra ...string) eqCase {
		p := map[string]string{"process": "blockvolume:0", "ready_seconds": "2"}
		for i := 0; i+1 < len(extra); i += 2 {
			p[extra[i]] = extra[i+1]
		}
		return eqCase{name: name, params: p, vars: vars, vols: faultVols(killed), rules: rules}
	}
	cases := []eqCase{
		c("the kernel kept its controller", restartRules(nil), true),
		c("no controller left: connect", restartRules(map[string][]eqAnswer{"subsysnqn": {{out: "end\n"}, {out: scanOne}}}), true),
		c("scan unreadable", restartRules(map[string][]eqAnswer{"subsysnqn": {{errOut: "boom", code: 3}}}), true),
		c("connect fails", restartRules(map[string][]eqAnswer{"subsysnqn": {{out: "end\n"}}, "nvme-fabrics": {{errOut: "bad", code: 1}}}), true),
		c("an incomplete controller: no connect, then the device", restartRules(map[string][]eqAnswer{"subsysnqn": {{out: "ctrl nvme3\nend\n"}, {out: scanOne}}}), true),
		c("below the recorded epoch, bound 0", restartRules(map[string][]eqAnswer{"/status?volume=v1": {statusOf("v1", 2, true)}}), true, "ready_seconds", "0"),
		c("above the recorded epoch", restartRules(map[string][]eqAnswer{"/status?volume=v1": {statusOf("v1", 5, true)}}), true),
		c("not healthy, bound 0", restartRules(map[string][]eqAnswer{"/status?volume=v1": {statusOf("v1", 3, false)}}), true, "ready_seconds", "0"),
		c("exits at once", restartRules(map[string][]eqAnswer{"/proc/5555": {{out: "absent\n"}}}), true),
		c("an endpoint is held", restartRules(map[string][]eqAnswer{"ss -Hltnp": {{out: ownListeners}}}), true),
		c("launch fails", restartRules(map[string][]eqAnswer{"setsid": {{errOut: "no pid file", code: 1}}}), true),
		c("still running", restartRules(map[string][]eqAnswer{"/proc/4242": {{out: "start 100\n"}}}), true),
		c("state unreadable", restartRules(map[string][]eqAnswer{"/proc/4242": {{errOut: "x", code: 3}}}), true),
		c("never killed", restartRules(nil), false),
		c("unknown name", nil, true, "process", "nfs"),
		c("no such index", nil, true, "process", "blockvolume:7"),
		c("expected refusal recorded", restartRules(nil), true, "expect", "refused"),
	}
	noArgv := c("command line unknown", restartRules(nil), true)
	noArgv.vols[0].Extra["argv"] = "[]"
	stopped := c("killed, then stopped", restartRules(nil), true)
	stopped.vols[0].PID, stopped.vols[0].PIDStart = "", ""
	// The blockmaster: handed to its Go handler, which the frozen handler ran
	// inline (the spawn, the ledger, a master answer, then the unit).
	mk, _ := json.Marshal(faultProc{Name: "blockmaster", PID: "77", Start: "700", KilledPID: "77", Argv: masterArgv})
	masterRules := []eqRule{
		{"/proc/77", []eqAnswer{{out: "absent\n"}}},
		{"cat /w/owned", []eqAnswer{{out: masterLedger}, {out: masterLedger + "88 800 blockmaster-restart1\n"}}},
		{"/own.sh spawn", []eqAnswer{{out: "88\n"}}},
		{"/proc/88", []eqAnswer{{out: "start 800\n"}}},
		{"v3ctl", []eqAnswer{{out: `{"outcome":"refused","volume":"v1","error":"not created"}`, code: 1}}},
	}
	master := eqCase{name: "master", params: map[string]string{"process": "blockmaster", "ready_seconds": "2"}, vars: faultVars(t, map[string]string{masterVar: string(mk), "own_script": "/own.sh", "owner": "tok"}), vols: faultVols(false), rules: masterRules}
	masterNotKilled := master
	masterNotKilled.name = "master never killed"
	mn, _ := json.Marshal(faultProc{Name: "blockmaster", PID: "77", Start: "700"})
	masterNotKilled.vars = faultVars(t, map[string]string{masterVar: string(mn)})
	cases = append(cases, noArgv, stopped, master, masterNotKilled,
		eqCase{name: "no history", params: map[string]string{"process": "blockvolume:0"}, vars: vars, vols: faultVols(true), noHistory: true},
		eqCase{name: "master, no history", params: map[string]string{"process": "blockmaster"}, vars: vars, vols: faultVols(true), noHistory: true})
	checkProcEquivalent(t, "v3_op_restart", v3OpRestartFrozen, cases)
}

// Red controls: the check catches an attach that does not record the epoch
// and a kill that does not record the killed process; the green twin
// passes.
func TestProcessEquivalenceRedControls(t *testing.T) {
	for name, c := range map[string]struct {
		action string
		frozen tr.ActionHandlerFunc
		cs     []eqCase
	}{
		"attach that does not record the epoch it saw": {"v3_op_attach", func(ctx2 context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			out, err := v3OpAttachFrozen(ctx2, actx, act)
			v, _ := loadVolume(actx, "v1")
			v.Epoch = 0
			saveVolume(actx, v)
			return out, err
		}, []eqCase{{name: "ok", params: map[string]string{"volume": "v1"}, rules: attachRules(nil)}}},
		"kill that forgets the killed process": {"v3_op_kill", func(ctx2 context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			out, err := v3OpKillFrozen(ctx2, actx, act)
			v, _ := loadVolume(actx, "v1")
			delete(v.Extra, "killed_pid")
			saveVolume(actx, v)
			return out, err
		}, []eqCase{{name: "ok", params: map[string]string{"process": "blockvolume:0"}, vars: faultVars(t, nil), vols: faultVols(false),
			rules: []eqRule{{"kill -KILL", []eqAnswer{{out: "sent " + cmdline(holderArgv)}}}, {"/proc/4242", []eqAnswer{{out: "absent\n"}}}}}}},
	} {
		rep := &countReports{}
		checkProcEquivalentTo(t, rep, c.action, c.frozen, c.cs)
		if rep.n == 0 {
			t.Errorf("%s: not caught", name)
		}
		green := map[string]tr.ActionHandlerFunc{"v3_op_attach": v3OpAttachFrozen, "v3_op_kill": v3OpKillFrozen}[c.action]
		rep = &countReports{}
		checkProcEquivalentTo(t, rep, c.action, green, c.cs)
		if rep.n != 0 {
			t.Errorf("%s: green twin: %d reports", name, rep.n)
		}
	}
}

// withoutReadback sets aside a declared run's connect read-back: its
// command, its result field and the run's guest_connect record. And the
// fourth deliberate addition: a start that finds its holder gone reads
// that launch's exit record (declared.ExitRecordCmd, "exitrec=..."); the
// frozen handlers read none. Only the command is set aside: the cases
// answer it with no rule (no record), so a recorded exit_status would
// still differ here. Tested on its own (exit_status_test.go).
// maintenanceFlag is the attach's --chunk-maintenance-interval and its
// value in a recorded command, quoted or not.
var maintenanceFlag = regexp.MustCompile(` '?--chunk-maintenance-interval'? '?[0-9a-z]+'?`)

// maintenanceArgv is the same pair in a recorded command line (a JSON argv
// a subject keeps, its quotes escaped or not).
var maintenanceArgv = regexp.MustCompile(`,\\?"--chunk-maintenance-interval\\?",\\?"[0-9a-z]+\\?"`)

// The fourth deliberate addition: in a cgroup run the unit wrapper is
// placed in the run's daemon leaf before it exists (declared.WrapperLaunch;
// its own tests on the kernel, cgroup_place_linux_test.go). Set aside: the
// placing shell in front of the wrapper's setsid, and the launch's look at
// the refused placement's reason.
var (
	wrapperPlace  = regexp.MustCompile(`sh -c '[^']*' sh "\$\{SWT_DAEMON_CGROUP:-\}" ('[^']*'|\S+) `)
	wrapperRefuse = regexp.MustCompile(`\[ -s ('[^']*'|\S+) \] && \{ cat ('[^']*'|\S+) >&2; exit 1; \}; `)
)

func withoutReadback(r eqRun) eqRun {
	var calls []string
	for _, c := range r.calls {
		if strings.HasPrefix(c, "exitrec=") {
			continue
		}
		if !strings.Contains(c, "fast_io_fail_tmo kato") {
			// The third deliberate addition: the holder's maintenance
			// interval on its command line (the frozen handler passes none,
			// so the product default, 1h, the attach's default too).
			if strings.Contains(c, "cannot be moved into the daemon leaf") {
				c = wrapperRefuse.ReplaceAllString(wrapperPlace.ReplaceAllString(c, "setsid sh -c "), "")
			}
			calls = append(calls, maintenanceFlag.ReplaceAllString(c, ""))
		}
	}
	r.calls = calls
	if r.vars != nil {
		vars := map[string]string{}
		for k, v := range r.vars {
			vars[k] = maintenanceArgv.ReplaceAllString(v, "")
		}
		r.vars = vars
	}
	var recs []tr.HistoryRecord
	renum := map[uint64]uint64{}
	for _, rec := range r.records {
		if rec.Verb == "guest_connect" {
			continue
		}
		if rec.Kind == tr.HistoryComplete {
			delete(rec.Result, "guest_connect_effective")
		}
		if rec.Kind == tr.HistoryInvoke && rec.Verb == "attach" && rec.Args != nil {
			// The second deliberate addition: the attach names its periodic
			// capture interval and its snapshot schedule (an unknown cut's
			// placement reads them), tested on their own
			// (TestAttachRecordsItsCaptureInterval).
			args := map[string]any{}
			for k, v := range rec.Args {
				if k != "chunk_capture_interval" && k != "chunk_snapshot_schedule" && k != "chunk_maintenance_interval" {
					args[k] = v
				}
			}
			rec.Args = args
		}
		renum[rec.Seq] = uint64(len(recs) + 1)
		rec.Seq = renum[rec.Seq]
		if rec.Of != 0 {
			rec.Of = renum[rec.Of]
		}
		recs = append(recs, rec)
	}
	r.records = recs
	return r
}

// The blockmaster restart records the wall time of the master's start,
// just after the spawn holds its port (started_wall_ns, the clock nowFn
// reads), for the checkers' bound on a lease expiry across the restart
// (checks.json across_master_restart). Only the master restart: a holder's
// restart records none.
func TestMasterRestartRecordsItsWallTime(t *testing.T) {
	defer func(f func() time.Time) { nowFn = f }(nowFn)
	at := time.Unix(1800000000, 0)
	nowFn = func() time.Time { return at }
	mk, _ := json.Marshal(faultProc{Name: "blockmaster", PID: "77", Start: "700", KilledPID: "77", Argv: masterArgv})
	c := eqCase{name: "master", params: map[string]string{"process": "blockmaster", "ready_seconds": "2"},
		vars: faultVars(t, map[string]string{masterVar: string(mk), "own_script": "/own.sh", "owner": "tok"}), vols: faultVols(false),
		rules: []eqRule{
			{"/proc/77", []eqAnswer{{out: "absent\n"}}},
			{"cat /w/owned", []eqAnswer{{out: masterLedger}, {out: masterLedger + "88 800 blockmaster-restart1\n"}}},
			{"/own.sh spawn", []eqAnswer{{out: "88\n"}}},
			{"/proc/88", []eqAnswer{{out: "start 800\n"}}},
			{"v3ctl", []eqAnswer{{out: `{"outcome":"refused","volume":"v1","error":"not created"}`, code: 1}}},
		}}
	r := runEq(t, registered("v3_op_restart"), c, false)
	var got any
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryComplete && rec.Verb == "restart" {
			got = rec.Result["started_wall_ns"]
		}
	}
	if r.err != nil || got != float64(at.UnixNano()) {
		t.Fatalf("%v: started_wall_ns %v, want %d", r.err, got, at.UnixNano())
	}
}

// R2: the typed swap step. v3_op_swap restarts the killed blockmaster with
// argv[0] from swap_bin_dir (the rest of its command line unchanged), and
// the running executable must hash to the new directory's SHA256SUMS line:
// checked by its hash, not its path. Red controls: a running binary whose
// hash is not the new one is unknown, never ok; a swap with no directory is
// the runner's error (nothing recorded).
func TestMasterSwapIsCheckedByTheBinarysHash(t *testing.T) {
	newHash := strings.Repeat("ab", 32)
	run := func(hashes string, params map[string]string) eqRun {
		mk, _ := json.Marshal(faultProc{Name: "blockmaster", PID: "77", Start: "700", KilledPID: "77", Argv: masterArgv})
		c := eqCase{name: "swap", params: params,
			vars: faultVars(t, map[string]string{masterVar: string(mk), "own_script": "/own.sh", "owner": "tok"}), vols: faultVols(false),
			rules: []eqRule{
				{"sha256sum < /proc/88/exe", []eqAnswer{{out: hashes}}},
				{"/proc/77", []eqAnswer{{out: "absent\n"}}},
				{"cat /w/owned", []eqAnswer{{out: masterLedger}, {out: masterLedger + "88 800 blockmaster-restart1\n"}}},
				{"/own.sh spawn", []eqAnswer{{out: "88\n"}}},
				{"stall_absent", []eqAnswer{{out: "stall_absent=1\n"}}},
				{"/proc/88", []eqAnswer{{out: "start 800\n"}}},
				{"v3ctl", []eqAnswer{{out: `{"outcome":"refused","volume":"v1","error":"not created"}`, code: 1}}},
			}}
		return runEq(t, v3OpSwap, c, false)
	}
	complete := func(r eqRun) tr.HistoryRecord {
		for _, rec := range r.records {
			if rec.Kind == tr.HistoryComplete && rec.Verb == "restart" {
				return rec
			}
		}
		t.Fatalf("no restart completion: %+v", r.records)
		return tr.HistoryRecord{}
	}
	spawned := func(r eqRun) string {
		for _, c := range r.calls {
			if strings.Contains(c, "/own.sh spawn") {
				return c
			}
		}
		return ""
	}
	r := run(newHash+" "+newHash+"\n", map[string]string{"process": "blockmaster", "ready_seconds": "2", "swap_bin_dir": "/w/bin/new"})
	rec := complete(r)
	if r.err != nil || rec.Outcome != tr.OutcomeOK || rec.Result["exe_sha256"] != newHash || !strings.Contains(spawned(r), "-- /w/bin/new/blockmaster --listen 127.0.0.1:21003") {
		t.Fatalf("swap: %v %+v spawn %q", r.err, rec, spawned(r))
	}
	r = run(strings.Repeat("cd", 32)+" "+newHash+"\n", map[string]string{"process": "blockmaster", "ready_seconds": "2", "swap_bin_dir": "/w/bin/new"})
	if rec := complete(r); rec.Outcome != tr.OutcomeUnknown || !strings.Contains(fmt.Sprint(rec.Result["detail"]), "binary swap: pid 88 runs a binary of sha256 "+strings.Repeat("cd", 32)) {
		t.Fatalf("wrong binary: %+v", rec)
	}
	if r := run("", map[string]string{"process": "blockmaster"}); r.err == nil || !strings.Contains(r.err.Error(), "swap_bin_dir") || len(r.records) != 1 || r.records[0].Kind != tr.HistoryEnd {
		t.Fatalf("no directory: %v %+v", r.err, r.records)
	}
}

// R3: the graceful master stop. SIGTERM by the recorded identity (its
// command line read first), a wait until gone, and the exit status the
// spawn's waiter recorded as the answer: ok on 0. Then the stopped master
// may be restarted onto the new binaries (v3_op_swap). Red controls: a
// non-zero exit status is unknown, never ok; no status recorded is
// unknown; a master already gone (nothing sent) is refused; a master the
// runner already stopped is refused.
func TestGracefulMasterStopAnswersByTheExitStatus(t *testing.T) {
	run := func(exit string, gone bool, killed string) (eqRun, tr.HistoryRecord) {
		mk, _ := json.Marshal(faultProc{Name: "blockmaster", PID: "77", Start: "700", KilledPID: killed})
		term := eqAnswer{out: "sent " + cmdline(masterArgv) + "\n"}
		if gone {
			term = eqAnswer{out: "gone\n"}
		}
		exitAns := []eqAnswer{{out: exit}}
		if exit == "" {
			exitAns = []eqAnswer{{code: 1}}
		}
		c := eqCase{name: "stop", params: map[string]string{"stop_seconds": "2"},
			vars: faultVars(t, map[string]string{masterVar: string(mk), "own_script": "/own.sh", "owner": "tok"}), vols: faultVols(false),
			rules: []eqRule{
				{"kill -TERM 77", []eqAnswer{term}},
				{"/proc/77", []eqAnswer{{out: "absent\n"}}},
				{"cat /w/owned", []eqAnswer{{out: masterLedger}}},
				{"cat /w/log/blockmaster.77.exit", exitAns},
			}}
		r := runEq(t, v3OpStopMaster, c, false)
		for _, rec := range r.records {
			if rec.Kind == tr.HistoryComplete {
				return r, rec
			}
		}
		t.Fatalf("no completion: %v %+v", r.err, r.records)
		return r, tr.HistoryRecord{}
	}
	r, rec := run("0 1800000000000000000\n", false, "")
	var p faultProc
	_ = json.Unmarshal([]byte(r.vars[masterVar]), &p)
	if r.err != nil || rec.Outcome != tr.OutcomeOK || rec.Verb != "kill" || rec.Result["exit_status"] != float64(0) || p.KilledPID != "77" || strings.Join(p.Argv, " ") != strings.Join(masterArgv, " ") {
		t.Fatalf("green: %v %+v %+v", r.err, rec, p)
	}
	var inv tr.HistoryRecord
	for _, x := range r.records {
		if x.Kind == tr.HistoryInvoke {
			inv = x
		}
	}
	if inv.Op != "Env.Kill" || inv.Args["signal"] != "TERM" || inv.Args["process"] != "blockmaster" {
		t.Fatalf("recorded as %+v", inv)
	}
	if _, rec := run("1 1800000000000000000\n", false, ""); rec.Outcome != tr.OutcomeUnknown || !strings.Contains(fmt.Sprint(rec.Result["detail"]), "exited with status 1 on SIGTERM") {
		t.Fatalf("status 1: %+v", rec)
	}
	if _, rec := run("", false, ""); rec.Outcome != tr.OutcomeUnknown || !strings.Contains(fmt.Sprint(rec.Result["detail"]), "no exit status was recorded") {
		t.Fatalf("no status: %+v", rec)
	}
	if _, rec := run("0 1\n", true, ""); rec.Outcome != tr.OutcomeRefused || !strings.Contains(fmt.Sprint(rec.Result["detail"]), "nothing sent") {
		t.Fatalf("already gone: %+v", rec)
	}
	if _, rec := run("0 1\n", false, "77"); rec.Outcome != tr.OutcomeRefused || !strings.Contains(fmt.Sprint(rec.Result["detail"]), "already stopped by the runner") {
		t.Fatalf("already stopped: %+v", rec)
	}
}

// R3: the planned return to the same host. v3_op_move_same is v3_op_move
// with the volume's OWN host as the target (server, data and control
// addresses), its own request id, the same op and verb, and it leaves the
// current host unchanged. Red controls, on the description: no word of it
// names the next host, and it sets no volume.cur.
func TestMoveSameTargetsTheVolumesOwnHost(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("product", "actions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Actions []map[string]any `json:"actions"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	var same, move map[string]any
	for _, a := range doc.Actions {
		switch a["action"] {
		case "v3_op_move_same":
			same = a
		case "v3_op_move":
			move = a
		}
	}
	if same == nil || move == nil {
		t.Fatal("v3_op_move_same or v3_op_move missing")
	}
	if same["op"] != move["op"] || same["verb"] != move["verb"] {
		t.Fatalf("op %v verb %v, the move's %v %v", same["op"], same["verb"], move["op"], move["verb"])
	}
	raw, _ := json.Marshal(same)
	text := string(raw)
	for _, w := range []string{`"--target-host","{{volume.server}}","--target-data","{{volume.data_addr}}","--target-ctrl","{{volume.ctrl_addr}}"`, `"5":"{{volume.server}}"`, `-return-{{volume.epoch}}`} {
		if !strings.Contains(text, w) {
			t.Errorf("v3_op_move_same lacks %s", w)
		}
	}
	if strings.Contains(text, "next_") || strings.Contains(text, `"volume.cur"`) {
		t.Errorf("v3_op_move_same names the next host or changes volume.cur: %s", text)
	}
}

// R2 addition, the master: a restart records the build the relaunched
// blockmaster runs, and a swap by rename (check_bin_dir, argv unchanged) is
// checked against the new build. Red controls: the swapped master's record
// carries the NEW product.sha; old bytes at the path are unknown.
func TestMasterRecordsTheBuildItRuns(t *testing.T) {
	newSha := strings.Repeat("1", 40)
	hash := strings.Repeat("ab", 32)
	run := func(check string) (eqRun, tr.HistoryRecord) {
		mk, _ := json.Marshal(faultProc{Name: "blockmaster", PID: "77", Start: "700", KilledPID: "77", Argv: masterArgv})
		c := eqCase{name: "build", params: map[string]string{"process": "blockmaster", "ready_seconds": "2", "check_bin_dir": "/w/bin/new"},
			vars: faultVars(t, map[string]string{masterVar: string(mk), "own_script": "/own.sh", "owner": "tok", "builds": "/w/bin/old /w/bin/new"}), vols: faultVols(false),
			rules: []eqRule{
				{"for d in", []eqAnswer{{out: hash + " " + newSha + " /w/bin/new\n"}}},
				{"sha256sum < /proc/88/exe", []eqAnswer{{out: check}}},
				{"/proc/77", []eqAnswer{{out: "absent\n"}}},
				{"cat /w/owned", []eqAnswer{{out: masterLedger}, {out: masterLedger + "88 800 blockmaster-restart1\n"}}},
				{"/own.sh spawn", []eqAnswer{{out: "88\n"}}},
				{"stall_absent", []eqAnswer{{out: "stall_absent=1\n"}}},
				{"/proc/88", []eqAnswer{{out: "start 800\n"}}},
				{"v3ctl", []eqAnswer{{out: `{"outcome":"refused","volume":"v1","error":"not created"}`, code: 1}}},
			}}
		r := runEq(t, v3OpSwap, c, false)
		for _, rec := range r.records {
			if rec.Kind == tr.HistoryComplete && rec.Verb == "restart" {
				return r, rec
			}
		}
		t.Fatalf("no restart completion: %v", r.err)
		return r, tr.HistoryRecord{}
	}
	r, rec := run(hash + " " + hash + "\n")
	var p faultProc
	_ = json.Unmarshal([]byte(r.vars[masterVar]), &p)
	spawn := ""
	for _, c := range r.calls {
		if strings.Contains(c, "/own.sh spawn") {
			spawn = c
		}
	}
	if rec.Outcome != tr.OutcomeOK || rec.Result["build"] != newSha || p.Build != newSha || !strings.Contains(spawn, "-- /w/bin/blockmaster --listen") {
		t.Fatalf("renamed in place: %+v build %q spawn %q", rec, p.Build, spawn)
	}
	if _, rec := run(hash + " " + strings.Repeat("cd", 32) + "\n"); rec.Outcome != tr.OutcomeUnknown {
		t.Fatalf("old bytes at the path: %+v", rec)
	}
}

// v3_op_install: the in-place swap. One shell checks from/NAME against
// from/SHA256SUMS, copies it beside to/NAME, renames it over (mv -f, one
// rename), checks to/NAME's hash again and prints it with the new build's
// product.sha; the step records binary_install with both. Red controls: a
// failed check is the runner's error and records nothing; a name outside
// the four binaries, or from equal to to, is refused before any call.
func TestInstallRenamesTheNewBinaryOverAndRecordsItsBuild(t *testing.T) {
	newSha, hash := strings.Repeat("1", 40), strings.Repeat("ab", 32)
	run := func(params map[string]string, out eqAnswer) eqRun {
		c := eqCase{name: "install", params: params, vars: faultVars(t, map[string]string{"bin_dir": "/w/bin/host"}), vols: faultVols(false),
			rules: []eqRule{{"mv -f", []eqAnswer{out}}}}
		return runEq(t, v3OpInstall, c, false)
	}
	r := run(map[string]string{"name": "blockvolume", "from": "/w/bin/new"}, eqAnswer{out: hash + " " + newSha + "\n"})
	var rec tr.HistoryRecord
	for _, x := range r.records {
		if x.Verb == "binary_install" {
			rec = x
		}
	}
	if r.err != nil || rec.Result["product_sha"] != newSha || rec.Result["sha256"] != hash || rec.Result["to"] != "/w/bin/host" || len(r.calls) != 1 ||
		!strings.Contains(r.calls[0], "mv -f /w/bin/host/.blockvolume.install.") || !strings.Contains(r.calls[0], " /w/bin/host/blockvolume;") {
		t.Fatalf("%v %+v %q", r.err, rec, r.calls)
	}
	if r := run(map[string]string{"name": "blockvolume", "from": "/w/bin/new"}, eqAnswer{code: 3, errOut: "blockvolume is x, its SHA256SUMS says y"}); r.err == nil || len(r.records) != 1 {
		t.Fatalf("a failed check: %v %+v", r.err, r.records)
	}
	for _, p := range []map[string]string{{"name": "weed", "from": "/w/bin/new"}, {"name": "blockvolume", "from": "/w/bin/host"}} {
		if r := run(p, eqAnswer{}); r.err == nil || len(r.calls) != 0 {
			t.Errorf("%v: %v %q", p, r.err, r.calls)
		}
	}
}

// v3_op_cut (T5 in_place, r2.496): `ops chunk cut` of the volume at its
// holder's status address, recorded as a cut (HolderInterface.Commit).
// Exit 0 is ok. Red controls: a non-ok answer is recorded as such, decided
// by the outcome table (volume_not_served: refused, answered before the
// cut; any other code: unknown, the cut may have committed), and never
// fails the step: the handler answers without an error, so the upgrade
// goes on.
func TestCutIsRecordedAndNeverStopsTheRun(t *testing.T) {
	run := func(a eqAnswer) (eqRun, string) {
		r := runEq(t, blockActions.Handler("v3_op_cut"), eqCase{name: "cut", params: map[string]string{"volume": "v1"},
			rules: []eqRule{{"ops chunk cut", []eqAnswer{a}}}}, true)
		for _, rec := range r.records {
			if rec.Kind == tr.HistoryComplete {
				return r, rec.Outcome
			}
		}
		return r, ""
	}
	r, out := run(eqAnswer{out: `{"headGen":5,"cutLSN":9}`})
	if r.err != nil || out != tr.OutcomeOK || r.ret["value"] != tr.OutcomeOK || len(r.calls) == 0 || !strings.Contains(r.calls[0], "ops chunk cut --volume v1 --status-addr ") {
		t.Fatalf("ok: %v %q %v %q", r.err, out, r.ret, r.calls)
	}
	var inv tr.HistoryRecord
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryInvoke {
			inv = rec
		}
	}
	if inv.Op != "HolderInterface.Commit" || inv.Verb != "cut" {
		t.Fatalf("recorded as %+v", inv)
	}
	for code, want := range map[string]string{"volume_not_served": tr.OutcomeRefused, "remote_unavailable": tr.OutcomeUnknown} {
		r, out := run(eqAnswer{out: `{"code":"` + code + `","message":"x","retryable":true}`, code: 1})
		if r.err != nil || out != want || r.ret["value"] != want {
			t.Errorf("%s: %v %q %v", code, r.err, out, r.ret)
		}
	}
}

// The run header records whether the product loop is on, empty (off)
// included; a step that leaves the field out is refused, not defaulted.
func TestRunHeaderRecordsTheProductLoop(t *testing.T) {
	run := func(params map[string]string) ([]tr.HistoryRecord, error) {
		p := filepath.Join(t.TempDir(), "h.jsonl")
		h, err := tr.OpenHistory(p)
		if err != nil {
			t.Fatal(err)
		}
		actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
		_, rerr := v3RunHeader(context.Background(), actx, tr.Action{Params: params})
		h.Close()
		var obs []tr.HistoryRecord
		for _, r := range records(t, p) {
			if r.Kind == tr.HistoryObserve {
				obs = append(obs, r)
			}
		}
		return obs, rerr
	}
	for _, v := range []string{"", "30s"} {
		recs, err := run(map[string]string{"product_loop_interval": v})
		if err != nil || len(recs) != 1 || recs[0].Verb != "run_header" || recs[0].Result["product_loop_interval"] != v {
			t.Errorf("%q: %+v %v", v, recs, err)
		}
	}
	if recs, err := run(map[string]string{}); err == nil || len(recs) != 0 {
		t.Errorf("a header without product_loop_interval: %+v %v", recs, err)
	}
	// A declared deviation is recorded as given; none given, none recorded.
	dev := "the holder-host identity check (INV-AUTH-HOLDER-IDENTITY-001) is not exercised; host 0 is registered with the relay's address too"
	if recs, err := run(map[string]string{"product_loop_interval": "", "deviation": dev}); err != nil || len(recs) != 1 || recs[0].Result["deviation"] != dev {
		t.Errorf("a header with a deviation: %+v %v", recs, err)
	}
	if recs, _ := run(map[string]string{"product_loop_interval": ""}); len(recs) != 1 {
		t.Fatalf("a header: %+v", recs)
	} else if _, ok := recs[0].Result["deviation"]; ok {
		t.Errorf("a deviation recorded that no step gave: %+v", recs[0].Result)
	} else if _, ok := recs[0].Result["master_same_host"]; ok {
		t.Errorf("master_same_host recorded that no step gave: %+v", recs[0].Result)
	}
	// The master's lease settings (X7 derives the holders' validity floor
	// from them): recorded in ns when given; a value that is not a positive
	// duration refuses the step; none given, none recorded. (The history
	// reads numbers back as JSON floats.)
	if recs, err := run(map[string]string{"product_loop_interval": "", "workspace_ttl": "30s", "workspace_max_clock_skew": "20s"}); err != nil || len(recs) != 1 ||
		recs[0].Result["workspace_ttl_ns"] != float64(30e9) || recs[0].Result["workspace_max_clock_skew_ns"] != float64(20e9) {
		t.Errorf("a header with the lease settings: %+v %v", recs, err)
	}
	for _, bad := range []string{"0s", "-5s", "20"} {
		if recs, err := run(map[string]string{"product_loop_interval": "", "workspace_max_clock_skew": bad}); err == nil || len(recs) != 0 {
			t.Errorf("a header with skew %q: %+v %v, want refused", bad, recs, err)
		}
	}
	if recs, _ := run(map[string]string{"product_loop_interval": ""}); len(recs) != 1 {
		t.Fatalf("a header: %+v", recs)
	} else if _, ok := recs[0].Result["workspace_ttl_ns"]; ok {
		t.Errorf("a ttl recorded that no step gave: %+v", recs[0].Result)
	}
	// The upgrade scenario's cell, recorded as given (UP reads which gate
	// rows the run exercises from it); none given, none recorded.
	if recs, err := run(map[string]string{"product_loop_interval": "", "upgrade_cell": "rolling"}); err != nil || len(recs) != 1 || recs[0].Result["upgrade_cell"] != "rolling" {
		t.Errorf("a header with an upgrade cell: %+v %v", recs, err)
	}
	if recs, _ := run(map[string]string{"product_loop_interval": ""}); len(recs) != 1 {
		t.Fatalf("a header: %+v", recs)
	} else if _, ok := recs[0].Result["upgrade_cell"]; ok {
		t.Errorf("an upgrade cell recorded that no step gave: %+v", recs[0].Result)
	}
	// The upgrade scenario's back cell, recorded whenever a step gives it,
	// empty included: "" declares a run with no back cell (gate row 2), and
	// UP reads items 2-4 as not applicable there; no param, no field.
	if recs, err := run(map[string]string{"product_loop_interval": "", "upgrade_back": ""}); err != nil || len(recs) != 1 {
		t.Errorf("a header with an empty upgrade back: %+v %v", recs, err)
	} else if v, ok := recs[0].Result["upgrade_back"]; !ok || v != "" {
		t.Errorf("an empty upgrade back not recorded as given: %+v", recs[0].Result)
	}
	if recs, err := run(map[string]string{"product_loop_interval": "", "upgrade_back": "after_cut"}); err != nil || len(recs) != 1 || recs[0].Result["upgrade_back"] != "after_cut" {
		t.Errorf("a header with an upgrade back: %+v %v", recs, err)
	}
	if recs, _ := run(map[string]string{"product_loop_interval": ""}); len(recs) != 1 {
		t.Fatalf("a header: %+v", recs)
	} else if _, ok := recs[0].Result["upgrade_back"]; ok {
		t.Errorf("an upgrade back recorded that no step gave: %+v", recs[0].Result)
	}
	// The master's clock against the runner's, typed.
	recs, err := run(map[string]string{"product_loop_interval": "", "master_same_host": "false", "master_clock_offset_ns": "-1500", "master_clock_offset_err_ns": "200"})
	if err != nil || len(recs) != 1 || recs[0].Result["master_same_host"] != false || recs[0].Result["master_clock_offset_ns"] != float64(-1500) || recs[0].Result["master_clock_offset_err_ns"] != float64(200) {
		t.Errorf("the clock fields: %+v %v", recs, err)
	}
	for k, v := range map[string]string{"master_same_host": "maybe", "master_clock_offset_ns": "1.5", "master_clock_offset_err_ns": "-1"} {
		if _, err := run(map[string]string{"product_loop_interval": "", k: v}); err == nil {
			t.Errorf("%s %q was recorded", k, v)
		}
	}
}

// Review P1 (re-read 6101291130): with the ownership script, the declared
// attach launches through the owning launcher (m0-own.sh spawn), which puts
// the child in the run's ledger before it prints the pid, or kills and reaps
// it: the runner never runs a separate ledger record, and its exit status is
// read from WORK/log/NAME.PID.exit. A launcher that refuses (it could not
// own the child) is answered unknown, saying none is left unowned; the
// runner kills nothing by a bare pid.
func TestDeclaredAttachLaunchesOwned(t *testing.T) {
	own := map[string]string{"own_script": "/own.sh", "owner": "tok", "guest_connect_variant": "csi_plain"}
	rules := attachRules(map[string][]eqAnswer{"/own.sh spawn": {{out: "5555\n"}}})
	r := runEq(t, blockActions.Handler("v3_op_attach"), eqCase{name: "own", params: map[string]string{"volume": "v1"}, vars: own, rules: rules}, false)
	var done tr.HistoryRecord
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryComplete {
			done = rec
		}
	}
	spawn, record, setsid := "", false, false
	for _, c := range r.calls {
		if strings.Contains(c, "/own.sh spawn") {
			spawn = c
		}
		record = record || strings.Contains(c, "/own.sh record")
		setsid = setsid || strings.HasPrefix(c, "setsid sh -c")
	}
	if done.Outcome != tr.OutcomeOK || !strings.Contains(spawn, "/own.sh spawn /w tok blockvolume-a-v1 --log ") || !strings.Contains(spawn, " -- /w/bin/blockvolume ") || record || setsid {
		t.Fatalf("the owned launch: %+v spawn %q record %v setsid %v", done, spawn, record, setsid)
	}
	v, err := loadVolume(&tr.ActionContext{Vars: r.vars}, "v1")
	if err != nil || v.Extra["exit_file"] != "/w/log/blockvolume-a-v1.5555.exit" {
		t.Errorf("exit file %q %v", v.Extra["exit_file"], err)
	}
	// The launcher refuses: unknown, nothing killed by the runner.
	rules = attachRules(map[string][]eqAnswer{"/own.sh spawn": {{errOut: "m0-own: blockvolume-a-v1 not started: not owned", code: 1}}})
	r = runEq(t, blockActions.Handler("v3_op_attach"), eqCase{name: "own", params: map[string]string{"volume": "v1"}, vars: own, rules: rules}, false)
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryComplete {
			done = rec
		}
	}
	for _, c := range r.calls {
		if strings.Contains(c, "kill -") {
			t.Errorf("the runner killed after a refused launch: %q", c)
		}
	}
	if done.Outcome != tr.OutcomeUnknown || !strings.Contains(fmt.Sprint(done.Result["detail"]), "none is left unowned") {
		t.Fatalf("a refused launch: %+v", done)
	}
}

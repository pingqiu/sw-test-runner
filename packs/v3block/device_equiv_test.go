package v3block

// Equivalence of the declared device actions (v3_op_write, v3_op_read,
// v3_op_flush) with the Go handlers they replaced (frozen_device_test.go).
// Both run on a simulated host over the same scripted node answers (the
// frozen handlers ran their I/O detached too), and the test requires the
// identical commands in the same order, the identical history records (the
// clock aside), return value, log lines and runner state (vars). A poll's
// repeat count is the clock's, so consecutive repeats of one command count
// once. A runner error must be a runner error in both.

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

type devCase struct {
	eqCase
	// stuck never answers a command holding it (a dead device).
	stuck      string
	unkillable bool
	// wrap, when set, stands between the runner and the sim host (a node
	// that answers the detached protocol its own way).
	wrap func(runner) runner
}

// squeeze drops consecutive repeats of one command, and of one poll round
// (a run of up to 8 commands repeated at once): how many rounds a poll takes
// within its bound is the clock's.
func squeeze(calls []string) []string {
	out := append([]string(nil), calls...)
	for changed := true; changed; {
		changed = false
		for k := 1; k <= 8 && !changed; k++ {
			for i := 0; i+2*k <= len(out); i++ {
				if slices.Equal(out[i:i+k], out[i+k:i+2*k]) {
					out = append(out[:i+k], out[i+2*k:]...)
					changed = true
					break
				}
			}
		}
	}
	return out
}

func runDev(t *testing.T, h tr.ActionHandlerFunc, c devCase) eqRun {
	t.Helper()
	node := &eqNode{rules: c.rules, n: make([]int, len(c.rules))}
	var inner runner = node
	if c.stuck != "" {
		inner = stuckOn{match: c.stuck, inner: node}
	}
	old := opNode
	opNode = func(*tr.ActionContext, string) (runner, error) {
		var host runner = &declared.SimHost{Inner: inner, Unkillable: c.unkillable}
		if c.wrap != nil {
			host = c.wrap(host)
		}
		return host, nil
	}
	defer func() { opNode = old }()
	vars := eqBaseVars()
	vols := c.vols
	if vols == nil {
		vols = eqVolumes()
	}
	var r eqRun
	actx := &tr.ActionContext{Vars: vars, Log: func(f string, a ...interface{}) { r.logs = append(r.logs, fmt.Sprintf(f, a...)) }}
	for _, v := range vols {
		saveVolume(actx, v)
	}
	for k, v := range c.vars {
		if v == "" {
			delete(vars, k)
		} else {
			vars[k] = v
		}
	}
	p := filepath.Join(t.TempDir(), "history.jsonl")
	if !c.noHistory {
		hist, err := tr.OpenHistory(p)
		if err != nil {
			t.Fatal(err)
		}
		actx.History = hist
	}
	params := map[string]string{}
	for k, v := range c.params {
		params[k] = v
	}
	r.ret, r.err = h(context.Background(), actx, tr.Action{Params: params})
	if actx.History != nil {
		// The run's end: abandoned children are recorded as both would.
		if err := declared.Check(context.Background(), nil, actx.History, true); err != nil {
			t.Fatal(err)
		}
		if err := actx.History.Close(); err != nil {
			t.Fatal(err)
		}
		for _, rec := range records(t, p) {
			rec.MonoNs = 0
			r.records = append(r.records, rec)
		}
	}
	r.calls, r.vars = squeeze(node.calls), vars
	return r
}

// reporter is the part of *testing.T the check reports through (a red
// control counts its reports).
type reporter interface {
	Helper()
	Errorf(format string, args ...any)
}

func checkDevEquivalent(t *testing.T, action string, frozen tr.ActionHandlerFunc, cases []devCase) {
	t.Helper()
	checkDevEquivalentTo(t, t, action, frozen, cases)
}

func checkDevEquivalentTo(t *testing.T, rep reporter, action string, frozen tr.ActionHandlerFunc, cases []devCase) {
	t.Helper()
	checkDevEquivalentAs(t, rep, action, frozen, cases, nil)
}

// checkDevEquivalentAs is checkDevEquivalentTo with a deliberate change:
// fix checks what the declared run adds and turns it into the frozen
// handler's run (a measured value cannot be predicted, only checked).
func checkDevEquivalentAs(t *testing.T, rep reporter, action string, frozen tr.ActionHandlerFunc, cases []devCase, fix func(reporter, string, *eqRun)) {
	t.Helper()
	h := blockActions.Handler(action)
	for _, c := range cases {
		want, got := runDev(t, frozen, c), runDev(t, h, c)
		if fix != nil {
			fix(rep, c.name, &got)
		}
		if (want.err == nil) != (got.err == nil) {
			rep.Errorf("%s %s: error %v, frozen %v", action, c.name, got.err, want.err)
			continue
		}
		for what, pair := range map[string][2]any{
			"return": {want.ret, got.ret}, "records": {want.records, got.records}, "commands": {want.calls, got.calls},
			"vars": {want.vars, got.vars}, "logs": {want.logs, got.logs},
		} {
			if !reflect.DeepEqual(pair[0], pair[1]) {
				w, _ := json.MarshalIndent(pair[0], "", " ")
				g, _ := json.MarshalIndent(pair[1], "", " ")
				rep.Errorf("%s %s: %s differ\nfrozen:   %s\ndeclared: %s", action, c.name, what, w, g)
			}
		}
	}
}

func devCases(cs []eqCase) []devCase {
	out := make([]devCase, len(cs))
	for i, c := range cs {
		out[i] = devCase{eqCase: c}
	}
	return out
}

const scanOne = "ctrl nvme3\nns nvme3c3n1\nend\n"

func genOK(vol, round string, lbas ...int) []eqRule {
	var rs []eqRule
	for _, l := range lbas {
		tag := fmt.Sprintf("%s|%s|%d|", vol, round, l)
		rs = append(rs, eqRule{"'" + tag + "'", []eqAnswer{{out: blockSHAFrozen(tag) + "\n"}}})
	}
	return rs
}

func withWritten(lbas ...string) []*opVolume {
	vs := eqVolumes()
	vs[0].Written = map[string]bool{}
	for _, l := range lbas {
		vs[0].Written[l] = true
	}
	return vs
}

func TestDeclaredWriteEquivalent(t *testing.T) {
	defer func(d func(time.Duration) time.Duration, f time.Duration) {
		blockActions.Deadline, deviceDeadlineFrozen = d, f
	}(blockActions.Deadline, deviceDeadlineFrozen)
	scan := eqRule{"subsysnqn", []eqAnswer{{out: scanOne}}}
	dd := eqRule{"dd if=", []eqAnswer{{}}}
	ok := append(genOK("v1", "r1", 0, 7), scan, dd)
	p := map[string]string{"volume": "v1", "round": "r1", "lbas": "0 7"}
	one := map[string]string{"volume": "v1", "round": "r1", "lbas": "7"}
	with := func(k, v string) map[string]string {
		out := map[string]string{"volume": "v1", "round": "r1", "lbas": "7"}
		out[k] = v
		return out
	}
	cases := devCases([]eqCase{
		{name: "two lbas ok", params: p, rules: ok},
		{name: "unflushed", params: with("flush", "false"), rules: ok},
		{name: "flushed named", params: with("flush", "true"), rules: ok},
		{name: "flush not a bool", params: with("flush", "yes"), rules: ok},
		{name: "round from vars", params: map[string]string{"volume": "v1", "lbas": "7"}, vars: map[string]string{"round": "r1"}, rules: ok},
		{name: "bad round", params: with("round", "a b"), rules: ok},
		{name: "no round", params: map[string]string{"volume": "v1", "lbas": "7"}, rules: ok},
		{name: "lbas written", params: with("lbas", "written"), vols: withWritten("7", "0"), rules: ok},
		{name: "lbas written, none", params: with("lbas", "written"), rules: ok},
		{name: "lbas not numbers", params: with("lbas", "0 x"), rules: ok},
		{name: "no lbas", params: with("lbas", " "), rules: ok},
		{name: "generator mismatch", params: one, rules: []eqRule{{"python3 -c", []eqAnswer{{out: strings.Repeat("0", 64)}}}, scan, dd}},
		{name: "generator mismatch on the second", params: p, rules: append(genOK("v1", "r1", 0), eqRule{"python3 -c", []eqAnswer{{out: "x", code: 1}}}, scan, dd)},
		{name: "dd fails", params: one, rules: append(genOK("v1", "r1", 7), scan, eqRule{"dd if=", []eqAnswer{{errOut: "dd: error writing\nmore", code: 1}}})},
		{name: "dd not run", params: one, rules: append(genOK("v1", "r1", 7), scan, eqRule{"dd if=", []eqAnswer{{err: broken}}})},
		{name: "scan unreadable", params: one, rules: append(genOK("v1", "r1", 7), eqRule{"subsysnqn", []eqAnswer{{errOut: "boom", code: 3}}}, dd)},
		{name: "scan garbage", params: one, rules: append(genOK("v1", "r1", 7), eqRule{"subsysnqn", []eqAnswer{{out: "x\nend\n"}}}, dd)},
		{name: "bad guest connect", params: one, rules: ok, vars: map[string]string{"guest_connect_variant": "nope"}},
		{name: "expected refusal recorded", params: with("expect", "refused"), rules: ok},
		// The write's after_ok read (FM's write_lsn): the holder's HeadLSN
		// recorded as lsn_after; an unknown frontier, another volume or a failed
		// read recorded as lsn_after_unread, the write still ok.
		{name: "lsn read", params: one, rules: append(append(genOK("v1", "r1", 7), scan, dd), eqRule{"status/durable", []eqAnswer{{out: `{"Volumes":[{"VolumeID":"v1","ReplicaID":"r1","Path":"/d/v1.bin","Impl":"walstore","StoreID":"aa11","Epoch":3,"EndpointVersion":1,"FrontierKnown":true,"HeadLSN":4711}]}`}}})},
		{name: "lsn zero", params: one, rules: append(append(genOK("v1", "r1", 7), scan, dd), eqRule{"status/durable", []eqAnswer{{out: `{"Volumes":[{"VolumeID":"v1","ReplicaID":"r1","Path":"/d/v1.bin","Impl":"walstore","StoreID":"aa11","Epoch":3,"EndpointVersion":1,"FrontierKnown":true,"HeadLSN":0}]}`}}})},
		{name: "lsn frontier unknown", params: one, rules: append(append(genOK("v1", "r1", 7), scan, dd), eqRule{"status/durable", []eqAnswer{{out: `{"Volumes":[{"VolumeID":"v1","ReplicaID":"r1","Path":"/d/v1.bin","Impl":"walstore","StoreID":"aa11","Epoch":3,"EndpointVersion":1,"FrontierKnown":false,"HeadLSN":9}]}`}}})},
		{name: "lsn of another volume", params: one, rules: append(append(genOK("v1", "r1", 7), scan, dd), eqRule{"status/durable", []eqAnswer{{out: `{"Volumes":[{"VolumeID":"v2","ReplicaID":"r1","Path":"/d/v1.bin","Impl":"walstore","StoreID":"aa11","Epoch":3,"EndpointVersion":1,"FrontierKnown":true,"HeadLSN":9}]}`}}})},
		{name: "lsn read fails", params: one, rules: append(append(genOK("v1", "r1", 7), scan, dd), eqRule{"status/durable", []eqAnswer{{errOut: "connection refused", code: 7}}})},
	})
	cases = append(cases, devCases(commonErrorCases(one, ok))...)
	checkDevEquivalentAs(t, t, "v3_op_write", v3OpWriteFrozen, cases, asWriteParts)

	// A dd that never answers: its deadline, with and without a survivor.
	blockActions.Deadline = func(time.Duration) time.Duration { return 150 * time.Millisecond }
	deviceDeadlineFrozen = 150 * time.Millisecond
	stuck := append(genOK("v1", "r1", 0, 7), scan)
	checkDevEquivalentAs(t, t, "v3_op_write", v3OpWriteFrozen, []devCase{
		{eqCase: eqCase{name: "dd stuck", params: p, rules: stuck}, stuck: "dd if="},
		{eqCase: eqCase{name: "dd stuck, survives", params: p, rules: stuck}, stuck: "dd if=", unkillable: true},
	}, asWriteParts)
}

func TestDeclaredReadEquivalent(t *testing.T) {
	defer func(d func(time.Duration) time.Duration, f time.Duration) {
		blockActions.Deadline, deviceDeadlineFrozen = d, f
	}(blockActions.Deadline, deviceDeadlineFrozen)
	sum := strings.Repeat("ab", 32)
	scan := eqRule{"subsysnqn", []eqAnswer{{out: scanOne}}}
	ok := []eqRule{scan, {"skip=", []eqAnswer{{out: sum + "\n"}}}}
	p := map[string]string{"volume": "v1", "lbas": "0 7"}
	one := map[string]string{"volume": "v1", "lbas": "7"}
	cases := devCases([]eqCase{
		{name: "two lbas ok", params: p, rules: ok},
		{name: "lbas from vars", vars: map[string]string{"lbas": "3"}, params: map[string]string{"volume": "v1"}, rules: ok},
		{name: "written", params: map[string]string{"volume": "v1", "lbas": "written"}, vols: withWritten("9", "1"), rules: ok},
		{name: "written, none", params: map[string]string{"volume": "v1", "lbas": "written"}, rules: ok},
		{name: "not a sum", params: one, rules: []eqRule{scan, {"skip=", []eqAnswer{{out: "abc\n"}}}}},
		{name: "exit 1", params: one, rules: []eqRule{scan, {"skip=", []eqAnswer{{out: sum, errOut: "dd: io error", code: 1}}}}},
		{name: "not run", params: one, rules: []eqRule{scan, {"skip=", []eqAnswer{{err: broken}}}}},
		{name: "scan unreadable", params: one, rules: []eqRule{{"subsysnqn", []eqAnswer{{errOut: "boom", code: 3}}}}},
		{name: "two controllers, then one", params: one, rules: []eqRule{{"subsysnqn", []eqAnswer{{out: "ctrl nvme3\nns nvme3c3n1\nctrl nvme4\nns nvme4c4n1\nend\n"}, {out: scanOne}}}, {"skip=", []eqAnswer{{out: sum}}}}},
		{name: "no lbas", params: map[string]string{"volume": "v1", "lbas": ""}, rules: ok},
		{name: "expected refusal recorded", params: map[string]string{"volume": "v1", "lbas": "7", "expect": "refused"}, rules: ok},
	})
	cases = append(cases, devCases(commonErrorCases(one, ok))...)
	checkDevEquivalentAs(t, t, "v3_op_read", v3OpReadFrozen, cases, asReadParts)

	blockActions.Deadline = func(time.Duration) time.Duration { return 150 * time.Millisecond }
	deviceDeadlineFrozen = 150 * time.Millisecond
	checkDevEquivalentAs(t, t, "v3_op_read", v3OpReadFrozen, []devCase{
		{eqCase: eqCase{name: "first stuck, survives", params: p, rules: ok}, stuck: "skip=0 ", unkillable: true},
	}, asReadParts)
}

func TestDeclaredFlushEquivalent(t *testing.T) {
	defer func(d func(time.Duration) time.Duration, f time.Duration) {
		blockActions.Deadline, deviceDeadlineFrozen = d, f
	}(blockActions.Deadline, deviceDeadlineFrozen)
	scan := eqRule{"subsysnqn", []eqAnswer{{out: scanOne}}}
	ok := []eqRule{scan, {"os.fsync", []eqAnswer{{}}}}
	p := map[string]string{"volume": "v1"}
	cases := devCases([]eqCase{
		{name: "ok", params: p, rules: ok},
		{name: "fsync fails", params: p, rules: []eqRule{scan, {"os.fsync", []eqAnswer{{errOut: "OSError: [Errno 5]\nTraceback", code: 1}}}}},
		{name: "not run", params: p, rules: []eqRule{scan, {"os.fsync", []eqAnswer{{err: broken}}}}},
		{name: "scan unreadable", params: p, rules: []eqRule{{"subsysnqn", []eqAnswer{{errOut: "boom", code: 3}}}}},
		{name: "expected refusal recorded", params: map[string]string{"volume": "v1", "expect": "refused"}, rules: ok},
	})
	cases = append(cases, devCases(commonErrorCases(p, ok))...)
	checkDevEquivalent(t, "v3_op_flush", v3OpFlushFrozen, cases)

	blockActions.Deadline = func(time.Duration) time.Duration { return 150 * time.Millisecond }
	deviceDeadlineFrozen = 150 * time.Millisecond
	checkDevEquivalent(t, "v3_op_flush", v3OpFlushFrozen, []devCase{
		{eqCase: eqCase{name: "fsync stuck, survives", params: p, rules: ok}, stuck: "os.fsync", unkillable: true},
	})
}

// A device that never shows up: both wait the declared lookup bound, then
// unknown "no controller of <nqn>" (slow: the 5 s lookup, twice).
func TestDeclaredDeviceAbsentEquivalent(t *testing.T) {
	if testing.Short() {
		t.Skip("waits the 5 s device lookup twice")
	}
	checkDevEquivalent(t, "v3_op_flush", v3OpFlushFrozen, devCases([]eqCase{
		{name: "no controller", params: map[string]string{"volume": "v1"}, rules: []eqRule{{"subsysnqn", []eqAnswer{{out: "end\n"}}}}},
	}))
}

type countReports struct{ n int }

func (c *countReports) Helper()               {}
func (c *countReports) Errorf(string, ...any) { c.n++ }

// Red controls: the check catches a handler that does other I/O (one lba of
// two) and one that leaves other runner state; the green twin passes.
func TestDeviceEquivalenceRedControls(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	ok := []eqRule{{"subsysnqn", []eqAnswer{{out: scanOne}}}, {"skip=", []eqAnswer{{out: sum + "\n"}}}}
	c := []devCase{{eqCase: eqCase{name: "two lbas", params: map[string]string{"volume": "v1", "lbas": "0 7"}, rules: ok}}}
	for name, frozen := range map[string]tr.ActionHandlerFunc{
		"one lba of two": func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			act.Params["lbas"] = "7"
			return v3OpReadFrozen(ctx, actx, act)
		},
		"other state": func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			actx.Vars["left_behind"] = "x"
			return v3OpReadFrozen(ctx, actx, act)
		},
	} {
		rep := &countReports{}
		checkDevEquivalentAs(t, rep, "v3_op_read", frozen, c, asReadParts)
		if rep.n == 0 {
			t.Errorf("%s: not caught", name)
		}
	}
	rep := &countReports{}
	checkDevEquivalentAs(t, rep, "v3_op_read", v3OpReadFrozen, c, asReadParts)
	if rep.n != 0 {
		t.Errorf("green twin: %d reports", rep.n)
	}
}

// The declared write records the holder's HeadLSN right before its I/O as
// lsn_before and right after the ack as lsn_after (FM's net_cut.write_lsn_before,
// write_lsn_after): the write's own LSN lies in (lsn_before, lsn_after], since HeadLSN after the ack is
// only an upper bound (a guest flush's barrier records count too). An
// unreadable read is recorded as <name>_unread, the write still ok.
func TestDeclaredWriteRecordsItsLSN(t *testing.T) {
	scan := eqRule{"subsysnqn", []eqAnswer{{out: scanOne}}}
	dd := eqRule{"dd if=", []eqAnswer{{}}}
	one := map[string]string{"volume": "v1", "round": "r1", "lbas": "7"}
	head := func(lsn int, known bool) eqAnswer {
		return eqAnswer{out: fmt.Sprintf(`{"Volumes":[{"VolumeID":"v1","ReplicaID":"r1","Path":"/d/v1.bin","Impl":"walstore","StoreID":"aa11","Epoch":3,"EndpointVersion":1,"FrontierKnown":%v,"HeadLSN":%d}]}`, known, lsn)}
	}
	for _, c := range []struct {
		name                 string
		answers              []eqAnswer
		before, after        any
		beforeUnread, unread bool
	}{
		{"both read", []eqAnswer{head(4700, true), head(4711, true)}, float64(4700), float64(4711), false, false},
		{"after unknown", []eqAnswer{head(4700, true), head(4711, false)}, float64(4700), nil, false, true},
		{"before fails", []eqAnswer{{errOut: "connection refused", code: 7}, head(4711, true)}, nil, float64(4711), true, false},
		// Another incarnation in between (the store replaced): neither bound
		// belongs to this write.
		{"store replaced", []eqAnswer{head(4700, true), {out: strings.Replace(head(12, true).out, `"StoreID":"aa11"`, `"StoreID":"bb22"`, 1)}}, nil, nil, true, true},
		{"epoch moved", []eqAnswer{head(4700, true), {out: strings.Replace(head(4711, true).out, `"Epoch":3`, `"Epoch":4`, 1)}}, nil, nil, true, true},
		{"no StoreID", []eqAnswer{{out: strings.Replace(head(4700, true).out, `"StoreID":"aa11",`, "", 1)}, {out: strings.Replace(head(4711, true).out, `"StoreID":"aa11",`, "", 1)}}, nil, nil, true, true},
	} {
		rules := append(append(genOK("v1", "r1", 7), scan, dd), eqRule{"status/durable", c.answers})
		run := runDev(t, blockActions.Handler("v3_op_write"), devCase{eqCase: eqCase{name: c.name, params: one, rules: rules}})
		var done *tr.HistoryRecord
		for i := range run.records {
			if run.records[i].Kind == tr.HistoryComplete {
				done = &run.records[i]
			}
		}
		if done == nil || done.Outcome != tr.OutcomeOK || done.Result["lsn_after"] != c.after || done.Result["lsn_before"] != c.before {
			t.Fatalf("%s: %+v", c.name, done)
		}
		_, bu := done.Result["lsn_before_unread"]
		_, au := done.Result["lsn_after_unread"]
		if bu != c.beforeUnread || au != c.unread {
			t.Fatalf("%s: unread before %v after %v (%v)", c.name, bu, au, done.Result)
		}
	}
}

// The declared write times its parts, each a typed field measured by the
// runner around it: the device lookup (resolve_ns), the status read before
// (status_before_ns), the I/O's own run time on the node (write_ns, the
// detached waiter around dd) and the runner's wait for it from the launch
// to the poll that saw it end (write_wait_ns), and the status read after
// (status_after_ns). Only on ok; the outcome rules are unchanged.
func TestDeclaredWriteRecordsItsParts(t *testing.T) {
	scan := eqRule{"subsysnqn", []eqAnswer{{out: scanOne}}}
	one := map[string]string{"volume": "v1", "round": "r1", "lbas": "7"}
	head := eqRule{"status/durable", []eqAnswer{{out: `{"Volumes":[{"VolumeID":"v1","ReplicaID":"r1","Path":"/d/v1.bin","Impl":"walstore","StoreID":"aa11","Epoch":3,"EndpointVersion":1,"FrontierKnown":true,"HeadLSN":4711}]}`}}}
	run := runDev(t, blockActions.Handler("v3_op_write"), devCase{eqCase: eqCase{name: "ok", params: one, rules: append(genOK("v1", "r1", 7), scan, eqRule{"dd if=", []eqAnswer{{}}}, head)}})
	var done tr.HistoryRecord
	completeOf := func(rs []tr.HistoryRecord) tr.HistoryRecord {
		for _, r := range rs {
			if r.Kind == tr.HistoryComplete {
				return r
			}
		}
		t.Fatalf("no complete: %+v", rs)
		return tr.HistoryRecord{}
	}
	done = completeOf(run.records)
	if done.Kind != tr.HistoryComplete || done.Outcome != tr.OutcomeOK {
		t.Fatalf("the write: %+v", done)
	}
	for _, k := range writeParts {
		if v, ok := done.Result[k].(float64); !ok || v < 0 || v != float64(int64(v)) {
			t.Errorf("%s is not a count of ns: %#v (%v)", k, done.Result[k], done.Result)
		}
	}
	// The sim host's run time comes from the runner's own monotonic clock, so
	// here it lies within the wait; on a real node write_ns is the node's
	// wall clock and this containment is not guaranteed (nor shown by this
	// check). TestDeclaredWriteNsIsTheNodesRunNotTheWait shows write_ns is the
	// node's report, not the wait.
	if w, ww := done.Result["write_ns"], done.Result["write_wait_ns"]; w == nil || ww == nil || w.(float64) > ww.(float64) {
		t.Errorf("write_ns %v beyond write_wait_ns %v", w, ww)
	}
	run = runDev(t, blockActions.Handler("v3_op_write"), devCase{eqCase: eqCase{name: "dd fails", params: one, rules: append(genOK("v1", "r1", 7), scan, eqRule{"dd if=", []eqAnswer{{errOut: "dd: error writing", code: 1}}}, head)}})
	done = completeOf(run.records)
	if done.Outcome != tr.OutcomeUnknown || len(done.Result) != 1 {
		t.Fatalf("the failed write: %+v", done)
	}
}

// heldHost is a node whose waiter reports a FIXED run time (ns) for each
// detached command while the runner's polls see it end only after hold
// (done answers before then read "running"): the node's run time and the
// runner's wait differ by construction.
type heldHost struct {
	inner runner
	ns    int64
	hold  time.Duration
	mu    sync.Mutex
	first map[string]time.Time
}

func (h *heldHost) answer(cmd, out string) string {
	if !strings.HasPrefix(cmd, ": runner-io poll ") {
		return out
	}
	dir := strings.Fields(strings.SplitN(cmd, ";", 2)[0])[3]
	h.mu.Lock()
	if h.first == nil {
		h.first = map[string]time.Time{}
	}
	if _, ok := h.first[dir]; !ok {
		h.first[dir] = time.Now()
	}
	held := time.Since(h.first[dir]) < h.hold
	h.mu.Unlock()
	lines := strings.SplitAfter(out, "\n")
	if len(lines) < 5 || strings.TrimSpace(lines[0]) != "done" {
		return out
	}
	if held {
		return "running\n"
	}
	const t0 = int64(1_700_000_000_000_000_000)
	lines[4] = strconv.FormatInt(t0, 10) + " " + strconv.FormatInt(t0+h.ns, 10) + "\n"
	return strings.Join(lines, "")
}

func (h *heldHost) Run(ctx context.Context, cmd string) (string, string, int, error) {
	out, e, c, err := h.inner.Run(ctx, cmd)
	return h.answer(cmd, out), e, c, err
}

func (h *heldHost) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	out, e, c, err := h.inner.RunRoot(ctx, cmd)
	return h.answer(cmd, out), e, c, err
}

// The declared v3_op_write records the node's run time of its dd as
// write_ns, never the runner's wait: with the node reporting a run of
// exactly 3 ms and the polls seeing the dd end only after 250 ms, the
// history holds write_ns 3000000 and write_wait_ns >= 250 ms.
func TestDeclaredWriteNsIsTheNodesRunNotTheWait(t *testing.T) {
	scan := eqRule{"subsysnqn", []eqAnswer{{out: scanOne}}}
	one := map[string]string{"volume": "v1", "round": "r1", "lbas": "7"}
	rules := append(genOK("v1", "r1", 7), scan, eqRule{"dd if=", []eqAnswer{{}}})
	run := runDev(t, blockActions.Handler("v3_op_write"), devCase{eqCase: eqCase{name: "held", params: one, rules: rules},
		wrap: func(h runner) runner { return &heldHost{inner: h, ns: 3_000_000, hold: 250 * time.Millisecond} }})
	var done tr.HistoryRecord
	for _, r := range run.records {
		if r.Kind == tr.HistoryComplete {
			done = r
		}
	}
	if done.Outcome != tr.OutcomeOK {
		t.Fatalf("the write: %+v", done)
	}
	if w, _ := done.Result["write_ns"].(float64); w != 3_000_000 {
		t.Fatalf("write_ns %v, the node reported a run of 3ms (write_wait_ns %v)", done.Result["write_ns"], done.Result["write_wait_ns"])
	}
	if wait, _ := done.Result["write_wait_ns"].(float64); time.Duration(wait) < 250*time.Millisecond {
		t.Fatalf("write_wait_ns %v below the held polls' 250ms", done.Result["write_wait_ns"])
	}
}

// A read that never answers ends at its own deadline (scaled like the I/O's)
// and is recorded unread; the acknowledged write stays ok.
func TestDeclaredWriteLSNReadThatHangsKeepsTheWriteOK(t *testing.T) {
	defer func(d func(time.Duration) time.Duration) { blockActions.Deadline = d }(blockActions.Deadline)
	blockActions.Deadline = func(time.Duration) time.Duration { return 200 * time.Millisecond }
	inner := (&fakeNode{}).on("'v1|r1|7|'", ok(blockSHAFrozen("v1|r1|7|")+"\n")).on("subsysnqn", ok(scanOne)).on("dd if=", ok(""))
	actx, p := deadlineCtx(t, &declared.SimHost{Inner: stuckOn{match: "status/durable", inner: inner}})
	start := time.Now()
	if _, err := blockActions.Handler("v3_op_write")(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "round": "r1", "lbas": "7"}}); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatalf("the hung reads held the write %s", time.Since(start))
	}
	_ = actx.History.Close()
	var done *tr.HistoryRecord
	rs := historyRecords(t, p)
	for i := range rs {
		if rs[i].Kind == tr.HistoryComplete {
			done = &rs[i]
		}
	}
	if done == nil || done.Outcome != tr.OutcomeOK {
		t.Fatalf("the write: %+v", done)
	}
	for _, k := range []string{"lsn_before_unread", "lsn_after_unread"} {
		if _, ok := done.Result[k]; !ok {
			t.Fatalf("%s missing: %v", k, done.Result)
		}
	}
}

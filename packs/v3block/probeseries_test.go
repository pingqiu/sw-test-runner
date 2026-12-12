package v3block

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// regexpRound is the typed write's round pattern (actions.json v3_op_write).
var regexpRound = regexp.MustCompile(`^[A-Za-z0-9_-]{1,16}$`)

// probeFake stands in for the typed write and read: each call records one
// invoke and complete per lba, as the declared actions do (verb, op,
// client, args lba, probe, expect and planned_mono_ns), and remembers the params it was given.
type probeFake struct {
	mu     sync.Mutex
	calls  []tr.Action
	writes map[string]int // volume -> writes issued
	fail   string         // an action that answers a runner error
	// The cut tests': each volume's host label (args.host); the outcome of
	// one operation (nil: ok); a hook run after each call's records.
	hosts  map[string]string
	answer func(vol string) string
	after  func(actx *tr.ActionContext, name string, params map[string]string)
	during func(actx *tr.ActionContext, name string, params map[string]string) // after each invoke, before its completion
	before func(actx *tr.ActionContext, name string, params map[string]string) // before each invoke (a stall after the plan)
}

func (f *probeFake) handler(name string) tr.ActionHandlerFunc {
	return func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		f.mu.Lock()
		f.calls = append(f.calls, tr.Action{Action: name, Params: act.Params})
		if f.writes == nil {
			f.writes = map[string]int{}
		}
		if name == "v3_op_write" {
			f.writes[act.Params["volume"]] += len(strings.Fields(act.Params["lbas"])) // writes of lbas, however many per call
		}
		fail := f.fail == name
		f.mu.Unlock()
		if fail {
			return nil, errors.New("injected runner error")
		}
		verb, op := "read", "Guest.Read"
		if name == "v3_op_write" {
			verb, op = "write", "HolderInterface.Write"
		}
		for _, l := range strings.Fields(act.Params["lbas"]) {
			n, _ := strconv.Atoi(l)
			args := map[string]any{"lba": n}
			if act.Params["probe"] == "true" {
				args["probe"] = true
			}
			if e := act.Params["expect"]; e != "" {
				args["expect"] = e
			}
			if pl := act.Params["planned_mono_ns"]; pl != "" {
				v, err := strconv.ParseInt(pl, 10, 64)
				if err != nil {
					return nil, err
				}
				args["planned_mono_ns"] = v
			}
			if h := f.hosts[act.Params["volume"]]; h != "" {
				args["host"] = h
				if verb == "write" {
					args["sha256"] = act.Params["round"] + "-" + l // the cut tests' C0 places an unknown write by it
				}
			}
			if f.before != nil {
				f.before(actx, name, act.Params)
			}
			seq, err := actx.History.Invoke(tr.HistoryRecord{Client: act.Params["client"], Op: op, Verb: verb, Volume: act.Params["volume"], Args: args})
			if err != nil {
				return nil, err
			}
			if f.during != nil {
				f.during(actx, name, act.Params)
			}
			out, res := tr.OutcomeOK, map[string]any{}
			if f.answer != nil {
				out = f.answer(act.Params["volume"])
			}
			if out != tr.OutcomeOK {
				res["detail"] = "fenced"
			}
			if err := actx.History.Complete(seq, out, res); err != nil {
				return nil, err
			}
		}
		if f.after != nil {
			f.after(actx, name, act.Params)
		}
		return map[string]string{"value": tr.OutcomeOK}, nil
	}
}

func (f *probeFake) minWrites(vols ...string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := -1
	for _, v := range vols {
		if m < 0 || f.writes[v] < m {
			m = f.writes[v]
		}
	}
	return m
}

// probeCtx is a history and the two volumes of deadlineCtx (v1, tgt), with
// the probe's handlers replaced by f and its clock's second shortened.
func probeCtx(t *testing.T, f *probeFake) (*tr.ActionContext, string) {
	t.Helper()
	actx, p := deadlineCtx(t, &fakeNode{})
	actx.Vars[specOrderVar] = "v1 tgt"
	oldH, oldS := probeHandler, probeSecond
	probeHandler = f.handler
	probeSecond = 20 * time.Millisecond
	t.Cleanup(func() { probeHandler, probeSecond = oldH, oldS })
	return actx, p
}

func probeParams(over map[string]string) map[string]string {
	p := map[string]string{"volumes": "v1 tgt", "lbas": "1000 1001", "every_seconds": "1", "duration_seconds": "500", "load_blocks": "64"}
	for k, v := range over {
		if v == "-" {
			delete(p, k)
		} else {
			p[k] = v
		}
	}
	return p
}

// waitFor polls cond for up to 5 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// probeOps is each volume's probe operations in order: "read 1000",
// "write 1001", ... (client and probe flag checked on the way).
func probeOps(t *testing.T, recs []tr.HistoryRecord, client string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, r := range recs {
		if r.Kind != tr.HistoryInvoke {
			continue
		}
		if r.Args["probe"] != true || r.Client != client {
			t.Fatalf("a probe operation without the probe flag or its client: %+v", r)
		}
		out[r.Volume] = append(out[r.Volume], fmt.Sprintf("%s %v", r.Verb, r.Args["lba"]))
	}
	return out
}

// The probe series declares itself (probe_series {every_seconds, volumes,
// lbas, client}) before its first probe, then probes every volume every
// every_seconds: a read of each probe lba, then a write of each, as the
// typed read and write with probe true, its own client and a round of
// their own; it ends when the until verbs are recorded, reads every probe
// lba once more (no write goes unread), and records probe_series_end.
func TestProbeSeriesDeclaresThenProbesEachVolumeUntilItsVerbs(t *testing.T) {
	f := &probeFake{}
	actx, p := probeCtx(t, f)
	done := make(chan error, 1)
	var out map[string]string
	go func() {
		var err error
		out, err = v3ProbeSeries(context.Background(), actx, tr.Action{Action: "v3_probe_series", Params: probeParams(map[string]string{"until": "load_done"})})
		done <- err
	}()
	// Three rounds of writes of both lbas (the fake counts each lba written).
	waitFor(t, "three probe rounds on each volume", func() bool { return f.minWrites("v1", "tgt") >= 3*2 })
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "load_done"}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the series did not end at its until verb")
	}
	_ = actx.History.Close()
	recs := historyRecords(t, p)
	var decl, end *tr.HistoryRecord
	for i, r := range recs {
		switch {
		case r.Verb == "probe_series" && r.Kind == tr.HistoryObserve:
			if decl != nil {
				t.Fatal("two declarations")
			}
			decl = &recs[i]
			for _, q := range recs[:i] {
				if q.Kind == tr.HistoryInvoke {
					t.Fatalf("a probe (seq %d) before the declaration", q.Seq)
				}
			}
		case r.Verb == "probe_series_end":
			end = &recs[i]
		}
	}
	if decl == nil || end == nil {
		t.Fatalf("declaration %v end %v", decl, end)
	}
	if decl.Result["every_seconds"] != float64(1) || fmt.Sprint(decl.Result["volumes"]) != "[v1 tgt]" || fmt.Sprint(decl.Result["lbas"]) != "[1000 1001]" || decl.Result["client"] != "probe" {
		t.Fatalf("declaration %+v", decl.Result)
	}
	if end.Result["stopped_by"] != "until" {
		t.Fatalf("end %+v", end.Result)
	}
	ops := probeOps(t, recs, "probe")
	for _, v := range []string{"v1", "tgt"} {
		seq := ops[v]
		if len(seq) < 4*3+2 {
			t.Fatalf("%s: %d probes %v", v, len(seq), seq)
		}
		// Each round reads, then writes, both lbas; the series ends with a read of both.
		for i := 0; i+4 <= len(seq); i += 4 {
			if seq[i] != "read 1000" || seq[i+1] != "read 1001" {
				t.Fatalf("%s: round at %d does not start with its reads: %v", v, i, seq)
			}
			if i+4 < len(seq) && (seq[i+2] != "write 1000" || seq[i+3] != "write 1001") {
				t.Fatalf("%s: round at %d: %v", v, i, seq)
			}
		}
		if len(seq)%4 != 2 || seq[len(seq)-2] != "read 1000" || seq[len(seq)-1] != "read 1001" {
			t.Fatalf("%s: the series does not end with a read of every probe lba: %v", v, seq)
		}
	}
	// Every write names a round of its own (its content: one call per lba,
	// each lba's tag its own), and the probe's client.
	rounds := map[string]bool{}
	for _, c := range f.calls {
		if c.Params["probe"] != "true" || c.Params["client"] != "probe" {
			t.Fatalf("call %+v: not a probe", c)
		}
		if c.Action == "v3_op_write" {
			k := c.Params["volume"] + "/" + c.Params["round"] + "/" + c.Params["lbas"]
			if len(strings.Fields(c.Params["lbas"])) != 1 {
				t.Fatalf("write %+v: one call per probe lba", c.Params)
			}
			if rounds[k] || !regexpRound.MatchString(c.Params["round"]) {
				t.Fatalf("write round %q repeated or malformed", k)
			}
			rounds[k] = true
		}
	}
	if n, _ := strconv.Atoi(out["value"]); n < 6 {
		t.Fatalf("value %q", out["value"])
	}
}

// The duration is the series' hard cap; a cancelled context (the
// background stop) also ends it, after the round in flight and the final
// reads.
func TestProbeSeriesEndsAtItsDurationOrItsContext(t *testing.T) {
	f := &probeFake{}
	actx, p := probeCtx(t, f)
	if _, err := v3ProbeSeries(context.Background(), actx, tr.Action{Params: probeParams(map[string]string{"duration_seconds": "5", "until": "never"})}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := v3ProbeSeries(ctx, actx, tr.Action{Params: probeParams(nil)})
		done <- err
	}()
	waitFor(t, "a probe round", func() bool { return f.minWrites("v1", "tgt") >= 6 })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the series did not end with its context")
	}
	_ = actx.History.Close()
	var by []string
	for _, r := range historyRecords(t, p) {
		if r.Verb == "probe_series_end" {
			by = append(by, fmt.Sprint(r.Result["stopped_by"]))
		}
	}
	if strings.Join(by, " ") != "duration context" {
		t.Fatalf("stopped by %v", by)
	}
}

// Refused before anything is recorded: a probe lba inside the load's lba
// range (load_blocks), a repeated or unreadable lba, no lba, the load's own
// client as the probe's (one writer per probe lba), a volume not in the
// spec, no duration, an every out of range.
func TestProbeSeriesRefusesAnOverlapOrASharedWriter(t *testing.T) {
	f := &probeFake{}
	actx, p := probeCtx(t, f)
	actx.Vars["client"] = "c1"
	for name, over := range map[string]map[string]string{
		"probe lba in the load's range": {"lbas": "63 1000"},
		"repeated lba":                  {"lbas": "1000 1000"},
		"unreadable lba":                {"lbas": "1000 x"},
		"no lba":                        {"lbas": "-"},
		"the load's client":             {"probe_client": "c1"},
		"unknown volume":                {"volumes": "v1 nope"},
		"no duration":                   {"duration_seconds": "-"},
		"every zero":                    {"every_seconds": "0"},
	} {
		if _, err := v3ProbeSeries(context.Background(), actx, tr.Action{Params: probeParams(over)}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	_ = actx.History.Close()
	for _, r := range historyRecords(t, p) {
		if r.Kind != tr.HistoryEnd {
			t.Fatalf("a refused series recorded %+v", r)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("a refused series probed: %v", f.calls)
	}
}

// A runner error of a probe (not a product answer) ends the series with
// that error, its end record naming it.
func TestProbeSeriesRunnerErrorEndsIt(t *testing.T) {
	f := &probeFake{fail: "v3_op_write"}
	actx, p := probeCtx(t, f)
	if _, err := v3ProbeSeries(context.Background(), actx, tr.Action{Params: probeParams(nil)}); err == nil || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("err %v", err)
	}
	_ = actx.History.Close()
	found := false
	for _, r := range historyRecords(t, p) {
		if r.Verb == "probe_series_end" && strings.Contains(fmt.Sprint(r.Result["errors"]), "injected") {
			found = true
		}
	}
	if !found {
		t.Fatal("the end record does not name the runner error")
	}
}

// v3_background runs an allowed long action beside the phases that follow
// and stops it by name: start returns at once (the action's own start
// record is written), stop cancels it, waits for its end and answers its
// value. Red controls: an action not allowed, a second start of a name, a
// stop of a name not started.
func TestBackgroundStartsAndStopsAProbeSeries(t *testing.T) {
	f := &probeFake{}
	actx, p := probeCtx(t, f)
	start := probeParams(map[string]string{"mode": "start", "name": "probes", "run": "v3_probe_series"})
	began := time.Now()
	out, err := v3Background(context.Background(), actx, tr.Action{Action: "v3_background", Params: start})
	if err != nil || out["value"] != "started" {
		t.Fatalf("start: %v %v", out, err)
	}
	if time.Since(began) > 2*time.Second {
		t.Fatal("start waited for the action")
	}
	if _, err := v3Background(context.Background(), actx, tr.Action{Params: start}); err == nil {
		t.Error("a second start of the same name: accepted")
	}
	if _, err := v3Background(context.Background(), actx, tr.Action{Params: map[string]string{"mode": "start", "name": "x", "run": "v3_op_write"}}); err == nil {
		t.Error("an action not allowed in the background: accepted")
	}
	waitFor(t, "probes in the background", func() bool { return f.minWrites("v1", "tgt") >= 2 })
	out, err = v3Background(context.Background(), actx, tr.Action{Params: map[string]string{"mode": "stop", "name": "probes"}})
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if n, _ := strconv.Atoi(out["value"]); n < 2 {
		t.Fatalf("stop answered %v", out)
	}
	if _, err := v3Background(context.Background(), actx, tr.Action{Params: map[string]string{"mode": "stop", "name": "probes"}}); err == nil {
		t.Error("a stop of a name already stopped: accepted")
	}
	out, err = v3Background(context.Background(), actx, tr.Action{Params: map[string]string{"mode": "stop", "name": "probes", "if_started": "true"}})
	if err != nil || out["value"] != "not started" {
		t.Errorf("teardown stop: %v %v", out, err)
	}
	_ = actx.History.Close()
	var end map[string]any
	for _, r := range historyRecords(t, p) {
		if r.Verb == "probe_series_end" {
			end = r.Result
		}
	}
	if end == nil || end["stopped_by"] != "context" {
		t.Fatalf("end %v", end)
	}
}

// The real declared read and write (the executor, on a fake node) record
// planned_mono_ns exactly as supplied, an int in the invoke args, and leave
// it out when the step gives none: the probe fake records it on its own, so
// this is what shows a real device step carries it.
func TestDeclaredReadAndWriteRecordPlannedMonoNs(t *testing.T) {
	scan := eqRule{"subsysnqn", []eqAnswer{{out: scanOne}}}
	head := eqRule{"status/durable", []eqAnswer{{out: `{"Volumes":[{"VolumeID":"v1","ReplicaID":"r1","Path":"/d/v1.bin","Impl":"walstore","StoreID":"aa11","Epoch":3,"EndpointVersion":1,"FrontierKnown":true,"HeadLSN":4711}]}`}}}
	cases := map[string]devCase{
		"v3_op_read": {eqCase: eqCase{params: map[string]string{"volume": "v1", "lbas": "7"},
			rules: []eqRule{scan, {"skip=", []eqAnswer{{out: strings.Repeat("ab", 32) + "\n"}}}}}},
		"v3_op_write": {eqCase: eqCase{params: map[string]string{"volume": "v1", "round": "r1", "lbas": "7"},
			rules: append(genOK("v1", "r1", 7), scan, eqRule{"dd if=", []eqAnswer{{}}}, head)}},
	}
	const planned = 1234567890123
	for action, c := range cases {
		for _, give := range []bool{true, false} {
			c := c
			c.name = action
			c.params = map[string]string{}
			for k, v := range cases[action].params {
				c.params[k] = v
			}
			if give {
				c.params["planned_mono_ns"] = strconv.Itoa(planned)
			}
			r := runDev(t, blockActions.Handler(action), c)
			if r.err != nil {
				t.Fatalf("%s: %v", action, r.err)
			}
			var args map[string]any
			for _, rec := range r.records {
				if rec.Kind == tr.HistoryInvoke {
					args = rec.Args
				}
			}
			got, has := args["planned_mono_ns"]
			switch {
			case args == nil:
				t.Errorf("%s: no invoke recorded", action)
			case give && got != float64(planned):
				t.Errorf("%s: planned_mono_ns %#v, want the int %d (args %v)", action, got, planned, args)
			case !give && has:
				t.Errorf("%s: planned_mono_ns %#v recorded when none was given (args %v)", action, got, args)
			}
		}
	}
}

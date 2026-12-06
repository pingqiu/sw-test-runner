package v3block

import (
	"context"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

// The V0 scale rehearsal's action changes, each with its record: the cut's
// timeout param and its ok answer's stats, the verify's depth, the bulk
// fill, and the observation's skipped listing.

func v0Complete(t *testing.T, recs []tr.HistoryRecord) (tr.HistoryRecord, tr.HistoryRecord) {
	t.Helper()
	var inv, comp tr.HistoryRecord
	for _, r := range recs {
		switch r.Kind {
		case tr.HistoryInvoke:
			inv = r
		case tr.HistoryComplete:
			comp = r
		}
	}
	if inv.Seq == 0 || comp.Seq == 0 {
		t.Fatalf("no operation in %+v", recs)
	}
	return inv, comp
}

// v3_op_cut: --timeout is the step's timeout_seconds (60 by default, the
// product's own default: other callers unchanged) and the runner deadline
// stays 30 s above it (90 s by default, as before); an ok answer records its
// typed stats, a body without them records none (never 0).
func TestV0CutTimeoutAndStats(t *testing.T) {
	body := `{"volumeID":"v1","cutLSN":9,"headGen":5,"noop":false,"fullHash":false,"stats":{"candidateChunks":262144,"uploadedChunks":262143,"uploadedBytes":1099507433472,"barrierPauseNs":1500000,"totalNs":9000000000}}`
	run := func(params map[string]string, out string) eqRun {
		return runEq(t, blockActions.Handler("v3_op_cut"), eqCase{name: "cut", params: params, rules: []eqRule{{"ops chunk cut", []eqAnswer{{out: out}}}}}, true)
	}
	r := run(map[string]string{"volume": "v1"}, body)
	inv, comp := v0Complete(t, r.records)
	if r.err != nil || len(r.calls) != 1 || !strings.HasSuffix(r.calls[0], "ops chunk cut --volume v1 --status-addr 127.0.0.1:20012 --timeout 60s") {
		t.Fatalf("default: %v %q", r.err, r.calls)
	}
	if inv.Args["timeout_seconds"] != float64(60) || comp.Outcome != tr.OutcomeOK {
		t.Fatalf("default record: %+v %+v", inv, comp)
	}
	stats, _ := comp.Result["stats"].(map[string]any)
	if stats["candidateChunks"] != float64(262144) || stats["uploadedChunks"] != float64(262143) || stats["barrierPauseNs"] != float64(1500000) ||
		comp.Result["head_gen"] != float64(5) || comp.Result["cut_lsn"] != float64(9) || comp.Result["noop"] != false || comp.Result["full_hash"] != false {
		t.Fatalf("ok answer not recorded: %+v", comp.Result)
	}
	if d, err := runnerDeadline("v3_op_cut", map[string]string{"volume": "v1"}); err != nil || d != 90*time.Second {
		t.Fatalf("default deadline %s %v", d, err)
	}
	r = run(map[string]string{"volume": "v1", "timeout_seconds": "300"}, body)
	inv, _ = v0Complete(t, r.records)
	if !strings.HasSuffix(r.calls[0], "--timeout 300s") || inv.Args["timeout_seconds"] != float64(300) {
		t.Fatalf("timeout 300: %q %+v", r.calls, inv.Args)
	}
	if d, _ := runnerDeadline("v3_op_cut", map[string]string{"volume": "v1", "timeout_seconds": "300"}); d != 330*time.Second {
		t.Fatalf("deadline at timeout 300: %s", d)
	}
	// Red: an ok body without stats records none; a refusal records no stats.
	r = run(map[string]string{"volume": "v1"}, `{"volumeID":"v1","headGen":5}`)
	_, comp = v0Complete(t, r.records)
	if _, has := comp.Result["stats"]; has || comp.Outcome != tr.OutcomeOK {
		t.Fatalf("stats invented: %+v", comp)
	}
	r = runEq(t, blockActions.Handler("v3_op_cut"), eqCase{name: "cut", params: map[string]string{"volume": "v1"},
		rules: []eqRule{{"ops chunk cut", []eqAnswer{chunkErr("volume_not_served", "x")}}}}, true)
	_, comp = v0Complete(t, r.records)
	if _, has := comp.Result["stats"]; has || comp.Outcome != tr.OutcomeRefused {
		t.Fatalf("refusal: %+v", comp)
	}
}

// v3_op_verify: --depth is the step's depth (data by default, as before),
// recorded as verify_depth; a depth the product does not know is the
// runner's error, before any command.
func TestV0VerifyDepth(t *testing.T) {
	run := func(params map[string]string) eqRun {
		return runEq(t, blockActions.Handler("v3_op_verify"), eqCase{name: "verify", params: params, rules: []eqRule{{"ops chunk verify", []eqAnswer{{out: `{"Complete":true}`}}}}}, true)
	}
	for depth, want := range map[string]string{"": "data", "bindings": "bindings", "meta": "meta"} {
		p := map[string]string{"volume": "v1"}
		if depth != "" {
			p["depth"] = depth
		}
		r := run(p)
		if r.err != nil || len(r.calls) != 1 || !strings.Contains(r.calls[0], " --depth "+want+" --timeout 30m") || r.records[0].Result["verify_depth"] != want {
			t.Errorf("depth %q: %v %q %+v", depth, r.err, r.calls, r.records)
		}
	}
	if r := run(map[string]string{"volume": "v1", "depth": "full"}); r.err == nil || len(r.calls) != 0 {
		t.Errorf("an unknown depth ran: %q", r.calls)
	}
}

// v3_op_fill: ONE operation and ONE guest command for the whole volume
// (never one per lba), its record the volume, the chunk count and the
// content scheme, its result the blocks' digest; any other answer unknown.
func TestV0FillIsOneCall(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	fill := func(ans fakeAnswer, params map[string]string) (*fakeNode, map[string]string, []tr.HistoryRecord) {
		f := (&fakeNode{}).on("subsysnqn", ok(oneDevice)).on("CHUNK_BLOCKS", ans)
		out, rs := deviceRun(t, "v3_op_fill", f, params)
		return f, out, rs
	}
	p := map[string]string{"volume": "v1", "round": "p2", "chunks": "262144"}
	f, out, rs := fill(ok(digest+"\n"), p)
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, "CHUNK_BLOCKS") {
			n++
			if !strings.HasSuffix(c, " /dev/nvme3n1 262144 1024 v1 p2") || !strings.Contains(c, "python3 -I -c ") {
				t.Errorf("fill command %q", c)
			}
		}
	}
	inv, comp := v0Complete(t, rs)
	if n != 1 || out["value"] != tr.OutcomeOK || len(rs) != 3 {
		t.Fatalf("%d fill commands, %v, records %+v", n, out, rs)
	}
	if inv.Verb != "fill" || inv.Op != "HolderInterface.Write" || inv.Volume != "v1" || inv.Args["chunks"] != float64(262144) || inv.Args["lba_stride"] != float64(1024) ||
		inv.Args["block_bytes"] != float64(4096) || inv.Args["round"] != "p2" || !strings.Contains(inv.Args["content"].(string), "v1|p2|<lba>|") {
		t.Fatalf("invoke %+v", inv)
	}
	if comp.Result["digest"] != digest {
		t.Fatalf("complete %+v", comp)
	}
	if d, err := runnerDeadline("v3_op_fill", p); err != nil || d != 7260*time.Second {
		t.Fatalf("deadline %s %v", d, err)
	}
	// Red: a refused size (exit 2), a digest that is not one, or no device:
	// unknown, never ok.
	for name, ans := range map[string]fakeAnswer{
		"size refused": {errOut: "device is 1 bytes, not 262144 chunks of 1024 blocks: nothing written", code: 2},
		"no digest":    ok("done\n"),
	} {
		if _, out, rs := fill(ans, p); out["value"] != tr.OutcomeUnknown {
			t.Errorf("%s: %v %+v", name, out, rs)
		}
	}
	nodev := (&fakeNode{}).on("subsysnqn", fakeAnswer{errOut: "boom", code: 3})
	if out, _ := deviceRun(t, "v3_op_fill", nodev, p); out["value"] != tr.OutcomeUnknown || nodev.issued("CHUNK_BLOCKS") {
		t.Errorf("no device: %v %q", out, nodev.calls)
	}
	// A round the write's pattern refuses is the runner's error: nothing recorded.
	actx, _ := deadlineCtx(t, &declared.SimHost{Inner: (&fakeNode{}).on("subsysnqn", ok(oneDevice))})
	_, err := blockActions.Handler("v3_op_fill")(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "round": "a b", "chunks": "4"}})
	if err == nil || actx.History.Open() != 0 {
		t.Errorf("a bad round ran: %v", err)
	}
	_ = actx.History.Close()
}

// v3_op_observe files=skipped leaves the recursive listing out (no files
// key: not an empty store) and still records the rest; the default lists.
func TestV0ObserveSkipsTheListing(t *testing.T) {
	rules := []eqRule{{"ChunkStats", []eqAnswer{{out: `{"Memory":{"RSSBytes":7},"ChunkStats":{"CutSeq":1},"Unread":{}}`}}}, {"FileSize", []eqAnswer{{out: `{"entry":{"bytes":99}}`}}},
		{"ops chunk show", []eqAnswer{{out: `{"head":{"Gen":1}}`}}}, {"ops workspace show", []eqAnswer{{out: "a: b\n"}}}, {"/status/durable", []eqAnswer{{out: `{"ProcessID":"p"}`}}},
		{"namePattern", []eqAnswer{{out: `["v1-01234567"]`}}}, {"python3", []eqAnswer{{out: `["HEAD"]`}}}}
	for files, listed := range map[string]bool{"": true, "listed": true, "skipped": false} {
		p := map[string]string{"volume": "v1"}
		if files != "" {
			p["files"] = files
		}
		r := runEq(t, blockActions.Handler("v3_op_observe"), eqCase{name: "observe", params: p, rules: rules}, true)
		if r.err != nil || len(r.records) != 2 {
			t.Fatalf("files=%q: %v %+v", files, r.err, r.records)
		}
		res := r.records[0].Result
		_, has := res["files"]
		mem, _ := res["memory"].(map[string]any)
		if has != listed || res["head_bytes"] != float64(99) || mem["RSSBytes"] != float64(7) || res["dirs"] == nil {
			t.Errorf("files=%q: %+v", files, res)
		}
	}
}

// v3_op_observe with the filer's metrics address (config filer_metrics) reads
// the filer's request counters first and last; peaks read or reset read the
// holder's and the master's peak memory, last but the filer's counters. The
// default (no address, peaks off) issues none of them.
func TestV0ObserveFilerCountersAndPeaks(t *testing.T) {
	proc := `{"proc":{"pid":42,"start":"7","VmHWMBytes":4096,"VmRSSBytes":2048,"reset":true,"why":""}}`
	rules := []eqRule{{"SeaweedFS_filer", []eqAnswer{{out: `{"counters":{"a":1}}`}, {out: `{"counters":{"a":2}}`}}}, {"VmHWM", []eqAnswer{{out: proc}}},
		{"ChunkStats", []eqAnswer{{out: `{"Memory":null,"ChunkStats":null,"Unread":{}}`}}}, {"FileSize", []eqAnswer{{out: `{"entry":null}`}}},
		{"ops chunk show", []eqAnswer{{out: `{"head":{"Gen":1}}`}}}, {"ops workspace show", []eqAnswer{{out: "a: b\n"}}}, {"/status/durable", []eqAnswer{{out: `{"ProcessID":"p"}`}}},
		{"namePattern", []eqAnswer{{out: `["v1-01234567"]`}}}, {"python3", []eqAnswer{{out: `["HEAD"]`}}}}
	r := runEq(t, blockActions.Handler("v3_op_observe"), eqCase{name: "observe", params: map[string]string{"volume": "v1", "files": "skipped", "peaks": "reset"},
		vars: map[string]string{"filer_metrics": "127.0.0.1:22005"}, rules: rules}, true)
	if r.err != nil || len(r.records) != 2 {
		t.Fatalf("%v %+v", r.err, r.records)
	}
	n := len(r.calls)
	if n < 4 || !strings.HasSuffix(r.calls[0], " http://127.0.0.1:22005/metrics") || !strings.HasSuffix(r.calls[n-1], " http://127.0.0.1:22005/metrics") ||
		!strings.HasSuffix(r.calls[n-3], " 127.0.0.1:20012 reset") || !strings.HasSuffix(r.calls[n-2], " 127.0.0.1:9333 reset") {
		t.Fatalf("the order of the reads: %q", r.calls)
	}
	res := r.records[0].Result
	hp, _ := res["holder_proc"].(map[string]any)
	mp, _ := res["master_proc"].(map[string]any)
	start, _ := res["filer_counters_start"].(map[string]any)
	end, _ := res["filer_counters_end"].(map[string]any)
	if hp["VmHWMBytes"] != float64(4096) || mp["reset"] != true || start["a"] != float64(1) || end["a"] != float64(2) {
		t.Fatalf("fields %+v", res)
	}
	// Red: none of it by default.
	r = runEq(t, blockActions.Handler("v3_op_observe"), eqCase{name: "observe", params: map[string]string{"volume": "v1", "files": "skipped"}, rules: rules}, true)
	for _, c := range r.calls {
		if strings.Contains(c, "SeaweedFS_filer") || strings.Contains(c, "VmHWM") {
			t.Fatalf("read by default: %q", c)
		}
	}
	for _, k := range []string{"holder_proc", "master_proc", "filer_counters_start", "filer_counters_end"} {
		if _, has := r.records[0].Result[k]; has {
			t.Fatalf("%s recorded by default", k)
		}
	}
}

// v3_op_verify and v3_op_verify_orphans take timeout_minutes (1..600): the
// default is today's command (--timeout 30m) and runner deadline (1900 s),
// byte-identical; a larger value grows both, the deadline 100 s above the
// command's own bound; out of range is the runner's error, no command run.
func TestV0VerifyTimeout(t *testing.T) {
	for _, action := range []string{"v3_op_verify", "v3_op_verify_orphans"} {
		run := func(params map[string]string) eqRun {
			return runEq(t, blockActions.Handler(action), eqCase{name: "verify", params: params, rules: []eqRule{{"ops chunk verify", []eqAnswer{{out: `{"Complete":true}`}}}}}, true)
		}
		r := run(map[string]string{"volume": "v1"})
		if r.err != nil || len(r.calls) != 1 || !strings.HasSuffix(r.calls[0], " --timeout 30m") || r.records[0].Result["verify_timeout_minutes"] != "30" {
			t.Fatalf("%s default: %v %q %+v", action, r.err, r.calls, r.records)
		}
		if d, err := runnerDeadline(action, map[string]string{"volume": "v1"}); err != nil || d != 1900*time.Second {
			t.Fatalf("%s default deadline %s %v", action, d, err)
		}
		r = run(map[string]string{"volume": "v1", "timeout_minutes": "90"})
		d, _ := runnerDeadline(action, map[string]string{"volume": "v1", "timeout_minutes": "90"})
		if r.err != nil || !strings.HasSuffix(r.calls[0], " --timeout 90m") || d != 5500*time.Second || d <= 90*time.Minute {
			t.Fatalf("%s 90 minutes: %v %q deadline %s", action, r.err, r.calls, d)
		}
		for _, m := range []string{"0", "601", "x"} {
			if r := run(map[string]string{"volume": "v1", "timeout_minutes": m}); r.err == nil || len(r.calls) != 0 {
				t.Errorf("%s timeout_minutes %q: %v %q", action, m, r.err, r.calls)
			}
		}
	}
}

// v3_op_delete's extra_deadline_seconds (0..86400) adds to each attempt's
// runner deadline and never to the command (its --timeout bounds one sweep;
// a delete that progresses keeps sweeping): V0's 1 TiB delete ran past the
// fixed 90 s. Red: the declared deadline with the param is the sum, and
// without it the default is unchanged (90 s); the command is the same
// either way; out of range is the runner's error, no command run.
func TestV0DeleteExtraDeadline(t *testing.T) {
	if d, err := runnerDeadline("v3_op_delete", map[string]string{"volume": "v1"}); err != nil || d != 90*time.Second {
		t.Fatalf("default deadline %s %v", d, err)
	}
	if d, err := runnerDeadline("v3_op_delete", map[string]string{"volume": "v1", "extra_deadline_seconds": "1800"}); err != nil || d != 1890*time.Second {
		t.Fatalf("deadline with 1800 extra %s %v", d, err)
	}
	defer func(f func(time.Duration) time.Duration) { blockActions.Deadline = f }(blockActions.Deadline)
	var got time.Duration
	blockActions.Deadline = func(d time.Duration) time.Duration { got = d; return d }
	deleted := []eqRule{{"volume-delete", []eqAnswer{{out: "{}"}}}}
	run := func(params map[string]string) eqRun {
		got = 0
		return runEq(t, blockActions.Handler("v3_op_delete"), eqCase{name: "delete", params: params, rules: deleted}, true)
	}
	r := run(map[string]string{"volume": "v1"})
	if r.err != nil || len(r.calls) != 1 || got != 90*time.Second {
		t.Fatalf("default: %v %q deadline %s", r.err, r.calls, got)
	}
	base := r.calls[0]
	r = run(map[string]string{"volume": "v1", "extra_deadline_seconds": "1800"})
	if r.err != nil || len(r.calls) != 1 || got != 1890*time.Second || r.calls[0] != base {
		t.Fatalf("1800 extra: %v %q deadline %s (command must be %q)", r.err, r.calls, got, base)
	}
	for _, v := range []string{"-1", "86401", "x"} {
		if r := run(map[string]string{"volume": "v1", "extra_deadline_seconds": v}); r.err == nil || len(r.calls) != 0 {
			t.Errorf("extra_deadline_seconds %q: %v %q", v, r.err, r.calls)
		}
	}
}

// v3_op_delete passes an explicit --timeout so its budgets are kept: at the
// pin the command bounds the master resolve of the name, the single-filer
// check and each sweep (to the last progress + --timeout) by --timeout
// (cmd/sw-block/chunk_b.go:99, :53; cmd/sw-block/chunk_volume_delete.go:150,
// :195-197), so a delete that makes no progress answers within about 3 x
// --timeout. That must lie below the runner deadline with room for the
// process itself, or the runner cuts the answer off and records unknown. Red
// at the declaration before it: no --timeout, so the product's default 120 s
// (cmd/sw-block/chunk_volume_delete.go:35-37) above the 90 s deadline.
// sweep_timeout_seconds is checked like every int param: out of range is the
// runner's error, no command run.
func TestDeleteSweepTimeoutBelowDeadline(t *testing.T) {
	const margin = 15 * time.Second
	deleted := []eqRule{{"volume-delete", []eqAnswer{{out: "{}"}}}}
	sweep := func(call string) (time.Duration, bool) {
		f := strings.Fields(call)
		for i := 0; i+1 < len(f); i++ {
			if f[i] == "--timeout" {
				d, err := time.ParseDuration(f[i+1])
				return d, err == nil
			}
		}
		return 0, false
	}
	for _, params := range []map[string]string{
		{"volume": "v1"},
		{"volume": "v1", "extra_deadline_seconds": "1800", "sweep_timeout_seconds": "120"},
	} {
		d, err := runnerDeadline("v3_op_delete", params)
		if err != nil {
			t.Fatalf("%v: deadline: %v", params, err)
		}
		r := runEq(t, blockActions.Handler("v3_op_delete"), eqCase{name: "delete", params: params, rules: deleted}, true)
		if r.err != nil || len(r.calls) != 1 {
			t.Fatalf("%v: %v %q", params, r.err, r.calls)
		}
		s, ok := sweep(r.calls[0])
		if !ok {
			t.Fatalf("%v: the delete passes no --timeout, so the product's default 120 s per window (deadline %s): %q", params, d, r.calls[0])
		}
		if 3*s+margin > d {
			t.Errorf("%v: 3 x --timeout %s + %s is above the runner deadline %s", params, s, margin, d)
		}
	}
	for _, v := range []string{"0", "-1", "86401", "x"} {
		r := runEq(t, blockActions.Handler("v3_op_delete"), eqCase{name: "delete", params: map[string]string{"volume": "v1", "sweep_timeout_seconds": v}, rules: deleted}, true)
		if r.err == nil || len(r.calls) != 0 {
			t.Errorf("sweep_timeout_seconds %q: %v %q", v, r.err, r.calls)
		}
	}
}

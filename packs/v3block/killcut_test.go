package v3block

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

func TestCutCrashProofNeedsBothTypedReads(t *testing.T) {
	status := func(s string) *cutCrashStatus {
		t.Helper()
		var v cutCrashStatus
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatal(err)
		}
		return &v
	}
	head := func(s string) *cutCrashHead {
		t.Helper()
		var v cutCrashHead
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatal(err)
		}
		return &v
	}
	p := status(`{"Stats":{"StagedChunks":9007199254740993,"CutSeq":7}}`)
	for _, tc := range []struct {
		name, mode, last string
		want             bool
	}{
		{"current", "current", `{"CurrentCut":{"phase":"upload"}}`, true},
		{"missing current", "current", `{}`, false},
		{"missing phase", "current", `{"CurrentCut":{}}`, false},
		{"old rise", "counters", `{"Stats":{"StagedChunks":9007199254740994,"CutSeq":7}}`, true},
		{"already committed", "counters", `{"Stats":{"StagedChunks":9007199254740994,"CutSeq":8}}`, false},
		{"no rise", "counters", `{"Stats":{"StagedChunks":9007199254740993,"CutSeq":7}}`, false},
		{"reset", "counters", `{"Stats":{"StagedChunks":0,"CutSeq":0}}`, false},
		{"missing counters", "counters", `{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cutCrashInFlight(tc.mode, p, status(tc.last)); got != tc.want {
				t.Fatalf("in flight=%v, want %v", got, tc.want)
			}
		})
	}
	before := head(`{"Gen":9,"Position":42}`)
	for _, s := range []string{`{"Gen":10,"Position":42}`, `{"Gen":9,"Position":43}`, `{}`, `{"Gen":9}`} {
		if cutCrashUnpublished(before, head(s)) {
			t.Fatalf("credited changed/missing HEAD %s", s)
		}
	}
	if cutCrashUnpublished(before, nil) || !cutCrashUnpublished(before, head(`{"Gen":9,"Position":42}`)) {
		t.Fatal("HEAD presence/equality")
	}
}

type cutCrashNode struct {
	mu                            sync.Mutex
	calls                         []string
	status, after, signal         string
	rawStatus, preHead, gone      string
	statuses, heads               int
	started                       <-chan struct{}
	cutStarted, killed, cutExited chan struct{}
}

func (n *cutCrashNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	if strings.Contains(cmd, "ops chunk cut") && n.cutStarted != nil {
		close(n.cutStarted)
		defer close(n.cutExited)
		select {
		case <-n.killed:
		case <-ctx.Done():
			return "", "", 1, ctx.Err()
		}
		return "", "Post /chunk/cut: EOF after holder kill", 1, nil
	}
	if strings.Contains(cmd, "ops chunk show") {
		select {
		case <-n.started:
		case <-ctx.Done():
			return "", "", 1, ctx.Err()
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, cmd)
	switch {
	case strings.Contains(cmd, "curl "):
		n.statuses++
		if n.rawStatus != "" {
			return n.rawStatus, "", 0, nil
		}
		chunk := `{"Stats":{"StagedChunks":1,"CutSeq":7}}`
		if n.statuses > 1 {
			chunk = n.status
		}
		return `{"Volumes":[{"VolumeID":"v1","Chunk":` + chunk + `}]}`, "", 0, nil
	case strings.Contains(cmd, "ops chunk show"):
		n.heads++
		if n.heads > 1 {
			return n.after, "", 0, nil
		}
		if n.preHead != "" {
			return n.preHead, "", 0, nil
		}
		return `{"head":{"Gen":9,"Position":42}}`, "", 0, nil
	case strings.Contains(cmd, "kill -KILL"):
		if n.killed != nil {
			close(n.killed)
		}
		return n.signal, "", 0, nil
	case strings.Contains(cmd, "echo absent"):
		if n.gone != "" {
			return n.gone, "", 0, nil
		}
		return "absent", "", 0, nil
	}
	return "", "unexpected: " + cmd, 127, nil
}
func (n *cutCrashNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

func TestKillCutRecordsOrderedProofAndJoinsTypedCut(t *testing.T) {
	for _, tc := range []struct {
		name, mode, status, after, signal string
		want                              bool
	}{
		{"new", "current", `{"CurrentCut":{"phase":"upload"}}`, `{"head":{"Gen":9,"Position":42}}`, "sent " + cmdline(holderArgv), true},
		{"old", "counters", `{"Stats":{"StagedChunks":2,"CutSeq":7}}`, `{"head":{"Gen":9,"Position":42}}`, "sent " + cmdline(holderArgv), true},
		{"published", "current", `{"CurrentCut":{"phase":"commit"}}`, `{"head":{"Gen":10,"Position":43}}`, "sent " + cmdline(holderArgv), false},
		{"post head missing", "current", `{"CurrentCut":{"phase":"upload"}}`, `{"head":null}`, "sent " + cmdline(holderArgv), false},
		{"post malformed", "current", `{"CurrentCut":{"phase":"upload"}}`, `{`, "sent " + cmdline(holderArgv), false},
		{"identity gone", "current", `{"CurrentCut":{"phase":"upload"}}`, `{"head":{"Gen":9,"Position":42}}`, "gone", false},
		{"no trigger", "current", `{}`, `{}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started, joined := make(chan struct{}), make(chan struct{})
			n := &cutCrashNode{status: tc.status, after: tc.after, signal: tc.signal, started: started}
			oldNode, oldRun, oldNow := opNode, cutCrashRun, cutCrashNow
			opNode = func(*tr.ActionContext, string) (runner, error) { return n, nil }
			// A clock that moves 1 ms per status read: the cadence is
			// measured, not raced against the host clock's resolution.
			var clockMu sync.Mutex
			tick := time.Unix(0, 0)
			cutCrashNow = func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				tick = tick.Add(time.Millisecond)
				return tick
			}
			cutCrashRun = func(ctx context.Context, a *tr.ActionContext, _ tr.Action) error {
				defer close(joined)
				seq, err := a.History.Invoke(tr.HistoryRecord{Client: "c1", Op: opIDs["cut"], Verb: "cut", Volume: "v1"})
				close(started)
				if err != nil {
					return err
				}
				<-ctx.Done()
				return a.History.Complete(seq, tr.OutcomeUnknown, map[string]any{"detail": "caller ended"})
			}
			defer func() { opNode, cutCrashRun, cutCrashNow = oldNode, oldRun, oldNow }()
			a, path, _ := faultSetup(t)
			for k, v := range eqBaseVars() {
				a.Vars[k] = v
			}
			bound := 5 * time.Second
			if tc.name == "no trigger" {
				bound = 100 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(context.Background(), bound)
			defer cancel()
			out, err := v3OpKillCut(ctx, a, tr.Action{Params: map[string]string{"process": "blockvolume:0", "trigger": tc.mode}})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-joined:
			default:
				t.Fatal("cut goroutine not joined")
			}
			recs := closeRecords(t, a, path)
			var done tr.HistoryRecord
			cutInvoked, cutCompleted := false, false
			for _, r := range recs {
				if r.Verb == "cut" {
					cutInvoked = cutInvoked || r.Kind == tr.HistoryInvoke
					cutCompleted = cutCompleted || r.Kind == tr.HistoryComplete
				}
				if r.Kind == tr.HistoryComplete && r.Verb == "kill" {
					done = r
				}
			}
			if !cutInvoked || !cutCompleted {
				t.Fatal("typed cut invocation/completion missing")
			}
			if (out["value"] == tr.OutcomeOK) != tc.want || done.Result["not_exercised"] != !tc.want {
				t.Fatalf("result=%v, completion=%+v", out, done)
			}
			if tc.name == "no trigger" && strings.Contains(strings.Join(n.calls, "\n"), "kill -KILL") {
				t.Fatal("signal sent without trigger")
			}
			if tc.want {
				if done.Result["pre_kill_head"] == nil || done.Result["last_status"] == nil || done.Result["before_first_start_head"] == nil {
					t.Fatal("raw typed evidence lost")
				}
				prev, ok := done.Result["previous_status"].(map[string]any)
				if !ok || prev["Volumes"] == nil {
					t.Fatal("previous status is not the raw response", done.Result)
				}
				if done.Result["status_samples"].(float64) < 2 || done.Result["status_gap_max_ns"].(float64) != float64(time.Millisecond) {
					t.Fatal("cadence missing", done.Result)
				}
				if done.Result["in_flight_inferred"] != (tc.mode == "counters") {
					t.Fatal("inference not disclosed", done.Result)
				}
				order := strings.Join(n.calls, "\n")
				firstHead, kill, post := strings.Index(order, "ops chunk show"), strings.Index(order, "kill -KILL"), strings.LastIndex(order, "ops chunk show")
				lastStatus := firstHead + strings.Index(order[firstHead:], "curl ")
				gone := strings.Index(order, "echo absent")
				if !(firstHead < lastStatus && lastStatus < kill && kill < gone && gone < post) {
					t.Fatal("read/kill/read order", order)
				}
				v, err := loadVolume(a, "v1")
				if err != nil || v.Extra["killed_pid"] != "4242" {
					t.Fatal("restart lost killed holder", v, err)
				}
			}
		})
	}
}

// The real declared handler, including its detached-command protocol, sees
// the CLI lose its HTTP reply after the SIGKILL. It records unknown and
// returns nil; the deferred join must not turn a proven hit into a miss.
func TestKillCutRealUnknownHandlerKeepsCoverage(t *testing.T) {
	started, killed, exited := make(chan struct{}), make(chan struct{}), make(chan struct{})
	n := &cutCrashNode{status: `{"CurrentCut":{"phase":"upload"}}`, after: `{"head":{"Gen":9,"Position":42}}`, signal: "sent " + cmdline(holderArgv), started: started, cutStarted: started, killed: killed, cutExited: exited}
	host := &declared.SimHost{Inner: n}
	oldNode := opNode
	opNode = func(*tr.ActionContext, string) (runner, error) { return host, nil }
	defer func() { opNode = oldNode }()
	a, path, _ := faultSetup(t)
	for k, v := range eqBaseVars() {
		a.Vars[k] = v
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := v3OpKillCut(ctx, a, tr.Action{Params: map[string]string{"process": "blockvolume:0", "trigger": "current"}})
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("hit lost on real unknown handler: %v %v", out, err)
	}
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("cut CLI not reaped")
	}
	var unknown, hit bool
	for _, r := range closeRecords(t, a, path) {
		if r.Kind == tr.HistoryComplete {
			if r.Verb == "cut" {
				unknown = r.Outcome == tr.OutcomeUnknown
			}
			if r.Verb == "kill" {
				hit = r.Outcome == tr.OutcomeOK && r.Result["not_exercised"] == false
			}
		}
	}
	if !unknown || !hit {
		t.Fatalf("unknown cut=%v exercised kill=%v", unknown, hit)
	}
}

func TestKillCutNegativeReadsNeverAuthorizeSignal(t *testing.T) {
	for _, tc := range []struct {
		name, raw, pre, gone string
		signal               bool
	}{
		{"null first duplicate", `{"Volumes":[{"VolumeID":"v1","Chunk":null},{"VolumeID":"v1","Chunk":{"CurrentCut":{"phase":"upload"}}}]}`, "", "", false},
		{"duplicate", `{"Volumes":[{"VolumeID":"v1","Chunk":{}},{"VolumeID":"v1","Chunk":{}}]}`, "", "", false},
		{"missing status", `{"Volumes":[]}`, "", "", false},
		{"corrupt status", `{`, "", "", false},
		{"corrupt pre-head", "", `{`, "", false},
		{"uncertified death", "", "", "alive", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			n := &cutCrashNode{rawStatus: tc.raw, preHead: tc.pre, gone: tc.gone, status: `{"CurrentCut":{"phase":"upload"}}`, after: `{"head":{"Gen":9,"Position":42}}`, signal: "sent " + cmdline(holderArgv), started: started}
			oldNode, oldRun := opNode, cutCrashRun
			defer func() { opNode, cutCrashRun = oldNode, oldRun }()
			opNode = func(*tr.ActionContext, string) (runner, error) { return n, nil }
			cutCrashRun = func(ctx context.Context, _ *tr.ActionContext, _ tr.Action) error {
				close(started)
				<-ctx.Done()
				return nil
			}
			a, path, _ := faultSetup(t)
			for k, v := range eqBaseVars() {
				a.Vars[k] = v
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			out, err := v3OpKillCut(ctx, a, tr.Action{Params: map[string]string{"process": "blockvolume:0", "trigger": "current"}})
			if err != nil || out["value"] == tr.OutcomeOK {
				t.Fatalf("negative credited: %v %v", out, err)
			}
			closeRecords(t, a, path)
			cmds := strings.Join(n.calls, "\n")
			if strings.Contains(cmds, "kill -KILL") != tc.signal {
				t.Fatalf("unexpected signal: %s", cmds)
			}
			if tc.gone != "" && n.heads != 1 {
				t.Fatalf("post-kill HEAD read before death was certified: %d", n.heads)
			}
		})
	}
}

// sample_ms sets the pause after each sample that shows no in-flight cut
// (T5 S1: about 5 ms, so a short staging is not missed); without it the
// pause stays 20 ms, every other caller's cadence. The param is recorded in
// the kill's invoke args only when given. Red controls: a value outside
// 1..1000 ms or not whole milliseconds is refused before any command runs.
func TestKillCutSampleIntervalParam(t *testing.T) {
	for _, tc := range []struct {
		param    string
		want     time.Duration
		recorded any
	}{
		{"", 20 * time.Millisecond, nil},
		{"5", 5 * time.Millisecond, float64(5)},
		{"1000", time.Second, float64(1000)},
	} {
		t.Run("sample_ms="+tc.param, func(t *testing.T) {
			started := make(chan struct{})
			// The counters never rise: no sample is in flight, so every
			// sample is followed by the pause.
			n := &cutCrashNode{status: `{"Stats":{"StagedChunks":1,"CutSeq":7}}`, after: `{"head":{"Gen":9,"Position":42}}`, signal: "sent " + cmdline(holderArgv), started: started}
			var pauses []time.Duration
			oldNode, oldRun, oldPause := opNode, cutCrashRun, cutCrashPause
			defer func() { opNode, cutCrashRun, cutCrashPause = oldNode, oldRun, oldPause }()
			opNode = func(*tr.ActionContext, string) (runner, error) { return n, nil }
			cutCrashRun = func(ctx context.Context, _ *tr.ActionContext, _ tr.Action) error {
				close(started)
				<-ctx.Done()
				return nil
			}
			cutCrashPause = func(_ context.Context, d time.Duration) bool {
				pauses = append(pauses, d)
				return len(pauses) < 3
			}
			a, path, _ := faultSetup(t)
			for k, v := range eqBaseVars() {
				a.Vars[k] = v
			}
			params := map[string]string{"process": "blockvolume:0", "trigger": "counters"}
			if tc.param != "" {
				params["sample_ms"] = tc.param
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out, err := v3OpKillCut(ctx, a, tr.Action{Params: params})
			if err != nil || out["value"] == tr.OutcomeOK {
				t.Fatalf("no trigger credited or failed: %v %v", out, err)
			}
			if len(pauses) != 3 {
				t.Fatalf("pauses %v, want 3", pauses)
			}
			for _, d := range pauses {
				if d != tc.want {
					t.Fatalf("paused %s between samples, want %s", d, tc.want)
				}
			}
			if strings.Contains(strings.Join(n.calls, "\n"), "kill -KILL") {
				t.Fatal("signal sent without trigger")
			}
			for _, r := range closeRecords(t, a, path) {
				if r.Kind == tr.HistoryInvoke && r.Verb == "kill" {
					if got, ok := r.Args["sample_ms"]; ok != (tc.recorded != nil) || got != tc.recorded {
						t.Fatalf("invoke args sample_ms %v (present %v), want %v", got, ok, tc.recorded)
					}
				}
			}
		})
	}
	for _, bad := range []string{"0", "1001", "5ms", "-1", "+5", " 5", "x"} {
		n := &cutCrashNode{}
		oldNode := opNode
		opNode = func(*tr.ActionContext, string) (runner, error) { return n, nil }
		a, path, _ := faultSetup(t)
		for k, v := range eqBaseVars() {
			a.Vars[k] = v
		}
		_, err := v3OpKillCut(context.Background(), a, tr.Action{Params: map[string]string{"process": "blockvolume:0", "trigger": "counters", "sample_ms": bad}})
		opNode = oldNode
		closeRecords(t, a, path)
		if err == nil || !strings.Contains(err.Error(), "sample_ms") || len(n.calls) != 0 {
			t.Errorf("sample_ms %q: err %v, calls %q", bad, err, n.calls)
		}
	}
}

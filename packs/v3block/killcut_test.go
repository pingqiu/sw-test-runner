package v3block

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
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
	mu                    sync.Mutex
	calls                 []string
	status, after, signal string
	statuses, heads       int
	started               <-chan struct{}
}

func (n *cutCrashNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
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
		return `{"head":{"Gen":9,"Position":42}}`, "", 0, nil
	case strings.Contains(cmd, "kill -KILL"):
		return n.signal, "", 0, nil
	case strings.Contains(cmd, "echo absent"):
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
			oldNode, oldRun := opNode, cutCrashRun
			opNode = func(*tr.ActionContext, string) (runner, error) { return n, nil }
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
			defer func() { opNode, cutCrashRun = oldNode, oldRun }()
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
			if tc.want {
				if done.Result["pre_kill_head"] == nil || done.Result["last_status"] == nil || done.Result["before_first_start_head"] == nil {
					t.Fatal("raw typed evidence lost")
				}
				order := strings.Join(n.calls, "\n")
				firstHead, kill, post := strings.Index(order, "ops chunk show"), strings.Index(order, "kill -KILL"), strings.LastIndex(order, "ops chunk show")
				lastStatus := firstHead + strings.Index(order[firstHead:], "curl ")
				if !(firstHead < lastStatus && lastStatus < kill && kill < post) {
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

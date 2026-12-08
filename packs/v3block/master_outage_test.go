package v3block

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// Fake v3ctl transport: actual TCP is accepting from the beginning, but
// the resolve reply becomes available only at answerAt. No product runs.
type masterWireNode struct {
	*fakeNode
	url         string
	now         func() int64
	probeStarts *[]int64
}

func (n masterWireNode) Run(ctx context.Context, command string) (string, string, int, error) {
	if !strings.Contains(command, "v3ctl resolve") {
		return n.fakeNode.Run(ctx, command)
	}
	*n.probeStarts = append(*n.probeStarts, n.now())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.url, nil)
	if err != nil {
		return "", "", 3, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", 3, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusNotFound {
		return "", "", 3, err
	}
	return string(body), "", 1, err
}

func TestFaultRestartRecordsFirstMasterReplyOrTypedUnknown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		wait     time.Duration
		deadline time.Duration
		answers  bool
	}{
		{name: "tcp before reply", wait: 6 * time.Second, answers: true},
		{name: "never answers", wait: 350 * time.Millisecond},
		{name: "runner deadline clamps the probe", wait: 30 * time.Second, deadline: 350 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testkit.NewFixture(t)
			ctx, cancel := testkit.Deadline(t, t.Context(), 9*time.Second)
			defer cancel()
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			server := &http.Server{
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !tc.answers {
						select {
						case <-r.Context().Done():
						}
						return
					}
					if time.Since(start) < 4*time.Second {
						// Close without a usable RPC result.
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, resolveRefused)
				}),
			}
			done := make(chan struct{})
			f.OwnWorker(func() { _ = server.Close(); _ = listener.Close() }, done, time.Second)
			go func() {
				defer close(done)
				_ = server.Serve(listener)
			}()

			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
			if err != nil {
				t.Fatalf("fake master was not listening early: %v", err)
			}
			_ = conn.Close()

			actx, historyPath, e := faultSetup(t)
			e.master = listener.Addr().String()
			var probeStarts []int64
			node := masterWireNode{fakeNode: (&fakeNode{}).
				on("kill -KILL", ok("sent "+cmdline(masterArgv)+"\n")).
				on("/proc/77", ok("absent\n")).
				on("cat /w/owned", ok(masterLedger), ok(masterLedger), ok(masterLedger+"88 800 blockmaster-restart1\n")).
				on("/own.sh spawn", ok("88\n")).
				on("/proc/88", ok("start 800\n")),
				url:         "http://" + listener.Addr().String(),
				now:         actx.History.Now,
				probeStarts: &probeStarts,
			}
			if out, err := e.kill(ctx, actx, node, "blockmaster", time.Second); err != nil || out["value"] != tr.OutcomeOK {
				t.Fatalf("kill: %v %v", out, err)
			}
			if tc.deadline != 0 {
				e.deadline = tc.deadline
			}
			out, err := e.restartMasterOp(ctx, actx, node, "blockmaster", tc.wait, 0, "")
			if err != nil {
				t.Fatal(err)
			}
			recs := closeRecords(t, actx, historyPath)
			var kill, serving, outage, complete tr.HistoryRecord
			for _, r := range recs {
				switch {
				case r.Verb == "kill" && r.Kind == tr.HistoryInvoke:
					kill = r
				case r.Verb == "master_answering":
					serving = r
				case r.Verb == "realized_outage":
					outage = r
				case r.Verb == "restart" && r.Kind == tr.HistoryComplete:
					complete = r
				}
			}
			if kill.Seq == 0 || outage.Result["kill_seq"] != float64(kill.Seq) ||
				outage.Result["kill_mono_ns"] != float64(kill.MonoNs) ||
				outage.Result["restart_seq"] != float64(complete.Of) {
				t.Fatalf("outage is not linked to the actual kill/restart records: kill=%+v outage=%+v", kill, outage)
			}
			if tc.answers {
				if out["value"] != tr.OutcomeOK || serving.Seq == 0 || time.Since(start) < 4*time.Second {
					t.Fatalf("restart did not wait for the reply: out=%v serving=%+v", out, serving)
				}
				stamp, ok := serving.Result["answering_mono_ns"].(float64)
				start, hasStart := serving.Result["probe_start_mono_ns"].(float64)
				if !hasStart || len(probeStarts) < 2 ||
					start <= float64(probeStarts[len(probeStarts)-2]) ||
					start > float64(probeStarts[len(probeStarts)-1]) || start > stamp ||
					outage.Result["probe_start_mono_ns"] != nil {
					t.Fatalf("expected the successful probe's start on master_answering only: %+v %+v", serving, outage)
				}
				if !ok || stamp < float64(3*time.Second) ||
					outage.Result["answering_mono_ns"] != stamp || outage.Result["duration_ns"] != stamp-float64(kill.MonoNs) ||
					outage.Result["exceeds_max_seconds"] != false {
					t.Fatalf("outage measured from wrong anchor: %+v %+v", serving, outage)
				}
			} else if out["value"] != tr.OutcomeUnknown || serving.Seq != 0 ||
				complete.Result["code"] != "master_answering_unconfirmed" || outage.Result["status"] != "unknown" ||
				outage.Result["reason"] != "master_answering_unconfirmed" || outage.Result["answering_mono_ns"] != nil ||
				outage.Result["duration_ns"] != nil || time.Since(start) > 2*time.Second {
				t.Fatalf("unanswered restart was not bounded/typed: %+v", recs)
			}
			if tc.deadline != 0 && !strings.Contains(complete.Result["detail"].(string), "timeout after") {
				t.Fatalf("expected the runner deadline, got %+v", complete.Result)
			}
		})
	}
}

func TestRealizedOutageMarksAnAnsweredRestartOverTheBound(t *testing.T) {
	actx, historyPath, _ := faultSetup(t)
	ctx := declared.WithOp(t.Context(), declared.OpRef{History: actx.History, Seq: 12})
	killAt := actx.History.Now() - int64(time.Duration(genOutage.maxSeconds+1)*time.Second)
	if err := recordMasterOutage(ctx, actx.History, 4, killAt, actx.History.Now(), tr.OutcomeOK, nil); err != nil {
		t.Fatal(err)
	}
	recs := closeRecords(t, actx, historyPath)
	if len(recs) != 2 || recs[1].Verb != "realized_outage" || recs[1].Result["exceeds_max_seconds"] != true {
		t.Fatalf("expected over-bound outage, got %+v", recs)
	}
}

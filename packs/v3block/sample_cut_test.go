package v3block

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"testing"
	"time"
)

// The sampler's one read of /status/durable (samplePy), run by the interpreter the sampler uses: each sample carries
// the holder's Chunk.Stats.CutSeq and, from Chunk.Stats.LastCut (the last successful cut's own record), its guest write
// pause BarrierPauseNs, the in-pause device sync SyncNs, the per-candidate operations done in the pause
// PauseCandidateOps, the candidate visits CandidateVisits, and the pre-barrier sync's PreSyncNs, PreSyncRounds,
// TailBytes and TailOverBound, each as the status gives it: a field the status does not give stays absent, never 0
// (a build without the bounded pre-sync gives no tail). The counters it sampled before are kept.
func TestSampleRecordsTheLastCutsWritePause(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python3 to run the sampler's read")
		}
	}
	for _, c := range []struct {
		name, stats string
		lastCut     map[string]any // the sample's LastCut; nil: no LastCut key at all
		seq         any            // the sample's CutSeq (the existing field: null when the status has none)
	}{
		{"a cut's record", `{"CutSeq":3,"CutsOK":3,"StagedChunks":9,"DirtyChunks":1,"LastCut":{"BarrierPauseNs":1234567,"SyncNs":900000,"PauseCandidateOps":0,"CandidateVisits":17,"TotalNs":9}}`,
			map[string]any{"BarrierPauseNs": float64(1234567), "SyncNs": float64(900000), "PauseCandidateOps": float64(0), "CandidateVisits": float64(17)}, float64(3)},
		// a product with the bounded pre-barrier sync: its passes, the tail the pause flushes, and the over-bound flag
		{"the pre-barrier tail", `{"CutSeq":7,"StagedChunks":0,"DirtyChunks":0,"LastCut":{"BarrierPauseNs":5,"SyncNs":1,"PauseCandidateOps":0,"CandidateVisits":2,"PreSyncNs":800,"PreSyncRounds":3,"TailBytes":65536,"TailOverBound":false}}`,
			map[string]any{"BarrierPauseNs": float64(5), "SyncNs": float64(1), "PauseCandidateOps": float64(0), "CandidateVisits": float64(2),
				"PreSyncNs": float64(800), "PreSyncRounds": float64(3), "TailBytes": float64(65536), "TailOverBound": false}, float64(7)},
		// a product that reports the barrier's release apart from the guest pause (outside it)
		{"the barrier's release", `{"CutSeq":9,"StagedChunks":0,"DirtyChunks":0,"LastCut":{"BarrierPauseNs":5,"SyncNs":1,"PauseCandidateOps":0,"BarrierReleaseNs":250000}}`,
			map[string]any{"BarrierPauseNs": float64(5), "SyncNs": float64(1), "PauseCandidateOps": float64(0), "BarrierReleaseNs": float64(250000)}, float64(9)},
		{"a tail over the bound", `{"CutSeq":8,"StagedChunks":0,"DirtyChunks":0,"LastCut":{"TailBytes":2097152,"TailOverBound":true}}`,
			map[string]any{"TailBytes": float64(2097152), "TailOverBound": true}, float64(8)},
		{"zeros are the status's own values", `{"CutSeq":1,"StagedChunks":0,"DirtyChunks":0,"LastCut":{"BarrierPauseNs":0,"SyncNs":0,"PauseCandidateOps":0,"CandidateVisits":0}}`,
			map[string]any{"BarrierPauseNs": float64(0), "SyncNs": float64(0), "PauseCandidateOps": float64(0), "CandidateVisits": float64(0)}, float64(1)},
		{"only the fields the status gives", `{"CutSeq":4,"StagedChunks":0,"DirtyChunks":0,"LastCut":{"BarrierPauseNs":5,"PauseCandidateOps":2}}`,
			map[string]any{"BarrierPauseNs": float64(5), "PauseCandidateOps": float64(2)}, float64(4)},
		{"no LastCut", `{"CutSeq":2,"StagedChunks":0,"DirtyChunks":0}`, nil, float64(2)},
		{"a LastCut without any of them", `{"StagedChunks":0,"DirtyChunks":0,"LastCut":{"TotalNs":5}}`, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"Volumes":[{"VolumeID":"v1","Chunk":{"CurrentCut":null,"Stats":` + c.stats + `}}]}`))
			}))
			defer srv.Close()
			// the read bounds itself (urlopen timeout=3); the process gets a deadline of its own all the same
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, py, "-c", samplePy, srv.URL+"/status/durable?volume=v1").Output()
			if err != nil {
				t.Fatalf("the sampler's read failed: %v", err)
			}
			var r map[string]any
			if err := json.Unmarshal(out, &r); err != nil {
				t.Fatalf("not one JSON line: %q", out)
			}
			for _, k := range []string{"t", "CurrentCut", "StagedChunks", "DirtyChunks", "CutsOK", "CutSeq", "Hydration"} {
				if _, ok := r[k]; !ok {
					t.Errorf("the sample lost %s: %s", k, out)
				}
			}
			if r["CutSeq"] != c.seq {
				t.Errorf("CutSeq %v, want %v", r["CutSeq"], c.seq)
			}
			lc, has := r["LastCut"]
			if c.lastCut == nil {
				if has {
					t.Errorf("a LastCut the status does not give is recorded: %s", out)
				}
				return
			}
			if m, ok := lc.(map[string]any); !ok || !reflect.DeepEqual(m, c.lastCut) {
				t.Errorf("LastCut %v, want %v", lc, c.lastCut)
			}
		})
	}
}

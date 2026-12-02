package v3block

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
)

// The sampler's one read of /status/durable (samplePy), run by the interpreter the sampler uses: each sample carries
// the holder's Chunk.Stats.CutSeq and Chunk.Stats.LastCut.BarrierPauseNs (the last successful cut's guest write
// pause) as the status gives them; a pause the status does not give stays absent, never 0. The counters it sampled
// before are kept.
func TestSampleRecordsTheLastCutsWritePause(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python3 to run the sampler's read")
		}
	}
	for _, c := range []struct {
		name, stats string
		pause       any // the sample's LastCut.BarrierPauseNs; nil: no LastCut key at all
		seq         any // the sample's CutSeq (the existing field: null when the status has none)
	}{
		{"a cut's pause", `{"CutSeq":3,"CutsOK":3,"StagedChunks":9,"DirtyChunks":1,"LastCut":{"BarrierPauseNs":1234567,"TotalNs":9}}`, float64(1234567), float64(3)},
		{"a zero pause is the status's own value", `{"CutSeq":1,"StagedChunks":0,"DirtyChunks":0,"LastCut":{"BarrierPauseNs":0}}`, float64(0), float64(1)},
		{"no LastCut", `{"CutSeq":2,"StagedChunks":0,"DirtyChunks":0}`, nil, float64(2)},
		{"a LastCut without the pause", `{"StagedChunks":0,"DirtyChunks":0,"LastCut":{"TotalNs":5}}`, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"Volumes":[{"VolumeID":"v1","Chunk":{"CurrentCut":null,"Stats":` + c.stats + `}}]}`))
			}))
			defer srv.Close()
			out, err := exec.Command(py, "-c", samplePy, srv.URL+"/status/durable?volume=v1").Output()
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
			if c.pause == nil {
				if has {
					t.Errorf("a pause the status does not give is recorded: %s", out)
				}
				return
			}
			m, ok := lc.(map[string]any)
			if !ok || m["BarrierPauseNs"] != c.pause {
				t.Errorf("LastCut %v, want BarrierPauseNs %v", lc, c.pause)
			}
		})
	}
}

package v3block

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// until_complete: a sampler paired with one typed operation in a parallel
// phase ends once a completion of that operation's verb is recorded after
// its start; an observation of the same verb, an invocation, or a
// completion from before the start does not end it. The start and end
// records name until_complete.
func TestSampleResourcesEndsAtUntilComplete(t *testing.T) {
	var cut uint64
	_, recs, err := sampleRun(t, sampleHost(), map[string]string{"until": "-", "until_complete": "cut"}, nil, func(h *tr.History, tick int) {
		switch tick {
		case 1:
			h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "cut"}) // an observation is no answer
		case 2:
			seq, err := h.Invoke(tr.HistoryRecord{Client: "c1", Op: "HolderInterface.Commit", Verb: "cut", Volume: "v01"})
			if err != nil {
				t.Error(err)
			}
			cut = seq
		case 3:
			if err := h.Complete(cut, tr.OutcomeUnknown, map[string]any{"code": "remote_full"}); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	end := sessionLast(t, recs, "resource_sampling_end")
	if end["samples"] != float64(3) || end["stopped_by"] != "until" {
		t.Fatalf("end %v: three samples, stopped once the cut answered", end)
	}
	start := sessionLast(t, recs, "resource_sampling_start")
	if u, _ := start["until_complete"].([]any); len(u) != 1 || u[0] != "cut" {
		t.Fatalf("start %v: until_complete not named", start)
	}
	if u, _ := end["until_complete"].([]any); len(u) != 1 || u[0] != "cut" {
		t.Fatalf("end %v: until_complete not named", end)
	}
	// A completion from BEFORE the step does not end it.
	began := time.Now()
	_, recs, err = sampleRun(t, sampleHost(), map[string]string{"until": "-", "until_complete": "cut", "duration_seconds": "1"}, func(h *tr.History) {
		seq, err := h.Invoke(tr.HistoryRecord{Client: "c1", Op: "HolderInterface.Commit", Verb: "cut", Volume: "v01"})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Complete(seq, tr.OutcomeOK, nil); err != nil {
			t.Fatal(err)
		}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if end := sessionLast(t, recs, "resource_sampling_end"); end["stopped_by"] != "duration" || time.Since(began) < time.Second {
		t.Fatalf("end %v after %v: a completion before the start ended the step", end, time.Since(began))
	}
	// A run that names no until_complete records none.
	_, recs, err = sampleRun(t, sampleHost(), map[string]string{"duration_seconds": "1"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, named := sessionLast(t, recs, "resource_sampling_start")["until_complete"]; named {
		t.Fatal("until_complete recorded on a step that names none")
	}
}

// The watch counts a completion only for until_complete and an observation
// only for until; both sets must be seen.
func TestSampleWatchWaitsForBothSets(t *testing.T) {
	p := filepath.Join(t.TempDir(), "h.jsonl")
	body := `{"seq":1,"kind":"complete","of":9,"verb":"gen_coverage","mono_ns":1}` + "\n" +
		`{"seq":2,"kind":"observe","verb":"cut","mono_ns":1}` + "\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	w := newSampleWatch(0, []string{"gen_coverage"})
	w.completes([]string{"cut"})
	if w.poll(p) {
		t.Fatal("a completion of an until verb or an observation of an until_complete verb ended the watch")
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"seq":3,"kind":"complete","of":8,"verb":"cut","mono_ns":1}` + "\n")
	f.Close()
	if w.poll(p) {
		t.Fatal("the watch ended before gen_coverage was observed")
	}
	f, _ = os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"seq":4,"kind":"observe","verb":"gen_coverage","mono_ns":1}` + "\n")
	f.Close()
	if !w.poll(p) {
		t.Fatal("both sets seen, the watch did not end")
	}
}

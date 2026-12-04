package v3block

// The sampler follows the generator's pool slots: with spares, a name that
// leaves the run for good gives its slot to a spare (a gen_slot record),
// and every sweep samples the current occupant of each slot (its volume
// and its holders) plus the volumes outside the slots, so the faulted
// holders stay sampled for the whole soak and a sweep stays the slots plus
// the session's volume, never every declared spare.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

func slotRec(h *tr.History, slot int, name, replaces string) {
	r := map[string]any{"slot": slot, "name": name}
	if replaces != "" {
		r["replaces"], r["replaced_state"] = replaces, "deleted"
	}
	_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_slot", Result: r})
}

func TestSampleResourcesFollowsThePoolSlots(t *testing.T) {
	node := sampleHost()
	// f001 (the third spec volume: its first host's status port 20032) is
	// held by a running holder; v01's holder a-v01 runs too.
	node.ledger += "5000 888 blockvolume-a-f001\n"
	node.procs["blockvolume-a-f001"] = `{"pid": 5000, "start": "888", "VmRSSBytes": 20000000, "FDCount": 30, "Threads": 10, "Unread": {}, "why": "", "state": "owned"}`
	node.metrics["127.0.0.1:20032"] = `{"Memory": {"RSSBytes": 19000000, "HeapInuseBytes": 7000000, "HeapSysBytes": 12000000}, "ChunkStats": null, "FormatLevel": 1, "Unread": {}}`
	node.dirs["f001"] = `["f001-0badc0de"]`
	_, recs, err := sampleRun(t, node, map[string]string{"volumes": "v01 v02 sv", "_spec": "v01 v02 f001 f002 sv"},
		func(h *tr.History) { slotRec(h, 0, "v01", ""); slotRec(h, 1, "v02", "") },
		func(h *tr.History, tick int) {
			switch tick {
			case 1:
				slotRec(h, 0, "f001", "v01") // v01 deleted: f001 takes slot 0
			case 2:
				h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "gen_coverage"})
				h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "session_end", Volume: "sv"})
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	per := map[float64][]string{}  // tick -> volumes sampled
	held := map[float64][]string{} // tick -> holders sampled
	for _, s := range samples(recs, "volume") {
		per[s["tick"].(float64)] = append(per[s["tick"].(float64)], fmt.Sprint(s["volume"]))
	}
	for _, s := range samples(recs, "holder") {
		held[s["tick"].(float64)] = append(held[s["tick"].(float64)], fmt.Sprint(s["holder"], "/", s["volume"]))
	}
	for tick, want := range map[float64][]string{1: {"sv", "v01", "v02"}, 2: {"f001", "sv", "v02"}} {
		got := per[tick]
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("sweep %v sampled volumes %v, want %v (each slot's occupant and sv)", tick, got, want)
		}
		if len(got) > 2+1 {
			t.Errorf("sweep %v: %d volumes, more than the 2 slots and sv", tick, len(got))
		}
	}
	if !slices.Contains(held[2], "blockvolume-a-f001/f001") {
		t.Errorf("sweep 2 holders %v: the spare's holder is not sampled", held[2])
	}
	for _, h := range held[2] {
		if h == "blockvolume-a-v01/v01" || h == "blockvolume-b-v01/v01" {
			t.Errorf("sweep 2 samples %s, the slot's earlier occupant", h)
		}
	}
	if !slices.Contains(held[1], "blockvolume-a-v01/v01") {
		t.Errorf("sweep 1 holders %v: v01 held slot 0 then", held[1])
	}
}

// Without gen_slot records (a run without spares, or no generator) the
// sampler samples its volumes as before.
func TestSampleResourcesWithoutSlotsSamplesItsVolumes(t *testing.T) {
	node := sampleHost()
	_, recs, err := sampleRun(t, node, map[string]string{"volumes": "v01 v02"}, nil, func(h *tr.History, tick int) {
		h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "gen_coverage"})
		h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "session_end", Volume: "sv"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range samples(recs, "volume") {
		got = append(got, fmt.Sprint(s["volume"]))
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"v01", "v02"}) {
		t.Fatalf("volumes %v", got)
	}
}

// failingReader reads its data, then fails (not at its end: a failed read
// of the history), or, eof set, answers the end.
type failingReader struct {
	data []byte
	off  int
	eof  bool
}

func (r *failingReader) Read(p []byte) (int, error) {
	if r.off >= len(r.data) {
		if r.eof {
			return 0, io.EOF
		}
		return 0, errors.New("input/output error")
	}
	n := copy(p, r.data[r.off:])
	r.off += n
	return n, nil
}
func (r *failingReader) Seek(off int64, _ int) (int64, error) { r.off = int(off); return off, nil }
func (r *failingReader) Close() error                         { return nil }

// enumerationUnread are the sweeps' records of an enumeration not read
// (kind ledger, state unread) that name the generator's slot map, by tick.
func enumerationUnread(recs []tr.HistoryRecord) map[float64][]string {
	out := map[float64][]string{}
	for _, s := range samples(recs, "ledger") {
		if s["state"] == "unread" && s["source"] == "gen_slot" {
			out[s["tick"].(float64)] = append(out[s["tick"].(float64)], fmt.Sprint(s["why"]))
		}
	}
	return out
}

func endBoth(h *tr.History) {
	h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "gen_coverage"})
	h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "session_end", Volume: "sv"})
}

// Review round 2 P2-4: a slot map the sampler could not read is missing
// coverage, never a sweep of the old scope taken as complete. A failed read
// of the history (not its end, not a last line still being written), a
// gen_slot record that does not parse, and a current occupant the sampler
// cannot resolve to its holders (no cluster spec record) are each recorded
// in that sweep as its enumeration unread (kind ledger, state unread,
// source gen_slot, why), which RG owes like a failed read of the ledger.
func TestSampleResourcesSlotTrackingFailuresAreUnread(t *testing.T) {
	t.Run("a failed read", func(t *testing.T) {
		node := sampleHost()
		defer func(f func(string) (io.ReadSeekCloser, error)) { slotOpen = f }(slotOpen)
		fail := false
		slotOpen = func(p string) (io.ReadSeekCloser, error) {
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}
			if fail {
				return &failingReader{data: b[:len(b)/2]}, nil
			}
			return &failingReader{data: b, eof: true}, nil
		}
		_, recs, err := sampleRun(t, node, map[string]string{"volumes": "v01 v02 sv", "_spec": "v01 v02 f001 sv"},
			func(h *tr.History) { slotRec(h, 0, "v01", ""); slotRec(h, 1, "v02", "") },
			func(h *tr.History, tick int) {
				switch tick {
				case 1:
					fail = true
				case 2:
					endBoth(h)
				}
			})
		if err != nil {
			t.Fatal(err)
		}
		un := enumerationUnread(recs)
		if len(un[2]) == 0 {
			t.Fatalf("sweep 2 read the slot map through a failed read and recorded no unread enumeration: %v", un)
		}
		if len(un[1]) != 0 {
			t.Fatalf("sweep 1 (its read reached the end) recorded %v", un[1])
		}
	})
	t.Run("the history cannot be opened", func(t *testing.T) {
		node := sampleHost()
		defer func(f func(string) (io.ReadSeekCloser, error)) { slotOpen = f }(slotOpen)
		slotOpen = func(string) (io.ReadSeekCloser, error) { return nil, errors.New("permission denied") }
		_, recs, err := sampleRun(t, node, map[string]string{"volumes": "v01 v02"}, nil, func(h *tr.History, tick int) { endBoth(h) })
		if err != nil {
			t.Fatal(err)
		}
		if un := enumerationUnread(recs); len(un[1]) == 0 {
			t.Fatalf("an unopened history recorded no unread enumeration: %v", un)
		}
	})
	t.Run("a gen_slot record that does not parse", func(t *testing.T) {
		node := sampleHost()
		_, recs, err := sampleRun(t, node, map[string]string{"volumes": "v01 v02 sv", "_spec": "v01 v02 f001 sv"},
			func(h *tr.History) {
				slotRec(h, 0, "v01", "")
				slotRec(h, 1, "v02", "")
				_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_slot", Result: map[string]any{"slot": "zero", "name": "f001"}})
			},
			func(h *tr.History, tick int) {
				if tick == 2 {
					endBoth(h)
				}
			})
		if err != nil {
			t.Fatal(err)
		}
		un := enumerationUnread(recs)
		if len(un[1]) == 0 || len(un[2]) == 0 {
			t.Fatalf("a slot record that does not parse: unread enumeration by sweep %v, want every sweep after it", un)
		}
	})
	t.Run("an occupant with no cluster spec record", func(t *testing.T) {
		node := sampleHost()
		_, recs, err := sampleRun(t, node, map[string]string{"volumes": "v01 v02 sv", "_spec": "v01 v02 f001 sv"},
			func(h *tr.History) { slotRec(h, 0, "v01", ""); slotRec(h, 1, "v02", ""); slotRec(h, 0, "f009", "v01") },
			func(h *tr.History, tick int) { endBoth(h) })
		if err != nil {
			t.Fatal(err)
		}
		un := enumerationUnread(recs)
		if len(un[1]) == 0 || !strings.Contains(strings.Join(un[1], " "), "f009") {
			t.Fatalf("an unresolved occupant: unread enumeration %v, want one naming f009", un)
		}
		var vols []string
		for _, s := range samples(recs, "volume") {
			vols = append(vols, fmt.Sprint(s["volume"]))
		}
		if !slices.Contains(vols, "f009") || slices.Contains(vols, "v01") {
			t.Fatalf("volumes sampled %v: want the occupant f009 (its listing needs no spec record), not v01", vols)
		}
	})
}

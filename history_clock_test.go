package testrunner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A history opened on a clock stamps each record by it, and Now reads it;
// OpenHistory's stamps are this process's clock, as before.
func TestHistoryOnAClockStampsByIt(t *testing.T) {
	at := int64(7_000)
	h, err := OpenHistoryClock(filepath.Join(t.TempDir(), "h.jsonl"), func() int64 { return at })
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := h.Observe(HistoryObserve, HistoryRecord{Client: "c1", Verb: "o", Volume: "v"}); err != nil {
		t.Fatal(err)
	}
	at = 9_000
	if h.Now() != 9_000 {
		t.Fatalf("Now %d, want the clock's 9000", h.Now())
	}
	b, err := os.ReadFile(h.Path())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	var r HistoryRecord
	if err := json.Unmarshal([]byte(lines[0]), &r); err != nil || len(lines) != 1 || r.MonoNs != 7_000 {
		t.Fatalf("records %q (%v), want one stamped 7000", lines, err)
	}
}

package stage2io

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func sha(c byte) string { return strings.Repeat(string(c), 64) }

func journalOf(t *testing.T, es ...entry) string {
	t.Helper()
	var b bytes.Buffer
	if err := appendEntries(&b, es); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestReadJournalLastGenerationWins(t *testing.T) {
	j := journalOf(t, entry{0, sha('a'), 1}, entry{1, sha('b'), 1}, entry{0, sha('c'), 2})
	got, err := readJournal(strings.NewReader(j), 2)
	if err != nil || len(got) != 2 || got[0].SHA != sha('c') {
		t.Fatalf("%v %v", got, err)
	}
}

// A journal that is not whole is not evidence of any of its blocks.
func TestReadJournalRefusesWhatIsNotWhole(t *testing.T) {
	full := journalOf(t, entry{0, sha('a'), 1}, entry{1, sha('b'), 1}, entry{2, sha('c'), 1})
	lines := strings.SplitAfter(full, "\n")
	for name, c := range map[string]struct {
		j      string
		expect int
	}{
		"truncated last line":          {full[:len(full)-20], -1},
		"a malformed middle line":      {lines[0] + "{\"lba\":1,\n" + lines[2], -1},
		"a short sha":                  {`{"lba":0,"sha":"ab","gen":1}` + "\n", -1},
		"generation 0":                 {`{"lba":0,"sha":"` + sha('a') + `","gen":0}` + "\n", -1},
		"two contents, one generation": {journalOf(t, entry{0, sha('a'), 1}, entry{0, sha('b'), 1}), -1},
		"the final entry dropped":      {lines[0] + lines[1], 3},
		"a middle entry dropped":       {lines[0] + lines[2], 3},
		"a smaller load":               {full, 4},
		"empty with an expected load":  {"", 3},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := readJournal(strings.NewReader(c.j), c.expect); err == nil {
				t.Fatalf("accepted %d blocks", len(got))
			}
		})
	}
	if _, err := readJournal(strings.NewReader(full), 3); err != nil {
		t.Fatalf("the whole journal: %v", err)
	}
}

type failingReader struct{ after string }

func (f *failingReader) Read(p []byte) (int, error) {
	if f.after != "" {
		n := copy(p, f.after)
		f.after = f.after[n:]
		return n, nil
	}
	return 0, errors.New("EIO")
}

func TestReadJournalRefusesAReadError(t *testing.T) {
	j := journalOf(t, entry{0, sha('a'), 1})
	if _, err := readJournal(&failingReader{after: j}, -1); err == nil || !strings.Contains(err.Error(), "EIO") {
		t.Fatalf("err %v", err)
	}
}

type failingWriter struct{ room int }

func (f *failingWriter) Write(p []byte) (int, error) {
	if len(p) > f.room {
		return 0, errors.New("ENOSPC")
	}
	f.room -= len(p)
	return len(p), nil
}

func TestAppendEntriesReportsAWriteError(t *testing.T) {
	es := []entry{{0, sha('a'), 1}, {1, sha('b'), 1}}
	if err := appendEntries(&failingWriter{room: 90}, es); err == nil {
		t.Fatal("a full journal went unreported")
	}
}

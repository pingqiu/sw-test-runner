package main

// Test helpers without the product: compiled in the runner's tests and, by
// scenarios/m1/build-m1filer.sh, in the product-side tests too.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard) // the product's HEAD-write log lines
	os.Exit(m.Run())
}

// records parses the history, every line one JSON object with a kind.
func records(t *testing.T, b []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("history line %q: %v", sc.Text(), err)
		}
		if m["k"] == nil {
			t.Fatalf("history line without a kind: %s", sc.Text())
		}
		out = append(out, m)
	}
	return out
}

func completes(t *testing.T, b []byte) []cplRec {
	t.Helper()
	var out []cplRec
	for _, line := range bytes.Split(b, []byte("\n")) {
		if !bytes.Contains(line, []byte(`"k":"cpl"`)) {
			continue
		}
		var c cplRec
		if err := json.Unmarshal(line, &c); err != nil {
			t.Fatal(err)
		}
		if c.Op == opCreateVolume {
			continue
		}
		out = append(out, c)
	}
	return out
}

func sums(t *testing.T, b []byte) []sumRec {
	t.Helper()
	var out []sumRec
	for _, line := range bytes.Split(b, []byte("\n")) {
		if !bytes.Contains(line, []byte(`"k":"sum"`)) {
			continue
		}
		var s sumRec
		if err := json.Unmarshal(line, &s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

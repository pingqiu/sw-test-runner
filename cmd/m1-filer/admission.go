package main

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
)

// admitted reports whether the history holds an established fill of
// cumulative target n: a step record (the run's own typed record) whose
// occupancy, counted by listing after the step, was the whole target. A
// measure at N is admitted only then; a fill that left a chunk missing,
// and a point no fill reached, are not.
func admitted(historyPath string, n int64) (bool, error) {
	f, err := os.Open(historyPath)
	if err != nil {
		return false, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	ok := false
	for sc.Scan() {
		line := sc.Bytes()
		if !strings.Contains(string(line[:min(len(line), 16)]), `"k":"step"`) {
			continue
		}
		var s stepRec
		if json.Unmarshal(line, &s) == nil && s.Target == n {
			ok = s.Established // the last step of that target decides
		}
	}
	return ok, sc.Err()
}

type admissionRec struct {
	K        string `json:"k"`
	Inv      int64  `json:"inv"`
	Point    string `json:"point"`
	N        int64  `json:"n"`
	Admitted bool   `json:"admitted"`
	Reason   string `json:"reason,omitempty"`
}

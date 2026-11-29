package declared

import (
	"strings"
	"testing"
)

// pick durable_head_lsn takes this volume's HeadLSN only while its frontier
// is known; every other answer names why it read nothing.
func TestPickDurableHeadLSN(t *testing.T) {
	for _, c := range []struct {
		answer string
		lsn    uint64
		why    string
	}{
		{`{"Volumes":[{"VolumeID":"v2","FrontierKnown":true,"HeadLSN":3},{"VolumeID":"v1","FrontierKnown":true,"HeadLSN":4711}]}`, 4711, ""},
		{`{"Volumes":[{"VolumeID":"v1","FrontierKnown":true,"HeadLSN":0}]}`, 0, ""},
		{`{"Volumes":[{"VolumeID":"v1","FrontierKnown":false,"HeadLSN":9}]}`, 0, "frontier is not known"},
		{`{"Volumes":[{"VolumeID":"v1","FrontierKnown":true}]}`, 0, "no HeadLSN"},
		{`{"Volumes":[{"VolumeID":"v2","FrontierKnown":true,"HeadLSN":9}]}`, 0, "no volume v1"},
		{`not json`, 0, "not JSON"},
	} {
		lsn, why := pickDurableHeadLSN(c.answer, "v1")
		if lsn != c.lsn || (c.why == "") != (why == "") || !strings.Contains(why, c.why) {
			t.Errorf("%s: %d %q, want %d %q", c.answer, lsn, why, c.lsn, c.why)
		}
	}
}

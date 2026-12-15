package declared

import (
	"strings"
	"testing"
)

const storeA = `"ReplicaID":"r1","Path":"/d/v1.bin","Impl":"walstore","StoreID":"aa11","Epoch":3,"EndpointVersion":1`

// pick durable_head_lsn takes this volume's HeadLSN only while its frontier
// is known and its store carries a superblock id, with the store's identity;
// every other answer names why it read nothing.
func TestPickDurableHeadLSN(t *testing.T) {
	for _, c := range []struct {
		answer string
		lsn    uint64
		id     string
		why    string
	}{
		{`{"ReplicaID":"r1","Volumes":[{"VolumeID":"v2",` + storeA + `,"FrontierKnown":true,"HeadLSN":3},{"VolumeID":"v1",` + storeA + `,"FrontierKnown":true,"HeadLSN":4711}]}`, 4711, "r1|r1|/d/v1.bin|walstore|aa11|3|1", ""},
		{`{"ReplicaID":"r1","Volumes":[{"VolumeID":"v1",` + storeA + `,"FrontierKnown":true,"HeadLSN":0}]}`, 0, "r1|r1|/d/v1.bin|walstore|aa11|3|1", ""},
		{`{"Volumes":[{"VolumeID":"v1",` + storeA + `,"FrontierKnown":false,"HeadLSN":9}]}`, 0, "", "frontier is not known"},
		{`{"Volumes":[{"VolumeID":"v1",` + storeA + `,"FrontierKnown":true}]}`, 0, "", "no HeadLSN"},
		{`{"Volumes":[{"VolumeID":"v1","FrontierKnown":true,"HeadLSN":9}]}`, 0, "", "no StoreID"},
		{`{"Volumes":[{"VolumeID":"v1",` + storeA + `,"FrontierKnown":true,"HeadLSN":9},{"VolumeID":"v1",` + storeA + `,"FrontierKnown":true,"HeadLSN":10}]}`, 0, "", "twice"},
		{`{"Volumes":[{"VolumeID":"v2",` + storeA + `,"FrontierKnown":true,"HeadLSN":9}]}`, 0, "", "no volume v1"},
		{`not json`, 0, "", "not JSON"},
	} {
		lsn, id, why := pickDurableHeadLSN(c.answer, "v1")
		if lsn != c.lsn || id != c.id || (c.why == "") != (why == "") || !strings.Contains(why, c.why) {
			t.Errorf("%s: %d %q %q, want %d %q %q", c.answer, lsn, id, why, c.lsn, c.id, c.why)
		}
	}
	// Any identity field that changes changes the identity.
	_, base, _ := pickDurableHeadLSN(`{"ReplicaID":"r1","Volumes":[{"VolumeID":"v1",`+storeA+`,"FrontierKnown":true,"HeadLSN":1}]}`, "v1")
	for _, change := range [][2]string{{`"StoreID":"aa11"`, `"StoreID":"bb22"`}, {`"Path":"/d/v1.bin"`, `"Path":"/e/v1.bin"`}, {`"Epoch":3`, `"Epoch":4`}, {`"EndpointVersion":1`, `"EndpointVersion":2`}, {`"Impl":"walstore"`, `"Impl":"walstore-chunk"`}} {
		_, id, why := pickDurableHeadLSN(`{"ReplicaID":"r1","Volumes":[{"VolumeID":"v1",`+strings.Replace(storeA, change[0], change[1], 1)+`,"FrontierKnown":true,"HeadLSN":1}]}`, "v1")
		if why != "" || id == base {
			t.Errorf("%s -> %s: identity %q unchanged (%s)", change[0], change[1], id, why)
		}
	}
}

// after_ok's names (the result, the before name, and each one's _unread)
// must not collide with an io result or with each other.
func TestAfterOKNamesMustNotCollide(t *testing.T) {
	read := func(result, before string) *AfterRead {
		return &AfterRead{Command: []Word{{Text: "curl"}}, Pick: "durable_head_lsn", Volume: "v1", Result: result, Before: before, RunnerDeadlineSeconds: 1, Cite: "c"}
	}
	for _, c := range []struct {
		name   string
		r      *AfterRead
		result map[string]string
		bad    bool
	}{
		{"distinct", read("lsn_after", "lsn_before"), map[string]string{"dev": "x"}, false},
		{"result is an io result", read("dev", "lsn_before"), map[string]string{"dev": "x"}, true},
		{"result's unread is an io result", read("lsn_after", ""), map[string]string{"lsn_after_unread": ""}, true},
		{"before equals result", read("lsn", "lsn"), nil, true},
		{"before is result's unread", read("lsn", "lsn_unread"), nil, true},
		{"before's unread is an io result (empty value)", read("lsn_after", "lsn_before"), map[string]string{"lsn_before_unread": ""}, true},
	} {
		err := afterOKNamesCollide(c.r, c.result)
		if (err != nil) != c.bad {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

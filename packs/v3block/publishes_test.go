package v3block

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

// publishLog is the publish command's answer: the host clock at
// 2026-12-08 20:05:00 UTC, its zone, then grep -n's lines of the
// blockmaster log.
func publishLog(lines ...string) string {
	now := time.Date(2026, 12, 8, 20, 5, 0, 0, time.UTC).UnixNano()
	return strings.Join(append([]string{"now=" + strconv.FormatInt(now, 10) + " tz=+0000"}, lines...), "\n") + "\n"
}

const (
	pubV2 = "12:2026/12/08 20:04:06.897175 blockmaster: volume=v1 authority published replica r1 epoch=1 endpoint_version=2 (RefreshEndpoint)"
	pubV3 = "40:2026/12/08 20:04:58.500000 blockmaster: volume=v1 authority published replica r1 epoch=1 endpoint_version=3 (RefreshEndpoint)"
)

// v3_master_publishes records each blockmaster publish line once, as one
// observe holder_readmit placed on the history's clock by the read's one
// clock sample (readmit_ts within readmit_ts_u, the read's bracket); a
// second read records only the lines after the first's; a read with no
// name is refused; a read leaves its completion record only when whole.
func TestMasterPublishesRecordsEachLineOnce(t *testing.T) {
	actx, p, e := faultSetup(t)
	if _, err := e.masterPublishes(context.Background(), actx, (&fakeNode{}).on("authority published", ok(publishLog(pubV2))), ""); err == nil {
		t.Error("a read with no name was not refused")
	}
	before := actx.History.Now()
	if _, err := e.masterPublishes(context.Background(), actx, (&fakeNode{}).on("authority published", ok(publishLog(pubV2))), "publishes-1x"); err != nil {
		t.Fatal(err)
	}
	after := actx.History.Now()
	if actx.Vars[unitReadVar("publishes-1x")] != "1" {
		t.Errorf("completion record %q, want 1", actx.Vars[unitReadVar("publishes-1x")])
	}
	if _, err := e.masterPublishes(context.Background(), actx, (&fakeNode{}).on("authority published", ok(publishLog(pubV2, pubV3))), "publishes-2x"); err != nil {
		t.Fatal(err)
	}
	recs := unitReads(t, actx, p, "holder_readmit")
	if len(recs) != 2 {
		t.Fatalf("%d holder_readmit records, want 2 (each line once): %+v", len(recs), recs)
	}
	r := recs[0].Result
	if r["volume"] != "v1" || r["replica"] != "r1" || pubNum(r["epoch"]) != 1 || pubNum(r["endpoint_version"]) != 2 || r["reason"] != "RefreshEndpoint" || pubNum(r["line"]) != 12 {
		t.Errorf("first record %+v", r)
	}
	// 20:04:06.897175 is 53.102825 s before the read's clock sample (20:05:00).
	ts, u := pubNum(r["readmit_ts"]), pubNum(r["readmit_ts_u"])
	want := int64(53102825000)
	if u < 0 || ts < before-want-u || ts > after-want+u {
		t.Errorf("readmit_ts %d +- %d, want the read's bracket [%d, %d] less %d", ts, u, before, after, want)
	}
	if pubNum(recs[1].Result["endpoint_version"]) != 3 {
		t.Errorf("second record %+v", recs[1].Result)
	}
}

// A malformed publish line, an unreadable log or clock fail the read:
// nothing recorded, no completion record, the run's unit evidence marked
// incomplete (v3_judgeable then judges nothing).
func TestMasterPublishesFailsClosed(t *testing.T) {
	for name, a := range map[string]fakeAnswer{
		"malformed line":  ok(publishLog(pubV2, "13:2026/12/08 20:04:07 blockmaster: volume=v1 authority published replica r1 epoch=x")),
		"no clock sample": ok(pubV2 + "\n"),
		"log unreadable":  {errOut: "no /w/log/blockmaster.log", code: 3},
	} {
		actx, p, e := faultSetup(t)
		if _, err := e.masterPublishes(context.Background(), actx, (&fakeNode{}).on("authority published", a), "publishes-1x"); err == nil {
			t.Errorf("%s: the read did not fail", name)
		}
		if actx.Vars[unitReadVar("publishes-1x")] != "" || actx.Vars[unitEvidenceVar] == "" {
			t.Errorf("%s: completion %q, mark %q", name, actx.Vars[unitReadVar("publishes-1x")], actx.Vars[unitEvidenceVar])
		}
		if recs := unitReads(t, actx, p, "holder_readmit"); len(recs) != 0 {
			t.Errorf("%s: %d records after a failed read", name, len(recs))
		}
	}
}

func pubNum(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	}
	return -1
}

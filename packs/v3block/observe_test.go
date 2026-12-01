package v3block

import (
	"errors"
	"reflect"
	"testing"
)

// The shape `ops chunk show` prints: the product's decoded HEAD with its Go
// field names, the snapshots map keyed by name.
const chunkShowTwoSnaps = `{"volume":{"Name":"v1"},"head":{"Gen":4,"VolumeID":"2ba321a7b77b064af31a86e5e1bbc096","Epoch":1,"Holder":"a-v1/r1","ClaimID":"c","Activity":0,"Current":null,"Position":9,"Snapshots":{"s2":{"Root":"r2","Position":9},"s1":{"Root":"r1","Position":5}},"State":""}}`

func TestObserveChunkShowRecordsSnapshotNamesSorted(t *testing.T) {
	res := map[string]any{}
	observeChunkShow(res, chunkShowTwoSnaps+"\n", 0, nil)
	if got := res["snapshots"]; !reflect.DeepEqual(got, []string{"s1", "s2"}) {
		t.Fatalf("snapshots %v", got)
	}
	want := map[string]any{"gen": uint64(4), "epoch": uint64(1), "holder": "a-v1/r1", "state": ""}
	if !reflect.DeepEqual(res["head"], want) {
		t.Fatalf("head %v", res["head"])
	}
	if _, ok := res["snapshots_error"]; ok {
		t.Fatalf("snapshots_error on a readable HEAD: %v", res)
	}
}

func TestObserveChunkShowNoSnapshotsIsAnEmptyList(t *testing.T) {
	res := map[string]any{}
	observeChunkShow(res, `{"head":{"Gen":2,"Epoch":1,"Holder":"a-v1/r1","Snapshots":null,"State":""}}`, 0, nil)
	if got, ok := res["snapshots"].([]string); !ok || len(got) != 0 {
		t.Fatalf("snapshots %#v, want an empty list", res["snapshots"])
	}
}

func TestObserveChunkShowWithoutHeadRecordsWhy(t *testing.T) {
	for name, c := range map[string]struct {
		out  string
		code int
		err  error
	}{
		"exit":       {`{"code":"volume_not_found"}`, 1, nil},
		"unreadable": {`not json`, 0, nil},
		"no head":    {`{"volume":{}}`, 0, nil},
		"transport":  {``, -1, errors.New("ssh: down")},
	} {
		res := map[string]any{}
		observeChunkShow(res, c.out, c.code, c.err)
		if _, ok := res["snapshots"]; ok {
			t.Fatalf("%s: snapshots recorded without a HEAD: %v", name, res)
		}
		if s, _ := res["snapshots_error"].(string); s == "" {
			t.Fatalf("%s: no snapshots_error: %v", name, res)
		}
	}
}

// HEAD's format version, as `ops chunk show` prints it (Go field name
// Version; absent on a v1.0 HEAD, which reads as version 0).
func TestObserveChunkShowRecordsHeadVersion(t *testing.T) {
	for name, c := range map[string]struct {
		out  string
		want int
	}{
		"v1.0, absent": {`{"head":{"Gen":2,"Epoch":1,"Holder":"a-v1/r1","State":""}}`, 0},
		"v1.0, zero":   {`{"head":{"Gen":2,"Version":0,"Epoch":1,"Holder":"a-v1/r1","State":""}}`, 0},
		"v1.1":         {`{"head":{"Gen":7,"Version":1,"Epoch":1,"Holder":"a-v1/r1","State":""}}`, 1},
	} {
		res := map[string]any{}
		observeChunkShow(res, c.out, 0, nil)
		if got, ok := res["head_version"].(int); !ok || got != c.want {
			t.Fatalf("%s: head_version %#v, want %d", name, res["head_version"], c.want)
		}
	}
	res := map[string]any{}
	observeChunkShow(res, `{"code":"volume_not_found","message":"x"}`, 1, nil)
	if _, ok := res["head_version"]; ok {
		t.Fatalf("head_version recorded without a HEAD: %v", res)
	}
}

// An older binary's typed refusal of a newer HEAD (v1.0.2,
// layout.ErrHeadNewerVersion through the CLI's error body: code internal, the
// error's text as the message) is recorded as newer_version with the version
// it names. Any other internal error, or the text under another code, is not.
func TestObserveChunkShowRecordsANewerVersionRefusal(t *testing.T) {
	const newer = `{"code":"internal","message":"layout: malformed: HEAD written by a newer version: use a newer binary (version 1; this binary reads only the v1.0 format)","retryable":false}`
	res := map[string]any{}
	observeChunkShow(res, newer+"\n", 1, nil)
	se, _ := res["show_error"].(map[string]any)
	if se == nil || se["newer_version"] != 1 || se["code"] != "internal" {
		t.Fatalf("show_error %#v, want newer_version 1", res["show_error"])
	}
	if _, ok := res["head"]; ok {
		t.Fatalf("a refused HEAD recorded as read: %v", res)
	}
	for name, out := range map[string]string{
		"other internal":   `{"code":"internal","message":"layout: malformed: HEAD bytes are not canonical","retryable":false}`,
		"another code":     `{"code":"conflict","message":"layout: malformed: HEAD written by a newer version: use a newer binary (version 1; this binary reads only the v1.0 format)"}`,
		"no version named": `{"code":"internal","message":"layout: malformed: HEAD written by a newer version: use a newer binary"}`,
		"exit 0":           newer,
	} {
		res := map[string]any{}
		code := 1
		if name == "exit 0" {
			code = 0
		}
		observeChunkShow(res, out, code, nil)
		if se, _ := res["show_error"].(map[string]any); se != nil {
			if _, ok := se["newer_version"]; ok {
				t.Fatalf("%s: newer_version recorded: %#v", name, se)
			}
		}
	}
}

package v3block

import (
	"context"
	"fmt"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pingqiu/sw-test-runner/declared"
)

// The storm's schedule replays from its seed: the same seed, the same order
// of volumes; another seed, another order. A volume in flight is never handed
// out twice, and none is handed out when all are in flight.
func TestStormPickerReplaysFromTheSeed(t *testing.T) {
	order := func(seed int64) []int {
		p := newStormPicker(10, seed)
		var out []int
		for k := 0; k < 30; k++ {
			i, ok := p.take()
			if !ok {
				t.Fatal("a free volume was not handed out")
			}
			out = append(out, i)
			p.done(i)
		}
		return out
	}
	a, b, c := order(7), order(7), order(8)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("seed 7 gave %v then %v", a, b)
	}
	if reflect.DeepEqual(a, c) {
		t.Fatalf("seeds 7 and 8 gave the same order %v", a)
	}
	p := newStormPicker(4, 1)
	seen := map[int]bool{}
	for k := 0; k < 4; k++ {
		i, ok := p.take()
		if !ok || seen[i] {
			t.Fatalf("take %d: %d %v, already in flight %v", k, i, ok, seen)
		}
		seen[i] = true
	}
	if i, ok := p.take(); ok {
		t.Fatalf("volume %d handed out while every volume is in flight", i)
	}
	p.done(2)
	if i, ok := p.take(); !ok || i != 2 {
		t.Fatalf("after 2 finished: %d %v", i, ok)
	}
}

// A timed command's output gives the window on the host clock, the command's
// own output and its exit code; anything else is not taken for a window.
func TestStormTimedReadsTheWindow(t *testing.T) {
	inv, cmp, body, code, err := stormTimed("1733280000000000001\n{\"ok\":true}\nsecond line\nSTORM_RC=3\n1733280000500000002\n")
	if err != nil || inv != 1733280000000000001 || cmp != 1733280000500000002 || body != "{\"ok\":true}\nsecond line" || code != 3 {
		t.Fatalf("%d %d %q %d %v", inv, cmp, body, code, err)
	}
	for _, bad := range []string{"", "1733280000000000001\nSTORM_RC=0\n", "x\nbody\nSTORM_RC=0\n1733280000500000002", "1733280000000000001\nbody\n1733280000500000002", "1733280000000000001\nbody\n0\n1733280000500000002"} {
		if _, _, _, _, err := stormTimed(bad); err == nil {
			t.Fatalf("%q was read as a window", bad)
		}
	}
	// An answer glued to the exit code (no newline between) is not a window.
	if _, _, _, _, err := stormTimed("1733280000000000001\n{\"ok\":true}STORM_RC=0\n1733280000500000002\n"); err == nil {
		t.Fatal("a glued answer was read as a window")
	}
}

// The wrapper itself, through bash: a command whose answer has no trailing
// newline (sw-block's snapshot answer) still gives its window, body and code.
func TestStormTimedCommandWrapsAnAnswerWithoutANewline(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	for _, c := range []struct {
		cmd, body string
		code      int
	}{{`printf '{"ok":true}'`, `{"ok":true}`, 0}, {`printf 'line\n'; exit 3`, "line", 3}, {`true`, "", 0}} {
		wrapped := stormTimedCommand(c.cmd)
		out, err := exec.Command("bash", "-c", wrapped).Output()
		if err != nil {
			t.Fatal(err)
		}
		_, _, body, code, err := stormTimed(string(out))
		if err != nil || body != c.body || code != c.code {
			t.Fatalf("%s: body %q code %d err %v (output %q)", c.cmd, body, code, err, out)
		}
	}
}

// Retention keeps the newest and drops the oldest.
func TestStormRetainKeepsTheNewest(t *testing.T) {
	s := []stormSnap{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}}
	kept, drop := stormRetain(s, 3)
	if len(kept) != 3 || kept[0].Name != "b" || len(drop) != 1 || drop[0].Name != "a" {
		t.Fatalf("kept %v drop %v", kept, drop)
	}
	if kept, drop := stormRetain(s[:2], 3); len(kept) != 2 || drop != nil {
		t.Fatalf("under the limit: kept %v drop %v", kept, drop)
	}
}

// Only a verified restore that does not hold its writes counts as
// restore/refused (the action's failure); a product refusal or an unknown at
// an earlier step is counted under that step.
func TestStormCountKeySeparatesIntegrityFromRefusals(t *testing.T) {
	for _, c := range []struct {
		e    stormEvent
		want string
	}{
		{stormEvent{Kind: "restore", Step: "verify", Result: "refused"}, "restore/refused"},
		{stormEvent{Kind: "restore", Result: "ok"}, "restore/ok"},
		{stormEvent{Kind: "restore", Step: "restore", Result: "refused"}, "restore_restore/refused"},
		{stormEvent{Kind: "restore", Step: "attach", Result: "unknown"}, "restore_attach/unknown"},
		{stormEvent{Kind: "snapshot", Result: "unknown"}, "snapshot/unknown"},
	} {
		if got := stormCountKey(c.e); got != c.want {
			t.Fatalf("%+v: %s, want %s", c.e, got, c.want)
		}
	}
}

// Spares are placed in the cluster spec, each on its own ports, and are not
// volumes of the set (nothing creates or attaches them but a restore).
func TestClusterSpecPlacesSpares(t *testing.T) {
	s := &vsSet{}
	for i := 1; i <= 2; i++ {
		name := []string{"", "v001", "v002"}[i]
		s.Volumes = append(s.Volumes, vsVolume{Name: name, Hosts: vsSpecHosts(20000, i, name)})
	}
	s.Spares = append(s.Spares, vsVolume{Name: "vr001", Hosts: vsSpecHosts(20000, 3, "vr001")})
	spec := vsClusterSpec(s)
	if !strings.Contains(spec, "  - id: vr001\n") || !strings.Contains(spec, "server_id: a-vr001") {
		t.Fatalf("spec does not place the spare:\n%s", spec)
	}
	ports := map[string]string{}
	for _, v := range append(s.Volumes, s.Spares...) {
		for _, h := range v.Hosts {
			for _, a := range []string{h.Data, h.Ctrl, h.Status, h.NVMe} {
				if prev, ok := ports[a]; ok {
					t.Fatalf("%s used by %s and %s", a, prev, v.Name)
				}
				ports[a] = v.Name
			}
		}
	}
}

// fakeHost records appends to the event record and fails the ones it is told to.
type fakeHost struct {
	mu      sync.Mutex
	failAt  map[int]bool // call numbers (1-based) that fail
	calls   int
	written strings.Builder
	procs   map[string]string // pid -> start of a running process
	signals []string
}

func (f *fakeHost) Run(_ context.Context, cmd string) (string, string, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(cmd, "cat >> ") {
		f.calls++
		if f.failAt[f.calls] {
			return "", "disk full", 1, nil
		}
		body := cmd[strings.Index(cmd, "\n")+1:]
		f.written.WriteString(strings.TrimSuffix(body, "STORM_EVENTS_EOF\n"))
		return "", "", 0, nil
	}
	for pid, start := range f.procs { // declared.ProcStartCmd("/proc", pid)
		if cmd == declared.ProcStartCmd("/proc", pid) {
			return "start " + start, "", 0, nil
		}
	}
	return "absent\n", "", 0, nil
}

func (f *fakeHost) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	f.mu.Lock()
	f.signals = append(f.signals, cmd)
	f.mu.Unlock()
	return "sent", "", 0, nil
}

// A failed append keeps its events: nothing recorded is dropped, the failure
// is counted, and a later append writes them (by sequence number, once).
func TestStormEventRecordKeepsEventsAcrossAFailedAppend(t *testing.T) {
	host := &fakeHost{failAt: map[int]bool{1: true}}
	r := &stormRun{node: host, eventsAt: "/w/events.jsonl", counts: map[string]int{}}
	r.record(stormEvent{Kind: "restore", Result: "refused", Step: "verify", Target: "vr001"})
	if err := r.flush(context.Background()); err == nil {
		t.Fatal("the failed append was not reported")
	}
	r.record(stormEvent{Kind: "restore", Result: "ok", Target: "vr002"})
	if err := r.flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := host.written.String()
	if !strings.Contains(got, `"seq":1,`) || !strings.Contains(got, `"target":"vr001"`) || !strings.Contains(got, `"seq":2,`) || r.flushFails != 1 || len(r.pending) != 0 {
		t.Fatalf("record %q, failures %d, pending %d", got, r.flushFails, len(r.pending))
	}
}

// Events go out in chunks one shell argument can hold.
func TestStormChunksStayUnderTheArgumentLimit(t *testing.T) {
	var events []stormEvent
	for i := 0; i < 2000; i++ {
		events = append(events, stormEvent{Seq: i + 1, Kind: "snapshot", Detail: strings.Repeat("x", 100)})
	}
	chunks := stormChunks(events)
	lines := 0
	for _, c := range chunks {
		if len(c) > stormChunk {
			t.Fatalf("a chunk of %d bytes", len(c))
		}
		lines += strings.Count(string(c), "\n")
	}
	if len(chunks) < 2 || lines != 2000 {
		t.Fatalf("%d chunks, %d lines", len(chunks), lines)
	}
}

// Every restore period needs its own spare, failed attempts included.
func TestStormSparesNeededCoversEveryPeriod(t *testing.T) {
	for _, c := range []struct {
		secs  int
		every time.Duration
		want  int
	}{{3600, time.Minute, 60}, {600, time.Minute, 10}, {601, time.Minute, 11}, {600, 0, 0}} {
		if got := stormSparesNeeded(c.secs, c.every); got != c.want {
			t.Fatalf("%d s every %v: %d, want %d", c.secs, c.every, got, c.want)
		}
	}
}

// A restore with no spare left, or no snapshot to restore, is recorded,
// never silently skipped.
func TestStormRestoreRecordsExhaustion(t *testing.T) {
	r := &stormRun{s: &vsSet{Volumes: []vsVolume{{Name: "v001"}}}, counts: map[string]int{}, snaps: map[int][]stormSnap{0: {{Name: "st1"}}}}
	r.restore(context.Background(), 0)
	r.snaps = map[int][]stormSnap{}
	r.restore(context.Background(), 0)
	if r.counts["restore_skipped/refused"] != 2 || !strings.Contains(r.pending[0].Detail, "no spare") || !strings.Contains(r.pending[1].Detail, "no completed snapshot") {
		t.Fatalf("counts %v pending %+v", r.counts, r.pending)
	}
}

// A pid that now names another process (its start time differs) is never
// signalled, and counts as the owned process gone; the owned one is.
func TestStopOwnedNeverSignalsAReusedPID(t *testing.T) {
	host := &fakeHost{procs: map[string]string{"4242": "999"}}
	if why := stopOwned(context.Background(), host, "4242", "123", time.Second); why != "" || len(host.signals) != 0 {
		t.Fatalf("a reused pid: %q, signals %v", why, host.signals)
	}
	host = &fakeHost{procs: map[string]string{"4242": "123"}}
	go func() {
		time.Sleep(300 * time.Millisecond)
		host.mu.Lock()
		delete(host.procs, "4242")
		host.mu.Unlock()
	}()
	if why := stopOwned(context.Background(), host, "4242", "123", 5*time.Second); why != "" || len(host.signals) != 1 || !strings.Contains(host.signals[0], "kill -TERM 4242") {
		t.Fatalf("the owned pid: %q, signals %v", why, host.signals)
	}
	if why := stopOwned(context.Background(), host, "4242", "", time.Second); why == "" {
		t.Fatal("a pid without its start time was treated as owned")
	}
	_ = fmt.Sprint()
}

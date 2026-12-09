package v3block

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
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

// stormRunFor is a run over one volume whose snapshot deletes answer by name.
func stormRunFor(keep, limit int, answer func(name string) (string, string)) *stormRun {
	return &stormRun{s: &vsSet{Volumes: []vsVolume{{Name: "v001"}}}, counts: map[string]int{}, keep: keep, limit: limit,
		snaps: map[int][]stormSnap{}, pinned: map[int][]stormSnap{}, maybe: map[int][]stormSnap{}, full: map[int]bool{}, lastRetry: map[int]time.Time{},
		deleter: func(_ *vsVolume, name string) (string, string) { return answer(name) }}
}

func snapNames(s []stormSnap) string {
	var n []string
	for _, x := range s {
		n = append(n, x.Name)
	}
	return strings.Join(n, ",")
}

// Retention keeps the newest and deletes the oldest. A delete that fails
// (not for dependents) puts its snapshot back, still counted, and ends the
// pass; the next pass tries it again.
func TestStormRetainKeepsTheNewest(t *testing.T) {
	fail := true
	r := stormRunFor(3, 10, func(name string) (string, string) {
		if name == "a" && fail {
			return "unknown", "holder not answering (curl exit 7)"
		}
		return "ok", ""
	})
	r.snaps[0] = []stormSnap{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}, {Name: "e"}}
	r.retain(context.Background(), 0)
	if got := snapNames(r.snaps[0]); got != "a,b,c,d,e" || r.counts["delete/unknown"] != 1 {
		t.Fatalf("after a failed delete: %s, counts %v", got, r.counts)
	}
	fail = false
	r.retain(context.Background(), 0)
	if got := snapNames(r.snaps[0]); got != "c,d,e" || r.counts["delete/ok"] != 2 || len(r.pinned[0]) != 0 {
		t.Fatalf("kept %s, counts %v", got, r.counts)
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
	if strings.HasPrefix(cmd, "kill ") { // stopPID's signal, unchecked by identity
		f.signals = append(f.signals, cmd)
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

// A volume whose pid has no recorded start is never signalled, even when the
// pid names a live process now: its stop is unknown. With its start, a pid
// that now names another process is not signalled either.
func TestVsStopNeverSignalsAPIDWithoutItsStart(t *testing.T) {
	host := &fakeHost{procs: map[string]string{"4242": "999"}}
	o := vsStopOne(context.Background(), host, &vsVolume{Name: "v1", PID: "4242"})
	if o.Result != "unknown" || !strings.Contains(o.Detail, "no recorded start") {
		t.Fatalf("a pid without its start: %+v", o)
	}
	for _, c := range host.signals {
		if strings.Contains(c, "kill") {
			t.Fatalf("a pid without its start was signalled: %q", c)
		}
	}
	o = vsStopOne(context.Background(), host, &vsVolume{Name: "v1", PID: "4242", PIDStart: "123"})
	for _, c := range host.signals {
		if strings.Contains(c, "kill") {
			t.Fatalf("signalled: %q (outcome %+v)", c, o)
		}
	}
}

// A dependents refusal pins the snapshot: it is tried once, leaves the
// rotation, and counts against the volume's limit; kept and pinned never pass
// the limit, and a volume full of pins is at its limit.
func TestStormPinsASnapshotARestoreDependsOn(t *testing.T) {
	if !stormPinnedRefusal(`layout_refused: layout: a snapshot has dependents: snapshot "st000398" has 1`) ||
		!stormPinnedRefusal("snapshot_has_dependents: layout: a snapshot has dependents") ||
		stormPinnedRefusal("layout_refused: layout: generation moved") || stormPinnedRefusal("holder not answering (curl exit 7)") {
		t.Fatal("the dependents refusal is misread")
	}
	// Odd snapshots were restored from: their deletes are refused for dependents.
	deletes := map[string]int{}
	r := stormRunFor(6, 4, func(name string) (string, string) {
		deletes[name]++
		var n int
		fmt.Sscanf(name, "st%06d", &n)
		if n%2 == 1 {
			return "unknown", `layout_refused: layout: a snapshot has dependents: snapshot "` + name + `" has 1`
		}
		return "ok", ""
	})
	for n := 1; n <= 40 && r.stormRoom(0) == ""; n++ {
		r.snaps[0] = append(r.snaps[0], stormSnap{Name: fmt.Sprintf("st%06d", n)}) // what snapshot() does, then its retention
		r.retain(context.Background(), 0)
		// Room for the next snapshot while the pins leave any: kept + pinned
		// stay below the limit; once pins fill it, the newest alone is kept.
		if held := len(r.snaps[0]) + len(r.pinned[0]); held > r.limit || (len(r.pinned[0]) < r.limit-1 && held > r.limit-1) {
			t.Fatalf("after st%06d: %d kept + %d pinned, limit %d", n, len(r.snaps[0]), len(r.pinned[0]), r.limit)
		}
	}
	for name, n := range deletes {
		if n != 1 {
			t.Fatalf("%s deleted %d times", name, n)
		}
	}
	if r.counts["delete/unknown"] != 0 || r.counts["delete/refused"] != r.limit-1 || len(r.pinned[0]) != r.limit-1 {
		t.Fatalf("counts %v, pinned %s", r.counts, snapNames(r.pinned[0]))
	}
	if why := r.stormRoom(0); !strings.HasPrefix(why, "at_limit:") {
		t.Fatalf("a volume full of pins: %q", why)
	}
	r.skipFull(0, "at_limit: x")
	r.skipFull(0, "at_limit: x")
	if r.counts["snapshot_skipped/refused"] != 1 {
		t.Fatalf("the at-limit skip recorded %d times", r.counts["snapshot_skipped/refused"])
	}
}

// The master the driver owns is the one its launch read: a pid that is now
// another process, or gone, or a pid without its launch start, is refused.
func TestStormAdmitsOnlyTheLaunchedMaster(t *testing.T) {
	host := &fakeHost{procs: map[string]string{"77": "500"}}
	if err := stormAdmitMaster(context.Background(), host, "77", "500"); err != nil {
		t.Fatalf("the launched master: %v", err)
	}
	for name, c := range map[string][2]string{
		"reused before the driver": {"77", "400"},
		"gone":                     {"78", "500"},
		"no launch start":          {"77", ""},
		"gone, no launch start":    {"78", ""},
	} {
		if err := stormAdmitMaster(context.Background(), host, c[0], c[1]); err == nil {
			t.Fatalf("%s: admitted", name)
		}
	}
}

// The unmount census, run by a real shell against a mount table file: ok only
// from a table that was read and does not hold the mount point.
func TestStormUnmountCensusNeverReadsAFailureAsAbsence(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the census runs on Linux hosts")
	}
	dir := t.TempDir()
	table := filepath.Join(dir, "mountinfo")
	oldU, oldM := stormUmount, stormMountinfo
	t.Cleanup(func() { stormUmount, stormMountinfo = oldU, oldM })
	stormUmount, stormMountinfo = "true", table
	run := func() (string, int) {
		out, err := exec.Command("bash", "-c", stormUnmountCmd("/w/restores/vr001")).CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		return strings.TrimSpace(lastLine(string(out))), code
	}
	if got, code := run(); got != "census-failed" || code == 0 {
		t.Fatalf("no table: %q exit %d", got, code)
	}
	os.WriteFile(table, []byte("36 35 98:0 / /w/restores/vr001 rw - ext4 /dev/nvme9n1 rw\n"), 0o644)
	if got, _ := run(); got != "still-mounted" {
		t.Fatalf("mounted: %q", got)
	}
	os.WriteFile(table, []byte("36 35 98:0 / /w/restores/vr0010 rw - ext4 /dev/nvme9n1 rw\n"), 0o644)
	if got, code := run(); got != "not-mounted" || code != 0 {
		t.Fatalf("absent: %q exit %d", got, code)
	}
}

// stormTurns drives worker turns on volume 0 (each completed snapshot then
// retained, as snapshot() does) and returns how many took a snapshot.
func stormTurns(r *stormRun, from, n int) int {
	took := 0
	r.snapshotFn = func(i, seq int) {
		r.snaps[i] = append(r.snaps[i], stormSnap{Name: fmt.Sprintf("st%06d", seq)})
		r.retain(context.Background(), i)
	}
	for k := from; k < from+n; k++ {
		if r.turn(context.Background(), 0, k) {
			took++
		}
	}
	return took
}

// Ordinary snapshots that reach the limit because deletes failed for a while
// are not a permanent skip: once deletes succeed again, the worker's turn
// retains and snapshots resume. A volume full of pins stays skipped, recorded
// once, with no delete retried.
func TestStormRecoversFromTransientDeleteFailuresAtTheLimit(t *testing.T) {
	old := stormRetryEvery
	stormRetryEvery = 0
	t.Cleanup(func() { stormRetryEvery = old })
	failing, deletes := true, 0
	r := stormRunFor(6, 4, func(name string) (string, string) {
		deletes++
		if failing {
			return "unknown", "holder not answering (curl exit 7)"
		}
		return "ok", ""
	})
	if took := stormTurns(r, 1, 10); took != 4 || r.stormRoom(0) == "" {
		t.Fatalf("while deletes fail: %d snapshots taken (want the limit, 4), room %q", took, r.stormRoom(0))
	}
	if r.counts["snapshot_skipped/refused"] != 1 {
		t.Fatalf("the stretch at the limit recorded %d skips", r.counts["snapshot_skipped/refused"])
	}
	failing = false
	if took := stormTurns(r, 11, 5); took != 5 {
		t.Fatalf("after deletes recover: %d of 5 turns took a snapshot (kept %s)", took, snapNames(r.snaps[0]))
	}
	if r.counts["delete/ok"] == 0 || len(r.pinned[0]) != 0 {
		t.Fatalf("counts %v, pinned %s", r.counts, snapNames(r.pinned[0]))
	}

	// The twin: every delete refused for dependents.
	deletes = 0
	p := stormRunFor(6, 4, func(name string) (string, string) {
		deletes++
		return "unknown", `layout_refused: layout: a snapshot has dependents: snapshot "` + name + `" has 1`
	})
	stormTurns(p, 1, 10)
	before := deletes
	if took := stormTurns(p, 11, 10); took != 0 || deletes != before || p.counts["snapshot_skipped/refused"] != 1 || len(p.pinned[0]) != 3 {
		t.Fatalf("a volume full of pins: took %d, deletes %d -> %d, skips %d, pinned %s", took, before, deletes, p.counts["snapshot_skipped/refused"], snapNames(p.pinned[0]))
	}
}

// snapAns is one scripted answer to the snapshot command: a body and exit
// code, or a transport error, or output that is not a timed command's.
type snapAns struct {
	body      string
	code      int
	transport bool
	malformed bool
}

// snapHost answers the snapshot command (a timed command) from a script, one
// answer per call (the last repeats), and records every command it ran.
type snapHost struct {
	answers []snapAns
	cmds    []string
}

func (h *snapHost) Run(_ context.Context, cmd string) (string, string, int, error) {
	if !strings.Contains(cmd, "ops chunk snapshot") {
		return "", "", 0, nil
	}
	h.cmds = append(h.cmds, cmd)
	a := h.answers[min(len(h.cmds), len(h.answers))-1]
	switch {
	case a.transport:
		return "", "", 255, fmt.Errorf("ssh: connection reset")
	case a.malformed:
		return "half an answer", "", 0, nil
	}
	inv := int64(1796000000000000000) + int64(len(h.cmds))*1e9
	return fmt.Sprintf("%d\n%s\n\nSTORM_RC=%d\n%d\n", inv, a.body, a.code, inv+5e8), "", 0, nil
}

func (h *snapHost) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return h.Run(ctx, cmd)
}

// Only the product's typed retry authorization (code remote_unavailable,
// retryable true) is asked again, with the same name and request id, within
// the bound. The event carries the resolved outcome, every dispatched attempt
// (-1: timing not known), and the window from the first invoke to the last
// completion (0 when the last attempt's timing is unknown). The wording
// alone, a false or missing flag, or another answer is not retried; a retry
// followed by another answer stops there with no snapshot credited.
func TestStormSnapshotRetriesTheSameOperationWithinItsBound(t *testing.T) {
	old := stormRetryFirst
	stormRetryFirst = time.Millisecond
	t.Cleanup(func() { stormRetryFirst = old })
	const phrase = "Get x: context deadline exceeded; retry the same operation when the remote is reachable"
	retry := snapAns{body: `{"code":"remote_unavailable","message":"` + phrase + `","retryable":true}`, code: 1}
	ok := snapAns{body: `{"name":"st000001"}`}
	base, w := int64(1796000000000000000), int64(5e8)
	for _, c := range []struct {
		name     string
		answers  []snapAns
		result   string
		attempts int // dispatched (0: one attempt, the plain record)
		walls    []int64
		complete int64 // the window's end (the first invoke is base+1e9 whenever it was read)
	}{
		{"retried then ok", []snapAns{retry, retry, ok}, "ok", 3, []int64{w, w, w}, base + 3e9 + w},
		{"still a retry at the bound", []snapAns{retry}, "unknown", 5, []int64{w, w, w, w, w}, base + 5e9 + w},
		{"the wording with retryable false", []snapAns{{body: `{"code":"remote_unavailable","message":"` + phrase + `","retryable":false}`, code: 1}}, "unknown", 0, nil, base + 1e9 + w},
		{"the wording without the flag", []snapAns{{body: `{"code":"remote_unavailable","message":"` + phrase + `"}`, code: 1}}, "unknown", 0, nil, base + 1e9 + w},
		{"another code with the flag", []snapAns{{body: `{"code":"handles_full","message":"x","retryable":true}`, code: 1}}, "unknown", 0, nil, base + 1e9 + w},
		{"a retry then another answer", []snapAns{retry, {body: `{"code":"cut_busy","message":"busy"}`, code: 1}}, "unknown", 2, []int64{w, w}, base + 2e9 + w},
		{"a retry then a transport error", []snapAns{retry, {transport: true}}, "unknown", 2, []int64{w, -1}, 0},
		{"a retry then malformed output", []snapAns{retry, {malformed: true}}, "unknown", 2, []int64{w, -1}, 0},
		{"two answers in one body", []snapAns{{body: retry.body + "\n" + retry.body, code: 1}}, "unknown", 0, nil, base + 1e9 + w},
		{"text before the retry answer", []snapAns{{body: "warning: slow\n" + retry.body, code: 1}}, "unknown", 0, nil, base + 1e9 + w},
		{"a refusal then the retry answer", []snapAns{{body: `{"code":"bad_request","message":"no"}` + "\n" + retry.body, code: 1}}, "unknown", 0, nil, base + 1e9 + w},
		{"a retry then an ambiguous argument answer", []snapAns{retry, {body: `{"code":"bad_request","message":"no"}`, code: 1}}, "unknown", 2, []int64{w, w}, base + 2e9 + w},
		{"ok at once", []snapAns{ok}, "ok", 0, nil, base + 1e9 + w},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := &snapHost{answers: c.answers}
			r := stormRunFor(6, 10, func(string) (string, string) { return "ok", "" })
			r.node = h
			r.s.Volumes[0].Hosts = vsSpecHosts(20000, 1, "v001")
			r.snapshot(context.Background(), 0, 1)
			// One snapshot event; an unresolved one is then deleted by name.
			var snaps []stormEvent
			for _, ev := range r.pending {
				if ev.Kind == "snapshot" {
					snaps = append(snaps, ev)
				}
			}
			if len(snaps) != 1 || r.pending[0].Kind != "snapshot" {
				t.Fatalf("events %+v", r.pending)
			}
			e := snaps[0]
			calls := max(c.attempts, 1)
			if e.Result != c.result || e.Attempts != c.attempts || len(h.cmds) != calls || !reflect.DeepEqual(e.AttemptNs, c.walls) {
				t.Fatalf("event %+v after %d calls; want %s, %d attempts, walls %v", e, len(h.cmds), c.result, c.attempts, c.walls)
			}
			if e.Invoke != base+1e9 || e.Complete != c.complete {
				t.Fatalf("window [%d, %d]; want [%d, %d]", e.Invoke, e.Complete, base+1e9, c.complete)
			}
			for _, cmd := range h.cmds {
				if cmd != h.cmds[0] || !strings.Contains(cmd, "--name st000001 --request-id v001-st000001)") {
					t.Fatalf("a retry was not the same operation: %q vs %q", cmd, h.cmds[0])
				}
			}
			if (c.result == "ok") != (len(r.snaps[0]) == 1) {
				t.Fatalf("kept %v", r.snaps[0])
			}
			if c.name == "a retry then another answer" && !strings.HasPrefix(e.Detail, "cut_busy") {
				t.Fatalf("the later answer was not kept: %q", e.Detail)
			}
		})
	}
}

// fakeOp is one create operation on the fake product: keyed by its volume
// and request id, with its own durable receipt.
type fakeOp struct {
	name     string
	instance string
	sequence int
	state    string // running, succeeded or refused
	publish  int    // the tick a running create publishes at (0: never; it is refused at refuseAt)
	refuseAt int    // the tick a running create is refused at (0: never)
}

// productSnaps is a product's view of one volume (v001, layout id fakeVID):
// its published snapshots, its create operations by volume + request id, the
// names a restore depends on, and its per-volume limit. A running create
// holds its slot until its receipt is terminal, whatever a by-name delete
// answers meanwhile. For a name in lost, the create's first answer is lost:
// the CLI's remote_unavailable quotes the operations URL it was polling,
// unless noHandle (then it quotes nothing).
type productSnaps struct {
	exist       map[string]bool
	ops         map[string]*fakeOp // "volume/request id" -> its operation
	deps        map[string]bool
	lost        map[string]bool
	delay       int               // ticks a lost create stays running before it publishes
	refuseDelay int               // ticks a lost create in refuse stays running before its refusal
	refuse      map[string]bool   // lost creates that end refused instead of publishing
	noHandle    bool              // lost answers quote no operations URL
	badTarget   map[string]bool   // the receipt of these names names another volume id
	badID       map[string]bool   // the receipt of these names names another operation id
	badVerb     map[string]bool   // the receipt of these names names another verb
	stale       map[string]bool   // the lost answer of these names quotes a stale handle (another sequence)
	readFail    map[string]int    // receipt reads of these names that fail before one is answered
	failMode    map[string]string // how they fail: transport, 404, 500, malformed or truncated
	stuck       map[string]bool   // deletes of these names are not answered
	downAll     bool              // no delete is answered
	limit       int
	refused     int // creates refused at the limit
	reposts     int // creates sent again for a request id already admitted
	tick        int
	seq         int
}

const fakeVID = "6ea908d055b9af0c78fd2e43d3d9e985"

// opKey is a create's durable lookup key, as the product reads it: its
// volume, its request id and its verb.
func opKey(name string) string { return "v001/v001-" + name + "/create" }

func (p *productSnaps) held() int {
	n := len(p.exist)
	for _, op := range p.ops {
		if op.state == "running" {
			n++
		}
	}
	return n
}

func (p *productSnaps) advance() {
	p.tick++
	for _, op := range p.ops {
		switch {
		case op.state != "running":
		case op.publish > 0 && p.tick >= op.publish:
			op.state = "succeeded"
			p.exist[op.name] = true
		case op.refuseAt > 0 && p.tick >= op.refuseAt:
			op.state = "refused"
		}
	}
}

func (p *productSnaps) Run(_ context.Context, cmd string) (string, string, int, error) {
	if strings.HasPrefix(cmd, "curl ") && strings.Contains(cmd, "/chunk/operations?") {
		out, err := p.receipt(cmd)
		if err != nil {
			return "", "", 28, err
		}
		return out, "", 0, nil
	}
	if !strings.Contains(cmd, "ops chunk snapshot") {
		return "", "", 0, nil
	}
	p.advance()
	name := cmd[strings.Index(cmd, "--name ")+len("--name "):]
	name = name[:strings.IndexByte(name, ' ')]
	inv := int64(1796000000000000000) + int64(p.tick)*1e9
	timed := func(body string, code int) (string, string, int, error) {
		return fmt.Sprintf("%d\n%s\n\nSTORM_RC=%d\n%d\n", inv, body, code, inv+5e8), "", 0, nil
	}
	if op := p.ops[opKey(name)]; op != nil {
		p.reposts++
		return timed(`{"code":"bad_request","message":"refused before admission"}`, 1)
	}
	if p.held() >= p.limit {
		p.refused++
		return timed(`{"code":"snapshot_limit","message":"at most 10 snapshots per volume"}`, 1)
	}
	p.seq++
	op := &fakeOp{name: name, instance: fmt.Sprintf("inst%d", p.seq), sequence: p.seq, state: "succeeded"}
	p.ops[opKey(name)] = op
	if !p.lost[name] {
		p.exist[name] = true
		return timed(`{"name":"`+name+`"}`, 0)
	}
	op.state = "running"
	if p.refuse[name] {
		op.refuseAt = p.tick + max(p.refuseDelay, 1)
	} else {
		op.publish = p.tick + p.delay
		if p.delay == 0 {
			op.state = "succeeded"
			p.exist[name] = true
		}
	}
	msg := "context deadline exceeded"
	if !p.noHandle {
		seq := op.sequence
		if p.stale[name] {
			seq += 100 // a handle of another incarnation
		}
		msg = fmt.Sprintf(`Get \"http://127.0.0.1:20012/chunk/operations?instance=%s&request_id=v001-%s&sequence=%d&verb=create&volume=v001&volume_id=%s\": context deadline exceeded`,
			op.instance, name, seq, fakeVID)
	}
	return timed(`{"code":"remote_unavailable","message":"`+msg+`"}`, 1)
}

// receipt answers a status read: the operation by its handle (request id,
// instance, sequence, volume id), its body then the HTTP status alone on the
// last line.
func (p *productSnaps) receipt(cmd string) (string, error) {
	p.advance()
	raw := cmd[strings.Index(cmd, "/chunk/operations?")+len("/chunk/operations?"):]
	raw = strings.TrimRight(raw, "'")
	q, _ := url.ParseQuery(raw)
	op := p.ops[q.Get("volume")+"/"+q.Get("request_id")+"/"+q.Get("verb")]
	if op != nil && p.readFail[op.name] > 0 {
		p.readFail[op.name]--
		switch p.failMode[op.name] {
		case "transport":
			return "", fmt.Errorf("ssh: connection reset")
		case "404":
			return `{"code":"operation_not_found","message":"snapshot operation is not retained"}` + "\n404", nil
		case "500":
			return `{"code":"internal","message":"catalog read failed"}` + "\n500", nil
		case "malformed":
			return "<html>bad gateway</html>\n200", nil
		case "truncated":
			return `{"operation_id":"v001-` + op.name + `","tar` + "\n200", nil
		}
	}
	if op == nil || q.Get("instance") != op.instance || q.Get("sequence") != strconv.Itoa(op.sequence) || q.Get("volume_id") != fakeVID {
		return `{"code":"operation_handle_mismatch","message":"operation handle does not match the retained incarnation"}` + "\n404", nil
	}
	id, verb, target, state := q.Get("request_id"), "create", fakeVID, op.state
	// Another operation's receipt: terminal, while this create may still run.
	if p.badTarget[op.name] {
		target, state = "0000000000000000000000000000beef", "refused"
	}
	if p.badID[op.name] {
		id, state = "v001-st999999", "refused"
	}
	if p.badVerb[op.name] {
		verb, state = "delete", "refused"
	}
	return fmt.Sprintf(`{"operation_id":%q,"target":%q,"verb":%q,"state":%q}`, id, target, verb, state) + "\n200", nil
}

func (p *productSnaps) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return p.Run(ctx, cmd)
}

func (p *productSnaps) delete(name string) (string, string) {
	switch {
	case p.downAll || p.stuck[name]:
		return "unknown", "holder not answering (curl exit 28)"
	case !p.exist[name]: // a running create is not yet a published snapshot
		return "unknown", "not_found: snapshot was absent at delete admission"
	case p.deps[name]:
		return "unknown", `layout_refused: layout: a snapshot has dependents: snapshot "` + name + `" has 1`
	}
	delete(p.exist, name)
	return "ok", ""
}

func newProduct() *productSnaps {
	return &productSnaps{exist: map[string]bool{}, ops: map[string]*fakeOp{}, deps: map[string]bool{}, lost: map[string]bool{},
		refuse: map[string]bool{}, badTarget: map[string]bool{}, badID: map[string]bool{}, badVerb: map[string]bool{}, stale: map[string]bool{},
		readFail: map[string]int{}, failMode: map[string]string{}, stuck: map[string]bool{}, limit: 10}
}

// driveProduct runs turns of the driver on volume 0 against p, checking after
// each that the driver never counts fewer snapshots than the product holds
// (published, or created and still running); it returns the turns that took a
// snapshot.
func driveProduct(t *testing.T, r *stormRun, p *productSnaps, turns int) int {
	t.Helper()
	r.node = p
	r.s.Volumes[0].Hosts = vsSpecHosts(20000, 1, "v001")
	took := 0
	for n := 1; n <= turns; n++ {
		if r.turn(context.Background(), 0, n) {
			took++
		}
		if counted := len(r.snaps[0]) + len(r.pinned[0]) + len(r.maybe[0]); counted < p.held() {
			t.Fatalf("after turn %d the driver counts %d (kept %s, pinned %s, unresolved %s) but the product holds %d",
				n, counted, snapNames(r.snaps[0]), snapNames(r.pinned[0]), snapNames(r.maybe[0]), p.held())
		}
	}
	if p.reposts != 0 {
		t.Fatalf("the driver sent %d creates again to settle them; only the receipt settles", p.reposts)
	}
	return took
}

// An unresolved snapshot holds its slot until its create's own receipt
// settles it: read by the operation's handle, its id, verb and target this
// create's. A refused receipt frees it; a succeeded one is then deleted by
// name. Nothing else frees it: a by-name not_found while the create runs, a
// receipt not this create's, or no handle at all. The driver never counts
// fewer snapshots than the product holds, the product never refuses at its
// limit, and no create is sent again to settle it.
func TestStormUnresolvedSnapshotsHoldTheirSlotUntilTheirReceipt(t *testing.T) {
	old := stormRetryEvery
	stormRetryEvery = 0
	t.Cleanup(func() { stormRetryEvery = old })
	newRun := func(p *productSnaps) *stormRun {
		return stormRunFor(6, 10, func(name string) (string, string) { return p.delete(name) })
	}

	t.Run("lost answers of creates that published at once", func(t *testing.T) {
		p := newProduct()
		p.deps = map[string]bool{"st000002": true, "st000003": true}
		p.lost = map[string]bool{"st000009": true, "st000012": true, "st000015": true}
		r := newRun(p)
		if took := driveProduct(t, r, p, 40); took != 40 || p.refused != 0 || len(r.maybe[0]) != 0 {
			t.Fatalf("took %d, refused %d, unresolved %s", took, p.refused, snapNames(r.maybe[0]))
		}
		for name := range p.lost {
			if p.exist[name] {
				t.Fatalf("%s was never deleted", name)
			}
		}
	})
	t.Run("a create running through an absent-name delete, published later", func(t *testing.T) {
		// A re-sent create would be refused before admission here; the
		// driver does not re-send: the reservation stays until the receipt.
		p := newProduct()
		p.deps = map[string]bool{"st000002": true, "st000003": true}
		p.lost = map[string]bool{"st000009": true, "st000012": true}
		p.delay = 6
		r := newRun(p)
		took := driveProduct(t, r, p, 40)
		if p.refused != 0 || p.exist["st000009"] || p.exist["st000012"] || len(r.maybe[0]) != 0 || took != 40 || r.counts["snapshot_settle/ok"] != 2 {
			t.Fatalf("took %d, refused %d, unresolved %s, exist %v, counts %v", took, p.refused, snapNames(r.maybe[0]), p.exist, r.counts)
		}
	})
	t.Run("a refused receipt frees only its own reservation", func(t *testing.T) {
		p := newProduct()
		p.lost = map[string]bool{"st000005": true, "st000006": true}
		p.refuse = map[string]bool{"st000005": true}
		p.delay, p.refuseDelay = 3, 3
		p.stuck = map[string]bool{"st000006": true} // its delete is not answered: it stays counted after its receipt
		r := newRun(p)
		driveProduct(t, r, p, 20)
		if p.refused != 0 || snapNames(r.maybe[0]) != "st000006" || r.counts["snapshot_settle/refused"] != 1 || p.exist["st000005"] {
			t.Fatalf("refused %d, unresolved %s, counts %v", p.refused, snapNames(r.maybe[0]), r.counts)
		}
	})
	t.Run("a receipt that is not this create's", func(t *testing.T) {
		p := newProduct()
		p.lost = map[string]bool{"st000004": true}
		p.badTarget = map[string]bool{"st000004": true}
		r := newRun(p)
		driveProduct(t, r, p, 20)
		if snapNames(r.maybe[0]) != "st000004" || r.counts["snapshot_settle/ok"] != 0 || p.refused != 0 {
			t.Fatalf("unresolved %s, counts %v, refused %d", snapNames(r.maybe[0]), r.counts, p.refused)
		}
	})
	t.Run("no operation handle", func(t *testing.T) {
		p := newProduct()
		p.lost = map[string]bool{"st000004": true, "st000007": true}
		p.noHandle = true
		r := newRun(p)
		driveProduct(t, r, p, 30)
		if snapNames(r.maybe[0]) != "st000004,st000007" || p.refused != 0 {
			t.Fatalf("unresolved %s, refused %d", snapNames(r.maybe[0]), p.refused)
		}
	})
	t.Run("a terminal receipt that is not this create's, while it runs", func(t *testing.T) {
		// The read answers another operation's terminal receipt (another id,
		// verb or target), or the handle is stale (another incarnation): the
		// running original keeps its reservation, never freed nor deleted. The
		// twin before it, whose own receipt is refused, is freed.
		for _, mode := range []string{"id", "verb", "target", "stale"} {
			t.Run(mode, func(t *testing.T) {
				p := newProduct()
				p.lost = map[string]bool{"st000003": true, "st000004": true}
				p.refuse = map[string]bool{"st000003": true}
				p.delay = 1000 // st000004 runs through the whole test
				switch mode {
				case "id":
					p.badID["st000004"] = true
				case "verb":
					p.badVerb["st000004"] = true
				case "target":
					p.badTarget["st000004"] = true
				case "stale":
					p.stale["st000004"] = true
				}
				r := newRun(p)
				driveProduct(t, r, p, 20)
				if snapNames(r.maybe[0]) != "st000004" || r.counts["snapshot_settle/refused"] != 1 || r.counts["snapshot_settle/ok"] != 0 || p.refused != 0 {
					t.Fatalf("unresolved %s, counts %v, refused %d", snapNames(r.maybe[0]), r.counts, p.refused)
				}
			})
		}
	})
	t.Run("receipt reads that fail while the create runs, then answer", func(t *testing.T) {
		// Each failure keeps the reservation; the later matching receipt
		// (succeeded) settles it, and the snapshot is then deleted.
		for _, mode := range []string{"transport", "404", "500", "malformed", "truncated"} {
			t.Run(mode, func(t *testing.T) {
				p := newProduct()
				p.lost = map[string]bool{"st000004": true}
				p.delay = 8
				p.readFail["st000004"], p.failMode["st000004"] = 3, mode
				r := newRun(p)
				driveProduct(t, r, p, 30)
				if len(r.maybe[0]) != 0 || r.counts["snapshot_settle/ok"] != 1 || p.exist["st000004"] || p.readFail["st000004"] != 0 || p.refused != 0 {
					t.Fatalf("unresolved %s, counts %v, failures left %d, refused %d", snapNames(r.maybe[0]), r.counts, p.readFail["st000004"], p.refused)
				}
			})
		}
	})
	t.Run("unresolved snapshots whose deletes are stuck", func(t *testing.T) {
		p := newProduct()
		p.deps = map[string]bool{"st000002": true, "st000003": true}
		p.lost = map[string]bool{"st000009": true, "st000012": true}
		p.stuck = map[string]bool{"st000009": true, "st000012": true}
		r := newRun(p)
		if took := driveProduct(t, r, p, 40); took != 40 || p.refused != 0 || snapNames(r.maybe[0]) != "st000009,st000012" {
			t.Fatalf("took %d, refused %d, unresolved %s", took, p.refused, snapNames(r.maybe[0]))
		}
	})
	t.Run("no delete answered at all", func(t *testing.T) {
		p := newProduct()
		p.downAll = true
		p.lost = map[string]bool{"st000004": true}
		r := newRun(p)
		driveProduct(t, r, p, 20)
		if p.refused != 0 || p.held() != 10 || r.counts["snapshot_skipped/refused"] != 1 {
			t.Fatalf("refused %d, holds %d, counts %v", p.refused, p.held(), r.counts)
		}
	})
	t.Run("an unresolved snapshot a restore depends on", func(t *testing.T) {
		// A restore reads only kept snapshots, so an unresolved one cannot gain
		// a dependent in the storm; if one does, its delete pins it and it stays counted.
		p := newProduct()
		p.lost = map[string]bool{"st000005": true}
		p.deps = map[string]bool{"st000005": true}
		r := newRun(p)
		driveProduct(t, r, p, 30)
		if p.refused != 0 || snapNames(r.pinned[0]) != "st000005" || len(r.maybe[0]) != 0 {
			t.Fatalf("refused %d, pinned %s, unresolved %s", p.refused, snapNames(r.pinned[0]), snapNames(r.maybe[0]))
		}
	})
	t.Run("a settled snapshot already gone", func(t *testing.T) {
		// Its receipt said it published, and the snapshot has since gone: the
		// delete's not_found, after a succeeded receipt, frees the slot.
		p := newProduct()
		r := newRun(p)
		r.maybe[0] = []stormSnap{{Name: "st000098", Settled: true}}
		r.retain(context.Background(), 0)
		if len(r.maybe[0]) != 0 || r.counts["delete/ok"] != 1 || !strings.HasPrefix(r.pending[0].Detail, "absent: not_found") {
			t.Fatalf("unresolved %s, counts %v, events %+v", snapNames(r.maybe[0]), r.counts, r.pending)
		}
	})
}

// The handle is taken only from an operations URL that names this create
// (its request id, verb create, its volume) with an instance, a sequence and
// a volume id.
func TestStormOperationHandleIsThisCreates(t *testing.T) {
	u := `remote_unavailable: Get "http://127.0.0.1:20092/chunk/operations?instance=I&request_id=v009-st000042&sequence=5&verb=create&volume=v009&volume_id=VID": context deadline exceeded`
	if h := stormOperationHandle(u, "v009", "v009-st000042"); h == "" {
		t.Fatal("this create's handle was not taken")
	}
	for name, d := range map[string]string{
		"another request id": strings.Replace(u, "st000042", "st000043", 1),
		"another verb":       strings.Replace(u, "verb=create", "verb=delete", 1),
		"another volume":     strings.Replace(u, "volume=v009&", "volume=v010&", 1),
		"no instance":        strings.Replace(u, "instance=I&", "", 1),
		"no sequence":        strings.Replace(u, "sequence=5&", "", 1),
		"no volume id":       strings.Replace(u, "&volume_id=VID", "", 1),
		"no URL":             "no_progress: no change for 60s",
	} {
		if h := stormOperationHandle(d, "v009", "v009-st000042"); h != "" {
			t.Fatalf("%s: took %q", name, h)
		}
	}
}

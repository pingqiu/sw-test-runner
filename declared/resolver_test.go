package declared

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// A resolver that is not NVMe: the executor runs whatever the product
// declares. It lists "dev <name>" lines of a loop-device table.
const loopResolver = `{"loop": {"cite": "x.go:1",
 "scan": {"command": ["looptab", "{{subsystem}}"], "end": "done", "lines": {"dev": "^dev (loop[0-9]+)$", "note": "^note .*$"},
   "absent": {"dev": 0}, "one": {"dev": 1}, "device_line": "dev", "device": "/dev/{{dev.1}}",
   "unreadable": "looptab exit {{exit}}: {{stderr_first_line}}", "bad_line": "looptab printed {{line}}",
   "incomplete": "{{subsystem}}: {{count.dev}} devices", "no_device": "no device of {{subsystem}}",
   "no_device_by_deadline": "no device of {{subsystem}} by the deadline", "every_ms": 10},
 "connect": {"command": ["loopattach", "{{subsystem}}", "{{host}}", "{{port}}{{options}}"],
   "require": [{"value": "{{port}}", "pattern": "^[0-9]+$", "failure": "bad port {{port}}"}], "failure": "attach: {{stderr_first_line}}"},
 "disconnect": {"command": ["loopdetach", "{{subsystem}}"], "count_pattern": "^removed ([0-9]+)$", "failure": "detach exit {{exit}}",
   "confirm_within_seconds": 1, "confirm_every_ms": 10, "not_confirmed": "unconfirmed: {{why}}",
   "remains": "{{subsystem}} remains", "remains_by_deadline": "{{subsystem}} remains at the deadline"},
 "readback": {"command": ["looprb", "{{subsystem}}", "{{files}}"], "unit_line": "^unit (\\S+)$", "value_line": "^val (\\S+) (\\S+)$",
   "not_shown": "none", "text_values": {"never": -1}, "unreadable": "looprb exit {{exit}}", "not_one": "{{count}} units of {{subsystem}}",
   "unit_key": "unit", "mismatch": "loop: {{mismatches}}", "mismatch_item": "{{option}} is {{shown|q}}, not {{declared}}"}}}`

func loopExecutor(t *testing.T) *Executor {
	t.Helper()
	f, err := Parse([]byte(head0 + `"device_resolvers": ` + loopResolver + `, "actions": []}`))
	if err != nil {
		t.Fatal(err)
	}
	return &Executor{File: f}
}

// head0 is the test header without its resolvers.
var head0 = head[:strings.Index(head, `"device_resolvers"`)]

func TestResolverIsTheProducts(t *testing.T) {
	x := loopExecutor(t)
	ctx := context.Background()
	for name, c := range map[string]struct {
		a           answer
		state, want string
	}{
		"one":                 {answer{out: "note x\ndev loop3\ndone\n"}, DeviceOne, "/dev/loop3"},
		"none":                {answer{out: "done\n"}, DeviceAbsent, ""},
		"two":                 {answer{out: "dev loop3\ndev loop4\ndone\n"}, DeviceIncomplete, "s1: 2 devices"},
		"not complete":        {answer{out: "dev loop3\n"}, DeviceUnreadable, "looptab exit 0: "},
		"a line of no kind":   {answer{out: "dev /x\ndone\n"}, DeviceUnreadable, "looptab printed dev /x"},
		"the command failing": {answer{errOut: "denied", code: 2}, DeviceUnreadable, "looptab exit 2: denied"},
	} {
		n := &ruleNode{}
		n.on("looptab", c.a)
		state, dev, why := x.DeviceScan(ctx, n, "loop", "s1")
		got := dev
		if state != DeviceOne {
			got = why
		}
		if state != c.state || got != c.want || n.calls[0] != "looptab s1" {
			t.Errorf("%s: %s %q %q, calls %q", name, state, dev, why, n.calls)
		}
	}
	// The lookup waits within its bound, then names the absent subsystem.
	n := (&ruleNode{}).on("looptab", answer{out: "done\n"}, answer{out: "done\n"}, answer{out: "dev loop9\ndone\n"})
	if dev, why := x.DeviceOf(ctx, n, "loop", "s1", time.Second); dev != "/dev/loop9" || why != "" {
		t.Errorf("lookup: %q %q", dev, why)
	}
	if _, why := x.DeviceOf(ctx, (&ruleNode{}).on("looptab", answer{out: "done\n"}), "loop", "s1", 0); why != "no device of s1" {
		t.Errorf("absent: %q", why)
	}
	// Red controls: a required value that does not match runs nothing; an
	// unknown resolver is an error, never a device.
	n = (&ruleNode{}).on("loopattach", answer{})
	if why := x.DeviceConnect(ctx, n, "loop", "10.0.0.1:x", "s1", ""); why != "bad port x" || len(n.calls) != 0 {
		t.Errorf("connect require: %q %q", why, n.calls)
	}
	n = (&ruleNode{}).on("loopattach", answer{})
	if why := x.DeviceConnect(ctx, n, "loop", "10.0.0.1:7", "s1", ",o=1"); why != "" || n.calls[0] != "loopattach s1 10.0.0.1 7,o=1" {
		t.Errorf("connect: %q %q", why, n.calls)
	}
	if state, _, why := x.DeviceScan(ctx, &ruleNode{}, "nvme", "s1"); state != DeviceUnreadable || why == "" {
		t.Errorf("an undeclared resolver: %s %q", state, why)
	}
	// A disconnect is certified only by a scan that finds none.
	n = (&ruleNode{}).on("loopdetach", answer{out: "removed 2\n"}).on("looptab", answer{out: "dev loop3\ndone\n"}, answer{out: "done\n"})
	if c, why := x.DeviceDisconnect(ctx, n, "loop", "s1"); c != 2 || why != "" {
		t.Errorf("disconnect: %d %q", c, why)
	}
	n = (&ruleNode{}).on("loopdetach", answer{out: "removed 1\n"}).on("looptab", answer{code: 1})
	if _, why := x.DeviceDisconnect(ctx, n, "loop", "s1"); why != "unconfirmed: looptab exit 1: " {
		t.Errorf("unconfirmed: %q", why)
	}
	n = (&ruleNode{}).on("loopdetach", answer{out: "removed 1\n"}).on("looptab", answer{out: "dev loop3\ndone\n"})
	if _, why := x.DeviceDisconnect(ctx, n, "loop", "s1"); why != "s1 remains" {
		t.Errorf("remains: %q", why)
	}
}

// Parse refuses a resolver that misses a part, and a step naming a
// resolver that is not declared.
func TestResolverParseRefusals(t *testing.T) {
	for name, c := range map[string][2]string{
		"no device line kind":    {`"device_line": "dev"`, `"device_line": "disk"`},
		"a count of no kind":     {`"absent": {"dev": 0}`, `"absent": {"disk": 0}`},
		"a bad require pattern":  {`"pattern": "^[0-9]+$"`, `"pattern": "^[0-9+$"`},
		"no confirm bound":       {`"confirm_within_seconds": 1`, `"confirm_within_seconds": 0`},
		"a two-group count":      {`"^removed ([0-9]+)$"`, `"^(removed) ([0-9]+)$"`},
		"a one-group value line": {`"^val (\\S+) (\\S+)$"`, `"^val (\\S+)$"`},
	} {
		bad := strings.Replace(loopResolver, c[0], c[1], 1)
		if bad == loopResolver {
			t.Fatalf("%s: the seed did not apply", name)
		}
		if _, err := Parse([]byte(head0 + `"device_resolvers": ` + bad + `, "actions": []}`)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Parse([]byte(strings.Replace(deviceDesc, `"resolver": "nvme_namespace"`, `"resolver": "nvme_tcp"`, 1))); err == nil {
		t.Error("a device naming an undeclared resolver was accepted")
	}
}

// readbackDesc is the process description with a read-back after p_start,
// through the device resolver res.
func readbackDesc(res string) string {
	acts := processDesc[len(head):]
	acts = strings.Replace(acts, `"on_ready_set": {"svc.epoch": "{{ready.epoch}}"},`, `"on_ready_set": {"svc.epoch": "{{ready.epoch}}"},
     "after": [{"name": "rb", "kind": "device_readback", "resolver": "loop", "subsystem": "s1", "expect": ",o=1,p=-1",
       "files": {"o": "o_file", "p": "p_file"}, "into": "eff", "cite": "x.go:7"}],`, 1)
	return head0 + `"device_resolvers": ` + res + `,` + acts
}

// A read-back runs through the product's resolver, whatever it reads: here
// a resolver that is not NVMe. Red controls: a value the unit does not hold,
// a value it does not show, a failing command, and a resolver
// that declares no read-back (refused at load).
func TestReadbackIsTheResolvers(t *testing.T) {
	var last *tr.History
	var lastVolume string
	start := func(rb answer) (string, map[string]any, *ruleNode) {
		n := (&ruleNode{}).on("ss -Hltnp", answer{}, answer{out: held}).on("setsid sh -c", answer{out: "5555\n"}).
			on("/proc/5555", answer{out: "start 77\n"}).on("curl ", answer{out: `{"Name":"s1","Epoch":3}`}).on("looprb", rb)
		sub := &subject{f: map[string]string{"addr": "127.0.0.1:9001", "epoch": "2"}}
		x, actx, p := deviceSetupDesc(t, readbackDesc(loopResolver), n, nil)
		x.Subject = func(_ *tr.ActionContext, name string) (Subject, error) { sub.f["name"] = name; return sub, nil }
		out, err := x.Handler("p_start")(context.Background(), actx, tr.Action{Params: map[string]string{"svc": "s1"}})
		if err != nil {
			t.Fatal(err)
		}
		rs := readRecords(t, p)
		last, lastVolume = actx.History, rs[len(rs)-1].Volume
		return out["value"], rs[len(rs)-1].Result, n
	}
	v, res, n := start(answer{out: "unit u7\nval o_file 1\nval p_file never\nend\n"})
	if v != tr.OutcomeOK || !strings.Contains(strings.Join(n.calls, "\n"), "looprb s1 'o_file p_file'") {
		t.Fatalf("green: %v %v, calls %q", v, res, n.calls)
	}
	// The effective values are kept for the volume, as integers (a value
	// text the resolver maps, as its integer), for the bounds derived from
	// them (EffectiveConnect).
	if got, ok := EffectiveConnect(last, lastVolume); !ok || len(got) != 2 || got["o"] != 1 || got["p"] != -1 {
		t.Fatalf("green: effective values kept for %q: %v %v", lastVolume, got, ok)
	}
	if _, ok := EffectiveConnect(last, lastVolume+"-other"); ok {
		t.Fatal("another volume has effective values it never read")
	}
	if eff, _ := res["eff"].(map[string]any); eff == nil || eff["unit"] != "u7" {
		t.Fatalf("green: the read is not recorded: %v", res)
	}
	for name, c := range map[string]struct {
		a    answer
		want string
	}{
		"another value":     {answer{out: "unit u7\nval o_file 2\nval p_file never\n"}, `loop: o is "2", not 1`},
		"a value not shown": {answer{out: "unit u7\nval o_file 1\nval p_file none\n"}, `loop: p is "", not -1`},
		"the command fails": {answer{code: 4}, "looprb exit 4"},
	} {
		v, res, _ := start(c.a)
		if d, _ := res["detail"].(string); v != tr.OutcomeUnknown || !strings.Contains(d, c.want) {
			t.Errorf("red control %s: %s %v", name, v, res)
		}
	}
	// Two units whose values match: the step stands, the read says why it
	// is not one unit (as the read-back has always done).
	if v, res, _ := start(answer{out: "unit u7\nunit u8\nval o_file 1\nval p_file never\n"}); v != tr.OutcomeOK || res["eff"].(map[string]any)["error"] != "2 units of s1" {
		t.Errorf("two units: %s %v", v, res)
	}
	noReadback := loopResolver[:strings.Index(loopResolver, `,
 "readback"`)] + "}}"
	if _, err := Parse([]byte(readbackDesc(noReadback))); err == nil || !strings.Contains(err.Error(), "declares no readback") {
		t.Errorf("a read-back through a resolver with none: %v", err)
	}
}

// A lookup's trace is every scan's state in order: the evidence of what a
// read waited for (a namespace absent or incomplete while a controller
// resets, or one at once), summarized run-length for the record.
func TestDeviceOfTraceRecordsEveryScanState(t *testing.T) {
	x := loopExecutor(t)
	ctx, cancel := testkit.Deadline(t, context.Background(), 10*time.Second)
	defer cancel()
	n := (&ruleNode{}).on("looptab", answer{out: "done\n"}, answer{out: "done\n"}, answer{out: "dev loop3\ndev loop4\ndone\n"}, answer{out: "dev loop9\ndone\n"})
	dev, why, scans := x.DeviceOfTrace(ctx, n, "loop", "s1", time.Second)
	if dev != "/dev/loop9" || why != "" {
		t.Fatalf("lookup: %q %q", dev, why)
	}
	var states []string
	for _, sc := range scans {
		states = append(states, sc.State)
		if sc.Ns < 0 {
			t.Fatalf("scan duration %d", sc.Ns)
		}
	}
	if got := strings.Join(states, ","); got != "absent,absent,incomplete,one" {
		t.Fatalf("scans %q; want absent,absent,incomplete,one", got)
	}
	if got := ScanSummary(scans); got != "absent*2,incomplete,one" {
		t.Fatalf("summary %q; want absent*2,incomplete,one", got)
	}
	if SlowestScan(scans) < scans[0].Ns {
		t.Fatalf("slowest scan %d below a scan of %d", SlowestScan(scans), scans[0].Ns)
	}
	// Absent past the bound: the trace still names every scan it made, all
	// absent (one, or a few within the clock's granularity at a zero bound).
	_, why, scans = x.DeviceOfTrace(ctx, (&ruleNode{}).on("looptab", answer{out: "done\n"}), "loop", "s1", 0)
	if sum := ScanSummary(scans); why != "no device of s1" || !(sum == "absent" || strings.HasPrefix(sum, "absent*")) {
		t.Fatalf("absent: %q %q", why, sum)
	}
}

// A present device found by a slow scan is a slow lookup, told apart from an
// absent one by the scan's own duration.
func TestDeviceOfTraceTellsASlowScanFromAnAbsentDevice(t *testing.T) {
	x := loopExecutor(t)
	ctx, cancel := testkit.Deadline(t, context.Background(), 10*time.Second)
	defer cancel()
	n := &slowNode{t: t, delay: 150 * time.Millisecond, out: "dev loop9\ndone\n"}
	dev, _, scans := x.DeviceOfTrace(ctx, n, "loop", "s1", time.Second)
	if dev != "/dev/loop9" || ScanSummary(scans) != "one" || SlowestScan(scans) < int64(100*time.Millisecond) {
		t.Fatalf("a slow scan of a present device: %q %q slowest %d ns", dev, ScanSummary(scans), SlowestScan(scans))
	}
}

// slowNode answers every command with out after delay, or the caller's
// context error when that ends first: its wait is a testkit deadline under
// the caller's context, so it never outlives the call.
type slowNode struct {
	t     *testing.T
	delay time.Duration
	out   string
}

func (n *slowNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	wait, stop := testkit.Deadline(n.t, ctx, n.delay)
	defer stop()
	select {
	case <-wait.Done():
	}
	if err := ctx.Err(); err != nil {
		return "", "", -1, err
	}
	return n.out, "", 0, nil
}

func (n *slowNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

// A scan that stalls past the caller's deadline: the deadline reaches the
// scan (through the node's context), the lookup returns at it, not at the
// stall, its trace names the unreadable scan, and the scan's worker (the
// goroutine declared.Call runs it on) is joined.
func TestDeviceOfTraceReturnsAtTheCallersDeadlineOnAStalledScan(t *testing.T) {
	n := newStallNode(t, false)
	dev, why, scans, took := stalledLookup(t, n)
	if took > 5*time.Second {
		t.Fatalf("the lookup held %s past a 200 ms deadline", took)
	}
	if dev != "" || why == "" || ScanSummary(scans) != DeviceUnreadable {
		t.Fatalf("a stalled scan: %q %q %q", dev, why, ScanSummary(scans))
	}
	n.mustHaveEntered(t)
	if !n.joined(t, 2*time.Second) {
		t.Fatal("the stalled scan's worker did not end at the caller's deadline")
	}
}

// The negative control: a fake that ignores cancellation still lets the
// caller return (Call races its context), but its worker is not joined, and
// the control above would see that. The fixture's owned-worker settlement
// releases and joins it, so it leaves no worker behind.
func TestDeviceOfTraceStallControlSeesAWorkerThatIgnoresCancellation(t *testing.T) {
	n := newStallNode(t, true)
	if _, why, _, _ := stalledLookup(t, n); why == "" {
		t.Fatal("a lookup over a stalled scan named no reason")
	}
	n.mustHaveEntered(t)
	if n.joined(t, 500*time.Millisecond) {
		t.Fatal("a worker that ignores cancellation reads as joined: the control cannot see a leaked worker")
	}
}

// stallNode is a Runner whose scan stalls: it witnesses its worker entering
// and ending. Honoring cancellation, the worker ends at the caller's
// context; ignoring it, only at release. The worker is owned by a testkit
// fixture before any launch (release, then a bounded join), so it settles
// before the test's teardown on every path; a failed join keeps the fixture.
type stallNode struct {
	ignoreCancel   bool
	entered, done  chan struct{}
	released       context.Context
	release        context.CancelFunc
	enterOnce      sync.Once
	launchedFlagMu sync.Mutex
	launched       bool
}

func newStallNode(t *testing.T, ignoreCancel bool) *stallNode {
	f := testkit.NewFixture(t)
	released, release := context.WithCancel(context.Background())
	n := &stallNode{ignoreCancel: ignoreCancel, entered: make(chan struct{}), done: make(chan struct{}), released: released, release: release}
	// A worker that never launched has nothing to join: release closes done
	// for it, so the settlement is immediate.
	f.OwnWorker(func() {
		n.release()
		n.launchedFlagMu.Lock()
		if !n.launched {
			n.launched = true
			close(n.done)
		}
		n.launchedFlagMu.Unlock()
	}, n.done, 5*time.Second)
	return n
}

func (n *stallNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	n.launchedFlagMu.Lock()
	if n.launched {
		n.launchedFlagMu.Unlock()
		return "", "released", -1, nil
	}
	n.launched = true
	n.launchedFlagMu.Unlock()
	n.enterOnce.Do(func() { close(n.entered) })
	defer close(n.done)
	wait := ctx
	if n.ignoreCancel {
		wait = n.released
	}
	select {
	case <-wait.Done():
	}
	if n.ignoreCancel {
		return "", "released", -1, nil
	}
	return "", "", -1, ctx.Err()
}

func (n *stallNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

// mustHaveEntered requires the stall fake's scan to have started.
func (n *stallNode) mustHaveEntered(t *testing.T) {
	t.Helper()
	ctx, cancel := testkit.Deadline(t, context.Background(), 2*time.Second)
	defer cancel()
	select {
	case <-n.entered:
	case <-ctx.Done():
		t.Fatal("the stall fake's scan never started")
	}
}

// joined reports whether the stall fake's worker ended within the budget.
func (n *stallNode) joined(t *testing.T, within time.Duration) bool {
	ctx, cancel := testkit.Deadline(t, context.Background(), within)
	defer cancel()
	select {
	case <-n.done:
		return true
	case <-ctx.Done():
		return false
	}
}

// stalledLookup runs one lookup over n under a 200 ms caller deadline.
func stalledLookup(t *testing.T, n *stallNode) (string, string, []ScanStep, time.Duration) {
	t.Helper()
	x := loopExecutor(t)
	ctx, cancel := testkit.Deadline(t, context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	dev, why, scans := x.DeviceOfTrace(ctx, n, "loop", "s1", 30*time.Second)
	return dev, why, scans, time.Since(start)
}

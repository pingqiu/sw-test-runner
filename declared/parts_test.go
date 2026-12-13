package declared

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// slowOn delays every command holding match by d before its inner node
// answers it: a part of a device operation that takes measurable time.
type slowOn struct {
	match string
	d     time.Duration
	inner Runner
}

func (s slowOn) Run(ctx context.Context, cmd string) (string, string, int, error) {
	if strings.Contains(cmd, s.match) {
		time.Sleep(s.d)
	}
	return s.inner.Run(ctx, cmd)
}

func (s slowOn) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	if strings.Contains(cmd, s.match) {
		time.Sleep(s.d)
	}
	return s.inner.RunRoot(ctx, cmd)
}

// oldNode answers the detached protocol as a node did before the waiter
// timed the command: a poll's done answer without its run-time line.
type oldNode struct{ inner Runner }

func (o oldNode) trim(out string) string {
	lines := strings.SplitAfter(out, "\n")
	if len(lines) > 4 && strings.TrimSpace(lines[0]) == "done" {
		return strings.Join(lines[:4], "")
	}
	return out
}

func (o oldNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	out, e, c, err := o.inner.Run(ctx, cmd)
	if strings.HasPrefix(cmd, ": runner-io poll ") {
		out = o.trim(out)
	}
	return out, e, c, err
}

func (o oldNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	out, e, c, err := o.inner.RunRoot(ctx, cmd)
	if strings.HasPrefix(cmd, ": runner-io poll ") {
		out = o.trim(out)
	}
	return out, e, c, err
}

const partsAfterOK = `"failure": "dd exit {{exit}}: {{stderr_first_line}}",
     "after_ok": {"command": ["curl", "status/durable"], "pick": "durable_head_lsn", "volume": "{{volume.name}}", "result": "lsn_after", "before": "lsn_before", "runner_deadline_seconds": 5, "cite": "x.go:13"},
     "parts": {"resolve": "resolve_ns", "before": "status_before_ns", "io": "write_ns", "io_wait": "write_wait_ns", "after": "status_after_ns"}}},`

// partsDesc is the device description whose write times its parts: the
// device lookup, the status read before, the I/O (on the node, and the
// runner's wait for it) and the status read after.
func partsDesc(t *testing.T, parts string) string {
	t.Helper()
	old := `"failure": "dd exit {{exit}}: {{stderr_first_line}}"}},`
	repl := partsAfterOK
	if parts != "" {
		repl = strings.Replace(repl, `"parts": {"resolve": "resolve_ns", "before": "status_before_ns", "io": "write_ns", "io_wait": "write_wait_ns", "after": "status_after_ns"}`, parts, 1)
	}
	desc := strings.Replace(deviceDesc, old, repl, 1)
	if desc == deviceDesc {
		t.Fatal("the description was not rewritten")
	}
	return desc
}

func durable(lsn int) answer {
	return answer{out: `{"ReplicaID":"r1","Volumes":[{"VolumeID":"v1",` + storeA + `,"FrontierKnown":true,"HeadLSN":` + strconv.Itoa(lsn) + `}]}`}
}

func partsNode(dd answer) *ruleNode {
	return (&ruleNode{}).on("gen 'v1|0|'", answer{out: RepeatSHA("v1|0|", 64) + "\n"}).
		on("subsysnqn", answer{out: oneNS}).on("dd ", dd).on("status/durable", durable(4700), durable(4711))
}

// completeOf and invokeOf are a one-operation history's two records.
func completeOf(t *testing.T, rs []tr.HistoryRecord) tr.HistoryRecord {
	t.Helper()
	for _, r := range rs {
		if r.Kind == tr.HistoryComplete {
			return r
		}
	}
	t.Fatalf("no complete: %+v", rs)
	return tr.HistoryRecord{}
}

func invokeOf(t *testing.T, rs []tr.HistoryRecord) tr.HistoryRecord {
	t.Helper()
	for _, r := range rs {
		if r.Kind == tr.HistoryInvoke {
			return r
		}
	}
	t.Fatalf("no invoke: %+v", rs)
	return tr.HistoryRecord{}
}

func nsOf(t *testing.T, res map[string]any, k string) time.Duration {
	t.Helper()
	v, ok := res[k].(float64)
	if !ok || v < 0 || v != float64(int64(v)) {
		t.Fatalf("%s is not a count of ns: %#v (%v)", k, res[k], res)
	}
	return time.Duration(int64(v))
}

// An ok write records each part's time as its own typed field, measured by
// the runner around the part (the I/O: by the node's waiter around the
// command, and by the runner from the launch to the poll that saw it end);
// the outcome and every other field are as before.
func TestDeviceIOPartsTimed(t *testing.T) {
	slow := slowOn{"subsysnqn", 20 * time.Millisecond, slowOn{"status/durable", 30 * time.Millisecond, slowOn{"dd ", 60 * time.Millisecond, partsNode(answer{})}}}
	x, actx, p := deviceSetupDesc(t, partsDesc(t, ""), &SimHost{Inner: slow}, &subject{f: map[string]string{"nqn": "nqn.x:v1"}})
	out, err := x.Handler("p_write")(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "blocks": "0"}})
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	_ = actx.History.Close()
	rs := readRecords(t, p)
	done := completeOf(t, rs)
	if done.Kind != tr.HistoryComplete || done.Outcome != tr.OutcomeOK || done.Result["lsn_before"] != float64(4700) || done.Result["lsn_after"] != float64(4711) {
		t.Fatalf("the write: %+v", done)
	}
	res := done.Result
	resolve, before, write, wait, after := nsOf(t, res, "resolve_ns"), nsOf(t, res, "status_before_ns"), nsOf(t, res, "write_ns"), nsOf(t, res, "write_wait_ns"), nsOf(t, res, "status_after_ns")
	if resolve < 20*time.Millisecond || before < 30*time.Millisecond || after < 30*time.Millisecond || write < 60*time.Millisecond {
		t.Fatalf("a part shorter than its work: resolve %v before %v write %v after %v", resolve, before, write, after)
	}
	// The sim host derives the node's run time from its own monotonic clock,
	// so here it lies inside the runner's wait; on a real node write_ns is
	// the node's wall clock and this containment is not guaranteed. This
	// check and the lower bounds above would also pass with the wait recorded
	// as write_ns: TestDeviceIOPartsWriteIsTheNodesRunNotTheWait tells the
	// two apart. The parts lie inside the operation.
	if wait < write {
		t.Fatalf("write_wait_ns %v < write_ns %v", wait, write)
	}
	// The wait's own parts (io_wait split): the launch call, the polls and
	// the slowest poll call (runner clock), and on the node's one clock the
	// waiter's start after the launch and the poll that saw rc after the
	// waiter's end. Each lies inside the wait.
	launch, slowest := nsOf(t, res, "write_wait_launch_ns"), nsOf(t, res, "write_wait_slowest_poll_ns")
	startDelay, seenDelay := nsOf(t, res, "write_wait_start_delay_ns"), nsOf(t, res, "write_wait_seen_delay_ns")
	if polls, ok := res["write_wait_polls"].(float64); !ok || polls < 1 {
		t.Fatalf("write_wait_polls %#v", res["write_wait_polls"])
	}
	if launch+slowest > wait || startDelay > wait || seenDelay > wait {
		t.Fatalf("a part of the wait exceeds it: launch %v slowest poll %v start delay %v seen delay %v, wait %v", launch, slowest, startDelay, seenDelay, wait)
	}
	if span := time.Duration(done.MonoNs - invokeOf(t, rs).MonoNs); resolve+before+wait+after > span {
		t.Fatalf("the parts %v exceed the operation %v", resolve+before+wait+after, span)
	}
	if _, has := res["write_ns_unread"]; has {
		t.Fatalf("an unread write time beside one read: %v", res)
	}
}

// heldNode stands in for a node whose waiter reports a FIXED run time for
// each detached command while the runner's polls see it end only after
// hold: every done poll answer before hold (since the command's first poll)
// reads "running", and the done answer's run-time line is rewritten to a
// run of exactly ns. So the node's run time (ns) and the runner's wait
// (>= hold) differ by construction: a write_ns that is the wait, or that
// holds any of the polling, cannot equal ns.
type heldNode struct {
	inner Runner
	ns    int64
	hold  time.Duration
	mu    sync.Mutex
	first map[string]time.Time
}

func (h *heldNode) answer(cmd, out string) string {
	if !strings.HasPrefix(cmd, ": runner-io poll ") {
		return out
	}
	dir := strings.Fields(strings.SplitN(cmd, ";", 2)[0])[3]
	h.mu.Lock()
	if h.first == nil {
		h.first = map[string]time.Time{}
	}
	if _, ok := h.first[dir]; !ok {
		h.first[dir] = time.Now()
	}
	held := time.Since(h.first[dir]) < h.hold
	h.mu.Unlock()
	lines := strings.SplitAfter(out, "\n")
	if len(lines) < 5 || strings.TrimSpace(lines[0]) != "done" {
		return out
	}
	if held {
		return "running\n"
	}
	const t0 = int64(1_700_000_000_000_000_000)
	lines[4] = strconv.FormatInt(t0, 10) + " " + strconv.FormatInt(t0+h.ns, 10) + "\n"
	return strings.Join(lines, "")
}

func (h *heldNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	out, e, c, err := h.inner.Run(ctx, cmd)
	return h.answer(cmd, out), e, c, err
}

func (h *heldNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	out, e, c, err := h.inner.RunRoot(ctx, cmd)
	return h.answer(cmd, out), e, c, err
}

// write_ns is the node's run time of the I/O, never the runner's wait for
// it: with the node reporting a run of exactly 3 ms and the polls seeing it
// end only after 250 ms, the history records write_ns 3000000 exactly and
// write_wait_ns at least 250 ms. (The containment and lower-bound checks of
// TestDeviceIOPartsTimed hold for the wait too, so they cannot tell the two
// apart; this witness does.)
func TestDeviceIOPartsWriteIsTheNodesRunNotTheWait(t *testing.T) {
	node := &heldNode{inner: &SimHost{Inner: partsNode(answer{})}, ns: 3_000_000, hold: 250 * time.Millisecond}
	x, actx, p := deviceSetupDesc(t, partsDesc(t, ""), node, &subject{f: map[string]string{"nqn": "nqn.x:v1"}})
	if _, err := x.Handler("p_write")(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "blocks": "0"}}); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	done := completeOf(t, readRecords(t, p))
	if done.Outcome != tr.OutcomeOK {
		t.Fatalf("the write: %+v", done)
	}
	if w := nsOf(t, done.Result, "write_ns"); w != 3*time.Millisecond {
		t.Fatalf("write_ns %v, the node reported a run of 3ms (write_wait_ns %v)", w, done.Result["write_wait_ns"])
	}
	if wait := nsOf(t, done.Result, "write_wait_ns"); wait < 250*time.Millisecond {
		t.Fatalf("write_wait_ns %v below the held polls' 250ms", wait)
	}
	// The held polls are counted (one every 10 ms poll for 250 ms), and the
	// node clock this witness rewrites to 2023 says nothing: no delay is
	// computed from it, the reason is recorded instead.
	if polls, ok := done.Result["write_wait_polls"].(float64); !ok || polls < 5 {
		t.Fatalf("write_wait_polls %#v for 250ms of held polls", done.Result["write_wait_polls"])
	}
	if _, ok := done.Result["write_wait_start_delay_ns"]; ok || done.Result["write_wait_clock_unread"] == nil {
		t.Fatalf("a delay from a rewritten node clock: %v", done.Result)
	}
}

// The outcome rules are unchanged: a failed I/O is unknown with its detail
// alone, no part recorded; an unanswered one keeps its unanswered result.
func TestDeviceIOPartsOnlyOnOK(t *testing.T) {
	x, actx, p := deviceSetupDesc(t, partsDesc(t, ""), &SimHost{Inner: partsNode(answer{errOut: "dd: error writing\n", code: 1})}, &subject{f: map[string]string{"nqn": "nqn.x:v1"}})
	if _, err := x.Handler("p_write")(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "blocks": "0"}}); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	rs := readRecords(t, p)
	done := completeOf(t, rs)
	if done.Outcome != tr.OutcomeUnknown || len(done.Result) != 1 || done.Result["detail"] != "dd exit 1: dd: error writing" {
		t.Fatalf("the failed write: %+v", done)
	}
}

// A node that does not report the command's run time (a waiter from before
// the timing): write_ns is not invented; write_ns_unread says why, the
// write still ok and its other parts recorded.
func TestDeviceIOPartsNodeTimeUnread(t *testing.T) {
	x, actx, p := deviceSetupDesc(t, partsDesc(t, ""), oldNode{&SimHost{Inner: partsNode(answer{})}}, &subject{f: map[string]string{"nqn": "nqn.x:v1"}})
	if _, err := x.Handler("p_write")(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "blocks": "0"}}); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	rs := readRecords(t, p)
	res := completeOf(t, rs).Result
	if completeOf(t, rs).Outcome != tr.OutcomeOK {
		t.Fatalf("the write: %+v", completeOf(t, rs))
	}
	if _, has := res["write_ns"]; has {
		t.Fatalf("a write time the node did not report: %v", res)
	}
	if why, _ := res["write_ns_unread"].(string); !strings.Contains(why, "run time") {
		t.Fatalf("write_ns_unread %#v", res["write_ns_unread"])
	}
	for _, k := range []string{"resolve_ns", "status_before_ns", "write_wait_ns", "status_after_ns"} {
		nsOf(t, res, k)
	}
}

// Red controls of the declaration: parts needs its io name; a status part
// needs the read it times; no part name may collide with a result, an
// after_ok name, another part or a generated _unread.
func TestDeviceIOPartsParseRefusals(t *testing.T) {
	if _, err := Parse([]byte(partsDesc(t, ""))); err != nil {
		t.Fatal(err)
	}
	only := `"parts": {"io": "write_ns"}`
	if _, err := Parse([]byte(partsDesc(t, only))); err != nil {
		t.Fatalf("parts with its io name alone: %v", err)
	}
	for name, parts := range map[string]string{
		"no io name":                  `"parts": {"resolve": "resolve_ns", "io_wait": "write_wait_ns"}`,
		"a part equals an after_ok":   `"parts": {"io": "lsn_after"}`,
		"a part is an after's unread": `"parts": {"io": "write_ns", "after": "lsn_before_unread"}`,
		"two parts share a name":      `"parts": {"io": "write_ns", "io_wait": "write_ns"}`,
		"a part is io's unread":       `"parts": {"io": "write_ns", "resolve": "write_ns_unread"}`,
		"an unknown part":             `"parts": {"io": "write_ns", "flush": "flush_ns"}`,
	} {
		if _, err := Parse([]byte(partsDesc(t, parts))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A status part with no read to time: before needs after_ok's before,
	// after needs after_ok.
	noBefore := strings.Replace(partsDesc(t, ""), `"result": "lsn_after", "before": "lsn_before",`, `"result": "lsn_after",`, 1)
	if _, err := Parse([]byte(noBefore)); err == nil {
		t.Error("parts.before without after_ok's before: accepted")
	}
	noAfter := strings.Replace(deviceDesc, `"failure": "dd exit {{exit}}: {{stderr_first_line}}"}},`,
		`"failure": "dd exit {{exit}}: {{stderr_first_line}}", "parts": {"io": "write_ns", "after": "status_after_ns"}}},`, 1)
	if _, err := Parse([]byte(noAfter)); err == nil {
		t.Error("parts.after without after_ok: accepted")
	}
	// The read's own result names collide too.
	read := strings.Replace(deviceDesc, `"result": {"sha256": "{{io.stdout}}"},`, `"result": {"sha256": "{{io.stdout}}"}, "parts": {"io": "sha256"},`, 1)
	if _, err := Parse([]byte(read)); err == nil {
		t.Error("a part named as an io result: accepted")
	}
}

// An ok write records why its device lookup waited: the scans' states
// (run-length) and the slowest scan's time. Here the namespace is absent for
// two scans (a controller still connecting), then present: "absent*2,one".
func TestDeviceIOPartsRecordWhyTheLookupWaited(t *testing.T) {
	parts := `"parts": {"resolve": "resolve_ns", "resolve_scans": "resolve_scans", "resolve_slowest": "resolve_slowest_ns", "before": "status_before_ns", "io": "write_ns", "io_wait": "write_wait_ns", "after": "status_after_ns"}`
	node := (&ruleNode{}).on("gen 'v1|0|'", answer{out: RepeatSHA("v1|0|", 64) + "\n"}).
		on("subsysnqn", answer{out: "end\n"}, answer{out: "end\n"}, answer{out: oneNS}).on("dd ", answer{}).on("status/durable", durable(4700), durable(4711))
	// A lookup window of 5 s (the description's is 0: one scan), so the
	// absent scans are waited through.
	desc := strings.ReplaceAll(partsDesc(t, parts), `"within_seconds": 0`, `"within_seconds": 5`)
	x, actx, p := deviceSetupDesc(t, desc, &SimHost{Inner: node}, &subject{f: map[string]string{"nqn": "nqn.x:v1"}})
	ctx, cancel := testkit.Deadline(t, context.Background(), 30*time.Second)
	defer cancel()
	out, err := x.Handler("p_write")(ctx, actx, tr.Action{Params: map[string]string{"volume": "v1", "blocks": "0"}})
	if err != nil || out["value"] != tr.OutcomeOK {
		_ = actx.History.Close()
		t.Fatalf("%v %v: %v", out, err, completeOf(t, readRecords(t, p)).Result)
	}
	_ = actx.History.Close()
	done := completeOf(t, readRecords(t, p))
	if done.Result["resolve_scans"] != "absent*2,one" {
		t.Fatalf("resolve_scans %#v; want absent*2,one (%v)", done.Result["resolve_scans"], done.Result)
	}
	nsOf(t, done.Result, "resolve_slowest_ns")
	if nsOf(t, done.Result, "resolve_slowest_ns") > nsOf(t, done.Result, "resolve_ns") {
		t.Fatal("the slowest scan outlasts the whole lookup")
	}
}

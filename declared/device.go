package declared

// Device actions (kind "device"). A device action does its I/O through the
// subject's block device on the step's node:
//
//   - Device: the device is resolved before each invocation by a device
//     resolver the product declares (Resolver, resolver.go) for Subsystem (a
//     template), waited for up to WithinSeconds. A scan that cannot be read,
//     or a subsystem that never becomes exactly one device, ends the
//     operation unknown: no I/O goes to a device the runner could not
//     establish.
//   - Each: one operation per item of a list param ({{item}}), each with its
//     own invoke and complete.
//   - Input: a runner-generated input, made on the node BEFORE the invoke and
//     its sha256 checked against the runner's own ({{input.sha256}},
//     {{input.path}}, {{input.text}}): a mismatch is the runner's failure and
//     records nothing, so no content reaches the device that the history
//     names nowhere. Kind "repeat": Text repeated to Bytes bytes.
//   - IO: the I/O command, run DETACHED under its own runner deadline (the
//     runner's bound on one I/O, not a product bound): a child stuck in
//     uninterruptible sleep on a dead device is killed at it, and what
//     survives is abandoned and watched (watch.go). Exit 0 (and, with
//     OKStdout, a trimmed stdout matching it, {{io.stdout}}) is ok; any
//     other answer is unknown with Failure as the detail. A device I/O has
//     no refusal.
//
// The whole operation runs under the action's runner deadline (bounded.go).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// DeviceLookup is a device action's lookup of the subject's block device.
type DeviceLookup struct {
	// Netns, when it expands to a name, runs the step's commands inside that
	// network namespace (netns.go).
	Netns         string `json:"netns,omitempty"`
	Resolver      string `json:"resolver"`
	Subsystem     string `json:"subsystem"`
	WithinSeconds int    `json:"within_seconds"`
	Cite          string `json:"cite"`
}

// Input is a runner-generated input of a device action.
type Input struct {
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	Bytes   int    `json:"bytes"`
	Path    string `json:"path"`
	Command []Word `json:"command"`
	Cite    string `json:"cite"`
}

// IO is a device action's I/O command and the reading of its answer.
type IO struct {
	// Netns, when it expands to a name, runs the step's commands inside that
	// network namespace (netns.go).
	Netns                 string `json:"netns,omitempty"`
	Command               []Word `json:"command"`
	AsRoot                bool   `json:"as_root,omitempty"`
	RunnerDeadlineSeconds int    `json:"runner_deadline_seconds"`
	// WithinParam, when set, names an int param of the action that SHORTENS
	// the I/O's runner deadline for one step (1..RunnerDeadlineSeconds
	// seconds; its default is the declared deadline): an I/O a scenario
	// expects not to answer ends sooner. Never longer than declared.
	WithinParam string `json:"within_param,omitempty"`
	Cite        string `json:"cite"`
	OKStdout    string `json:"ok_stdout,omitempty"`
	Failure     string `json:"failure"`
	// Result is recorded on ok; ResultUnanswered is added to the result of
	// an I/O that gave no answer (its deadline ended it, or it could not run).
	Result           map[string]string `json:"result,omitempty"`
	ResultUnanswered map[string]string `json:"result_unanswered,omitempty"`
	// AfterOK reads one fact right after an ok I/O (the holder's newest LSN
	// once the write is acknowledged) into the result. It never changes the
	// outcome: an unreadable fact is recorded as <result>_unread with why.
	AfterOK *AfterRead `json:"after_ok,omitempty"`
	// Parts names the result fields of the operation's timed parts,
	// recorded on ok only (never changing the outcome).
	Parts *IOParts `json:"parts,omitempty"`
}

// IOParts names, for one device operation, the result field of each part's
// time (ns), each measured by the runner around that part, so the
// operation's wall (invoke to complete) is never read as one of them:
//
//	resolve  the device lookup (the resolver's scan)
//	before   the after_ok read right before the I/O (its time, read or not)
//	io       the I/O command's own run time on the node: the detached
//	         waiter's clock around the command (RunTime); when the node
//	         does not report it, <io>_unread says why, never a time
//	io_wait  the runner's wait for the I/O: from its launch to the poll that
//	         saw it end (the poll interval included)
//	after    the after_ok read right after the ok I/O (its time, read or not)
//
// Clock domains: io is the node's wall clock (RunTime); resolve, before,
// io_wait and after are the runner's monotonic clock. A node clock step
// during the I/O is not detected, and io <= io_wait is not guaranteed on a
// real node.
//
// Only io is required; before needs after_ok's before, after needs after_ok.
type IOParts struct {
	Resolve string `json:"resolve,omitempty"`
	// ResolveScans names the result field of the device lookup's scan
	// states, run-length (ScanSummary: "absent*12,one"), and ResolveSlowest
	// the field of its slowest scan, ns: why a lookup waited, an absent or
	// incomplete device versus a present one found by a slow scan.
	ResolveScans   string `json:"resolve_scans,omitempty"`
	ResolveSlowest string `json:"resolve_slowest,omitempty"`
	Before         string `json:"before,omitempty"`
	IO             string `json:"io"`
	IOWait         string `json:"io_wait,omitempty"`
	After          string `json:"after,omitempty"`
}

// checkParts refuses parts that time a read the I/O does not make, or whose
// names (and io's generated _unread) collide with each other, an io result
// or an after_ok name.
func checkParts(io *IO) error {
	p := io.Parts
	if p.IO == "" {
		return errors.New("io: parts needs its io name")
	}
	if p.Before != "" && (io.AfterOK == nil || io.AfterOK.Before == "") {
		return errors.New("io: parts.before times after_ok's before read, which is not declared")
	}
	if p.After != "" && io.AfterOK == nil {
		return errors.New("io: parts.after times the after_ok read, which is not declared")
	}
	taken := map[string]bool{}
	for k := range io.Result {
		taken[k] = true
	}
	if r := io.AfterOK; r != nil {
		for _, n := range []string{r.Result, r.Result + "_unread"} {
			taken[n] = true
		}
		if r.Before != "" {
			taken[r.Before], taken[r.Before+"_unread"] = true, true
		}
	}
	w := strings.TrimSuffix(p.IOWait, "_ns")
	waitParts := []string{}
	if p.IOWait != "" {
		waitParts = []string{w + "_launch_ns", w + "_polls", w + "_slowest_poll_ns", w + "_start_delay_ns", w + "_seen_delay_ns", w + "_clock_unread"}
	}
	for _, n := range append([]string{p.Resolve, p.ResolveScans, p.ResolveSlowest, p.Before, p.IO, p.IO + "_unread", p.IOWait, p.After}, waitParts...) {
		if n == "" || n == "_unread" {
			continue
		}
		if taken[n] {
			return fmt.Errorf("io: parts' name %q collides with another result", n)
		}
		taken[n] = true
	}
	return nil
}

// AfterRead is one command run after an ok I/O, and the fact it picks from
// the answer. Pick durable_head_lsn: the answer is the holder's
// /status/durable; the value is Volumes[VolumeID == volume].HeadLSN, taken
// only while that entry's FrontierKnown is true. With Before, the same read
// also runs right before the I/O, recorded under that name: HeadLSN after
// the ack is only an upper bound of the write's own LSN (barrier records of
// a guest flush, trims, batched writes count too), so the write's LSN lies
// in (before, after].
type AfterRead struct {
	Command               []Word `json:"command"`
	Pick                  string `json:"pick"`
	Volume                string `json:"volume"`
	Result                string `json:"result"`
	Before                string `json:"before,omitempty"`
	RunnerDeadlineSeconds int    `json:"runner_deadline_seconds"`
	Cite                  string `json:"cite"`
	// Netns, when it expands to a name, runs the read inside that network
	// namespace (netns.go): a holder's status endpoint on a namespace's
	// loopback (T8's host 0).
	Netns string `json:"netns,omitempty"`
}

// afterOKNamesCollide refuses after_ok names (its result, its before name,
// and each one's generated _unread) that collide with an io result (by key,
// whatever its value) or with each other.
func afterOKNamesCollide(r *AfterRead, result map[string]string) error {
	names := []string{r.Result, r.Result + "_unread"}
	if r.Before != "" {
		names = append(names, r.Before, r.Before+"_unread")
	}
	seen := map[string]bool{}
	for _, n := range names {
		if _, taken := result[n]; taken || seen[n] {
			return fmt.Errorf("io: after_ok's name %q collides with another result", n)
		}
		seen[n] = true
	}
	return nil
}

// pickDurableHeadLSN is pick durable_head_lsn on one /status/durable answer:
// this volume's HeadLSN while its frontier is known, and the identity of the
// store it counts in (the served replica; the store's replica, path,
// implementation, superblock id, epoch and endpoint version). Two reads
// bound one write only with the same identity: a store replaced or another
// replica in between would join unrelated histories. A store with no
// superblock id cannot prove that, so it reads nothing; a volume named
// twice reads nothing.
func pickDurableHeadLSN(answer, volume string) (uint64, string, string) {
	var st struct {
		ReplicaID string
		Volumes   []struct {
			VolumeID        string
			ReplicaID       string
			Path            string
			Impl            string
			StoreID         string
			Epoch           uint64
			EndpointVersion uint64
			FrontierKnown   bool
			HeadLSN         *uint64
		}
	}
	if err := json.Unmarshal([]byte(answer), &st); err != nil {
		return 0, "", "the status answer is not JSON: " + err.Error()
	}
	found := -1
	for i, v := range st.Volumes {
		if v.VolumeID != volume {
			continue
		}
		if found >= 0 {
			return 0, "", "the status names volume " + volume + " twice"
		}
		found = i
	}
	if found < 0 {
		return 0, "", "the status names no volume " + volume
	}
	v := st.Volumes[found]
	switch {
	case !v.FrontierKnown:
		return 0, "", "the store's frontier is not known"
	case v.HeadLSN == nil:
		return 0, "", "the status names no HeadLSN"
	case v.StoreID == "":
		return 0, "", "the store carries no StoreID: its continuity across reads is not proven"
	}
	id := fmt.Sprintf("%s|%s|%s|%s|%s|%d|%d", st.ReplicaID, v.ReplicaID, v.Path, v.Impl, v.StoreID, v.Epoch, v.EndpointVersion)
	return *v.HeadLSN, id, ""
}

// ExpectNotOK is the declaration of a device step expected NOT to answer
// ok (an I/O to a holder that has fenced: it hangs to its runner deadline
// or fails): recorded as args.expect, judged by C0 (an ok answer is the
// finding; an unknown or a refusal is the expected outcome, not an
// unresolved one). Its limits: a written scenario step's param, declared
// in the plan before the run, or the probe series' past a proven cut's
// serving bound (packs/v3block/probeseries.go), never generated (randomrun
// refuses it at its execution boundary); a device action's only, and only where
// the action's not_ok_when holds (the step's host is the cut one); C0
// accepts it only inside a proven cut of that host.
const ExpectNotOK = "not_ok"

// ExpectRecovering is the declaration of a device step to a cut volume
// after the heal, before its first ok answer (its holder may still be
// relaunching): recorded as args.expect, judged by C0 (an ok is the first
// ok; a refusal or an unknown is accepted only where the history shows the
// volume still recovering; an unknown write stays C6's and C1's, as it may
// have been applied). The probe series' only (packs/v3block/probeseries.go),
// never generated; a device action's only.
const ExpectRecovering = "recovering"

// ExpectRowParam names the rule row a generated operation's expected outcome
// class comes from (the pack's expectation table). It is carried into the
// operation's invoke args as it is, next to expect, so the verdict reads the
// expectation from the history; the typed action never judges by it.
const ExpectRowParam = "expect_row"

// Pause waits d, or less when ctx ends; false when ctx has ended.
func Pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return ctx.Err() == nil
	}
}

// RepeatSHA is the sha256 of text repeated to n bytes: the content a
// "repeat" input puts down, computed by the runner so an I/O whose outcome
// is unknown still names the value it attempted.
func RepeatSHA(text string, n int) string {
	if text == "" || n <= 0 {
		return ""
	}
	b := []byte(strings.Repeat(text, n/len(text)+1))[:n]
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (a *Action) checkDevice(defined func(map[string]bool) func(string) error, subjects map[string]bool, lists map[string]bool) error {
	if len(a.Variants) != 0 || len(a.Steps) != 0 || a.Retry != nil || len(a.OnOKSet) != 0 {
		return errors.New("a device action has device, io and optionally each and input only")
	}
	if a.RunnerDeadlineSeconds <= 0 {
		return errors.New("a device action needs its runner_deadline_seconds")
	}
	d, io := a.Device, a.IO
	if d == nil || io == nil {
		return errors.New("a device action needs device and io")
	}
	if a.Each != "" && !lists[a.Each] {
		return fmt.Errorf("each %q is not a list param", a.Each)
	}
	names := map[string]bool{}
	if a.Each != "" {
		names["item"] = true
	}
	if in := a.Input; in != nil {
		if in.Kind != "repeat" || in.Bytes <= 0 || in.Text == "" || in.Path == "" || len(in.Command) == 0 || strings.TrimSpace(in.Cite) == "" {
			return errors.New("input: kind repeat with text, bytes, path, command and cite")
		}
		for _, t := range []string{in.Text, in.Path} {
			if err := defined(names)(t); err != nil {
				return fmt.Errorf("input: %w", err)
			}
		}
		names["input.text"], names["input.path"] = true, true
		if err := checkWords(in.Command, defined(names)); err != nil {
			return fmt.Errorf("input: %w", err)
		}
		names["input.sha256"] = true
	}
	for k, t := range a.OnInvokeSet {
		if i := strings.IndexByte(k, '.'); i <= 0 || !subjects[k[:i]] {
			return fmt.Errorf("on_invoke_set %q: not <subject>.<field>", k)
		}
		if err := defined(names)(t); err != nil {
			return err
		}
	}
	for _, v := range a.Record.Args {
		if err := defined(names)(v.Template); err != nil {
			return err
		}
	}
	if d.Resolver == "" || d.WithinSeconds < 0 || strings.TrimSpace(d.Cite) == "" {
		return errors.New("device: a resolver, within_seconds and cite")
	}
	if err := defined(names)(d.Subsystem); err != nil || d.Subsystem == "" {
		return fmt.Errorf("device: subsystem: %v", err)
	}
	names["device"] = true
	if len(io.Command) == 0 || io.RunnerDeadlineSeconds <= 0 || strings.TrimSpace(io.Cite) == "" || io.Failure == "" {
		return errors.New("io: command, runner_deadline_seconds, cite and failure are required")
	}
	if io.RunnerDeadlineSeconds >= a.RunnerDeadlineSeconds {
		return errors.New("io: its runner deadline must lie inside the action's")
	}
	if io.WithinParam != "" {
		ok := false
		for _, p := range a.Params {
			if p.Name == io.WithinParam && p.Kind == "int" {
				d, err := strconv.Atoi(p.Default)
				ok = err == nil && d == io.RunnerDeadlineSeconds
			}
		}
		if !ok {
			return fmt.Errorf("io: within_param %q must be an int param whose default is the I/O's runner deadline (%d)", io.WithinParam, io.RunnerDeadlineSeconds)
		}
	}
	if io.OKStdout != "" {
		if _, err := regexp.Compile(io.OKStdout); err != nil {
			return fmt.Errorf("io: ok_stdout: %w", err)
		}
	}
	if err := checkWords(io.Command, defined(names)); err != nil {
		return fmt.Errorf("io: %w", err)
	}
	netnsOf := map[string]string{"device": d.Netns, "io": io.Netns}
	if io.AfterOK != nil {
		netnsOf["after_ok"] = io.AfterOK.Netns
	}
	for what, t := range netnsOf {
		if err := defined(names)(t); err != nil {
			return fmt.Errorf("%s netns: %w", what, err)
		}
	}
	for _, t := range io.ResultUnanswered {
		if err := defined(names)(t); err != nil {
			return fmt.Errorf("io: %w", err)
		}
	}
	answer := map[string]bool{"exit": true, "stderr_first_line": true}
	for k := range names {
		answer[k] = true
	}
	if err := defined(answer)(io.Failure); err != nil {
		return fmt.Errorf("io: %w", err)
	}
	answer["io.stdout"] = true
	for _, t := range io.Result {
		if err := defined(answer)(t); err != nil {
			return fmt.Errorf("io: %w", err)
		}
	}
	if io.Parts != nil {
		if err := checkParts(io); err != nil {
			return err
		}
	}
	if r := io.AfterOK; r != nil {
		if len(r.Command) == 0 || r.Pick != "durable_head_lsn" || r.Result == "" || r.Volume == "" || r.RunnerDeadlineSeconds <= 0 || strings.TrimSpace(r.Cite) == "" {
			return errors.New("io: after_ok needs a command, pick durable_head_lsn, volume, result, runner_deadline_seconds and cite")
		}
		if err := afterOKNamesCollide(r, io.Result); err != nil {
			return err
		}
		if err := checkWords(r.Command, defined(names)); err != nil {
			return fmt.Errorf("io: after_ok: %w", err)
		}
		if err := defined(names)(r.Volume); err != nil {
			return fmt.Errorf("io: after_ok: %w", err)
		}
		if err := defined(names)(r.Netns); err != nil {
			return fmt.Errorf("io: after_ok: netns: %w", err)
		}
	}
	return nil
}

// device runs a device action: one bounded operation per item.
func (x *Executor) device(s *scope, actx *tr.ActionContext, act tr.Action, a *Action, expect string) (map[string]string, error) {
	if x.DeviceReconnectWindow != nil {
		window, terms, err := x.DeviceReconnectWindow(actx, act)
		if err != nil {
			return nil, err
		}
		s.reconnectWindow, s.reconnectTerms = window, terms
	}
	if expect == ExpectNotOK {
		if a.NotOKWhen == nil {
			return nil, fmt.Errorf("expect %q: this action declares no not_ok_when (where an I/O may be expected not to answer ok)", ExpectNotOK)
		}
		hold, err := s.holds(a.NotOKWhen)
		if err != nil {
			return nil, fmt.Errorf("expect %q: not_ok_when: %w", ExpectNotOK, err)
		}
		if !hold {
			return nil, fmt.Errorf("expect %q: not_ok_when does not hold (%s is not %q): a step may declare it only on a cut-off host", ExpectNotOK, a.NotOKWhen.Field, a.NotOKWhen.Equals)
		}
	}
	items := []string{""}
	if a.Each != "" {
		items = strings.Fields(s.vals[a.Each])
	}
	dirty := false
	save := func() {
		if dirty {
			for _, sub := range s.subjects {
				sub.Save()
			}
		}
	}
	defer save()
	if io := a.IO; io != nil && io.WithinParam != "" {
		if n, err := strconv.Atoi(s.vals[io.WithinParam]); err != nil || n < 1 || n > io.RunnerDeadlineSeconds {
			return nil, fmt.Errorf("%s %q: whole seconds in 1..%d (it only shortens the I/O's runner deadline)", io.WithinParam, s.vals[io.WithinParam], io.RunnerDeadlineSeconds)
		}
	}
	var last map[string]string
	for _, item := range items {
		if a.Each != "" {
			s.vals["item"] = item
		}
		if in := a.Input; in != nil {
			if err := x.makeInput(s, a, in); err != nil {
				return nil, fmt.Errorf("%s: %w", a.Action, err)
			}
		}
		for _, k := range sortedKeys(a.OnInvokeSet) {
			val, err := s.expand(a.OnInvokeSet[k])
			i := strings.IndexByte(k, '.')
			if err == nil {
				err = s.subjects[k[:i]].Set(k[i+1:], val)
			}
			if err != nil {
				return nil, fmt.Errorf("%s: on_invoke_set %s: %w", a.Action, k, err)
			}
			dirty = true
		}
		vol, args, err := x.recordOf(s, a, expect)
		if err != nil {
			return nil, err
		}
		last, err = x.bounded(s, actx, act, a, vol, args, func(ctx context.Context) (string, map[string]any) {
			return x.deviceIO(s, ctx, a)
		})
		if err != nil {
			return nil, err
		}
	}
	return last, nil
}

// makeInput generates the input on the node and checks its hash.
func (x *Executor) makeInput(s *scope, a *Action, in *Input) error {
	text, err := s.expand(in.Text)
	if err != nil {
		return err
	}
	path, err := s.expand(in.Path)
	if err != nil {
		return err
	}
	want := RepeatSHA(text, in.Bytes)
	s.vals["input.text"], s.vals["input.path"], s.vals["input.sha256"] = text, path, want
	cmd, err := s.command(in.Command)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(s.ctx, x.opDeadline(s, a))
	defer cancel()
	stdout, stderr, code, err := Call(ctx, s.node.Run, cmd)
	if err != nil || code != 0 || strings.TrimSpace(stdout) != want {
		return fmt.Errorf("the input generator made %q (exit %d, %s), not %s: runner failure, nothing written", FirstLine(stdout), code, FirstLine(stderr), want)
	}
	return nil
}

// deviceIO resolves the device and runs the I/O once.
func (x *Executor) deviceIO(s *scope, ctx context.Context, a *Action) (string, map[string]any) {
	d, io := a.Device, a.IO
	nqn, err := s.expand(d.Subsystem)
	if err != nil {
		return tr.OutcomeUnknown, map[string]any{"detail": err.Error()}
	}
	lookupNode, err := s.nodeIn(d.Netns)
	if err != nil {
		return tr.OutcomeUnknown, map[string]any{"detail": "netns: " + err.Error()}
	}
	// Each part's time, measured around it (io.parts).
	parts := map[string]any{}
	timed := func(name string, t0 time.Time) {
		if name != "" {
			parts[name] = time.Since(t0).Nanoseconds()
		}
	}
	var pn IOParts
	if io.Parts != nil {
		pn = *io.Parts
	}
	t0 := time.Now()
	dev, why, scans := x.DeviceOfTrace(ctx, lookupNode, d.Resolver, nqn, time.Duration(d.WithinSeconds)*time.Second)
	timed(pn.Resolve, t0)
	if pn.ResolveScans != "" {
		parts[pn.ResolveScans] = ScanSummary(scans)
	}
	if pn.ResolveSlowest != "" {
		parts[pn.ResolveSlowest] = SlowestScan(scans)
	}
	if why != "" {
		return tr.OutcomeUnknown, map[string]any{"detail": why}
	}
	s.vals["device"] = dev
	cmd, err := s.command(io.Command)
	if err != nil {
		return tr.OutcomeUnknown, map[string]any{"detail": err.Error()}
	}
	dir, err := s.expand(x.File.RunnerIODir)
	if err != nil {
		return tr.OutcomeUnknown, map[string]any{"detail": err.Error()}
	}
	deadline := max(time.Duration(io.RunnerDeadlineSeconds)*time.Second-a.ioShortening(s.vals), s.reconnectWindow)
	if x.Deadline != nil {
		deadline = x.Deadline(deadline)
	}
	ioNode, err := s.nodeIn(io.Netns)
	if err != nil {
		return tr.OutcomeUnknown, map[string]any{"detail": "netns: " + err.Error()}
	}
	// The LSN read before the I/O, then the I/O under its (possibly
	// shortened: io.within_param) deadline, then the read after an ok one:
	// the reads bracket the write whatever its deadline.
	var beforeV uint64
	var beforeID, beforeWhy string
	if r := io.AfterOK; r != nil && r.Before != "" {
		t0 = time.Now()
		beforeV, beforeID, beforeWhy = x.afterRead(s, ctx, r)
		timed(pn.Before, t0)
	}
	t0 = time.Now()
	stdout, stderr, code, rt, err := runDetachedTimed(ctx, ioNode, io.AsRoot, dir, cmd, deadline, x.poll(), s.reconnectWindow)
	elapsed := time.Since(t0)
	timed(pn.IOWait, t0)
	// A step under a reconnect window records the window's terms, its
	// bound and how the I/O ended against it: the runner's bound
	// (runner_bound: the kernel had not answered), the I/O failing
	// (io_failed: the kernel gave up, elapsed measured from the launch) or
	// answering ok. Its own field: the outcome stays the I/O's.
	window := func(res map[string]any, ended string) map[string]any {
		if s.reconnectWindow <= 0 {
			return res
		}
		if res == nil {
			res = map[string]any{}
		}
		w := map[string]any{"bound_ns": s.reconnectWindow.Nanoseconds(), "elapsed_ns": elapsed.Nanoseconds(), "ended": ended}
		for k, v := range s.reconnectTerms {
			w[k] = v
		}
		res["reconnect_window"] = w
		return res
	}
	if pn.IOWait != "" {
		// The wait's parts (io_wait split, named from io_wait without _ns).
		b := strings.TrimSuffix(pn.IOWait, "_ns")
		parts[b+"_launch_ns"], parts[b+"_polls"], parts[b+"_slowest_poll_ns"] = rt.LaunchNs, rt.Polls, rt.SlowestPollNs
		if rt.Why == "" && rt.Clock == "" {
			parts[b+"_start_delay_ns"], parts[b+"_seen_delay_ns"] = rt.StartDelayNs, rt.SeenDelayNs
		} else if rt.Why == "" {
			parts[b+"_clock_unread"] = rt.Clock
		}
	}
	if pn.IO != "" {
		if rt.Why == "" {
			parts[pn.IO] = rt.Ns
		} else {
			parts[pn.IO+"_unread"] = rt.Why
		}
	}
	if err != nil {
		// No answer: its deadline ended it (what survived is abandoned and
		// watched), or it could not be run.
		res := map[string]any{"detail": err.Error()}
		if t, ok := AsDetached(err); ok {
			res = Abandon(ctx, t)
		}
		for k, tpl := range io.ResultUnanswered {
			v, _ := s.expand(tpl)
			res[k] = v
		}
		return tr.OutcomeUnknown, window(res, "runner_bound")
	}
	s.vals["exit"], s.vals["stderr_first_line"] = fmt.Sprint(code), FirstLine(stderr)
	out := strings.TrimSpace(stdout)
	if code != 0 || (io.OKStdout != "" && !regexp.MustCompile(io.OKStdout).MatchString(out)) {
		msg, _ := s.expand(io.Failure)
		return tr.OutcomeUnknown, window(map[string]any{"detail": msg}, "io_failed")
	}
	s.vals["io.stdout"] = out
	if len(io.Result) == 0 && io.AfterOK == nil && io.Parts == nil {
		return tr.OutcomeOK, window(nil, "io_ok")
	}
	res := map[string]any{}
	for k, tpl := range io.Result {
		v, _ := s.expand(tpl)
		res[k] = v
	}
	if r := io.AfterOK; r != nil {
		t0 = time.Now()
		v, id, why := x.afterRead(s, ctx, r)
		timed(pn.After, t0)
		if r.Before != "" && why == "" && beforeWhy == "" && id != beforeID {
			// Not one store's history: neither bound belongs to this write.
			why = "the store's identity changed between the reads (" + beforeID + " -> " + id + ")"
			beforeWhy = why
		}
		if why != "" {
			res[r.Result+"_unread"] = why
		} else {
			res[r.Result] = v
		}
		if r.Before != "" {
			if beforeWhy != "" {
				res[r.Before+"_unread"] = beforeWhy
			} else {
				res[r.Before] = beforeV
			}
		}
	}
	// The parts only on ok: every other outcome's result is as before.
	if io.Parts != nil {
		for k, v := range parts {
			res[k] = v
		}
	}
	return tr.OutcomeOK, window(res, "io_ok")
}

// afterRead runs one after_ok read under its own deadline (scaled like the
// I/O's by x.Deadline): the value, its store identity, or why it read
// nothing.
func (x *Executor) afterRead(s *scope, ctx context.Context, r *AfterRead) (uint64, string, string) {
	cmd, err := s.command(r.Command)
	if err != nil {
		return 0, "", err.Error()
	}
	vol, err := s.expand(r.Volume)
	if err != nil {
		return 0, "", err.Error()
	}
	deadline := time.Duration(r.RunnerDeadlineSeconds) * time.Second
	if x.Deadline != nil {
		deadline = x.Deadline(deadline)
	}
	node, err := s.nodeIn(r.Netns)
	if err != nil {
		return 0, "", "netns: " + err.Error()
	}
	rctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	stdout, stderr, code, err := Call(rctx, node.Run, cmd)
	if err != nil || code != 0 {
		return 0, "", fmt.Sprintf("the read did not answer (exit %d): %s %v", code, FirstLine(stderr), err)
	}
	return pickDurableHeadLSN(stdout, vol)
}

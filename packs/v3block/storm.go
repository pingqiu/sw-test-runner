package v3block

// The storm driver: while the guests write (v3_vs_guest run), it keeps K
// snapshots in flight across the set, drops each volume's snapshots beyond the
// newest few, restores one snapshot at a time into a spare volume and checks
// the restore against the source's ledger as of that snapshot's window, and
// restarts the master on a period. Every operation and its typed answer goes
// to an event record on the host (JSON lines, each with its sequence number).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

// stormEvent is one line of the event record.
type stormEvent struct {
	Seq      int    `json:"seq"`  // the event's number: a line written twice (a retried append) is one event
	Kind     string `json:"kind"` // snapshot | delete | restore | restore_skipped | spare_cleanup | master_restart
	Volume   string `json:"volume,omitempty"`
	Name     string `json:"name,omitempty"`   // the snapshot
	Target   string `json:"target,omitempty"` // a restore's spare volume
	Invoke   int64  `json:"invoke,omitempty"` // host wall-clock ns, before the command
	Complete int64  `json:"complete,omitempty"`
	Result   string `json:"result"` // ok | refused | unknown
	Detail   string `json:"detail,omitempty"`
	Step     string `json:"step,omitempty"` // a restore's failing step
	// A snapshot asked again after a retry answer: how many attempts, and
	// each attempt's wall (ns) - the slow answers the retries absorbed.
	Attempts  int     `json:"attempts,omitempty"`
	AttemptNs []int64 `json:"attempt_ns,omitempty"`
}

// stormSnap is a completed snapshot of a volume and its window.
type stormSnap struct {
	Name             string
	Invoke, Complete int64
	Settled          bool   // an unresolved snapshot whose create's receipt says it published
	Handle           string // an unresolved create's operation handle (the query of its status read), or "": none known
}

// stormPicker hands out volumes in a seeded order, cycling, never one that
// is in flight: the same seed gives the same order.
type stormPicker struct {
	mu    sync.Mutex
	order []int
	next  int
	busy  map[int]bool
}

func newStormPicker(n int, seed int64) *stormPicker {
	return &stormPicker{order: rand.New(rand.NewSource(seed)).Perm(n), busy: map[int]bool{}}
}

// take returns the next volume not in flight, and false when all are.
func (p *stormPicker) take() (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k := 0; k < len(p.order); k++ {
		i := p.order[(p.next+k)%len(p.order)]
		if !p.busy[i] {
			p.next = (p.next + k + 1) % len(p.order)
			p.busy[i] = true
			return i, true
		}
	}
	return 0, false
}

func (p *stormPicker) done(i int) {
	p.mu.Lock()
	delete(p.busy, i)
	p.mu.Unlock()
}

// stormTimedCommand wraps cmd so the host prints its wall clock before and
// after it, and its exit code on a line of its own (the command's output need
// not end with a newline): the window is taken on the clock the guests'
// ledgers use.
func stormTimedCommand(cmd string) string {
	return "bash -c " + shellQuote("date +%s%N; ("+cmd+"); rc=$?; echo; echo \"STORM_RC=$rc\"; date +%s%N")
}

var stormNS = regexp.MustCompile(`^[0-9]{19}$`)

// stormTimed reads a stormTimedCommand's output: the window, the command's
// own output and its exit code.
func stormTimed(out string) (invoke, complete int64, body string, code int, err error) {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) < 3 || !stormNS.MatchString(lines[0]) || !stormNS.MatchString(lines[len(lines)-1]) || !strings.HasPrefix(lines[len(lines)-2], "STORM_RC=") {
		return 0, 0, "", 0, fmt.Errorf("not a timed command's output: %q", truncate(out, 200))
	}
	invoke, _ = strconv.ParseInt(lines[0], 10, 64)
	complete, _ = strconv.ParseInt(lines[len(lines)-1], 10, 64)
	code, err = strconv.Atoi(strings.TrimPrefix(lines[len(lines)-2], "STORM_RC="))
	return invoke, complete, strings.TrimRight(strings.Join(lines[1:len(lines)-2], "\n"), "\n"), code, err
}

// stormChunk bounds one append to the event record: one shell argument holds
// at most 128 KiB on Linux.
const stormChunk = 64 << 10

// stormRun is one driver run's state.
type stormRun struct {
	s          *vsSet
	node       setRunner
	actx       *tr.ActionContext
	act        tr.Action
	seed       int64
	keep       int
	guestBin   string
	ledgers    string
	mounts     string
	eventsAt   string
	mu         sync.Mutex
	snaps      map[int][]stormSnap                             // per volume, completed, oldest first
	pinned     map[int][]stormSnap                             // per volume: snapshots a restore depends on (their delete refused); never deleted again
	maybe      map[int][]stormSnap                             // per volume: snapshots whose answer was unknown; they may exist until a delete settles them
	limit      int                                             // the product's snapshots per volume
	full       map[int]bool                                    // volumes whose at-limit skip is recorded
	deleter    func(v *vsVolume, name string) (string, string) // tests: the snapshot delete
	snapshotFn func(i, seq int)                                // tests: a completed snapshot
	lastRetry  map[int]time.Time                               // per volume at its limit: the last retention retry
	seq        int
	pending    []stormEvent   // recorded, not yet written
	counts     map[string]int // kind/result -> n
	flushFails int            // appends that failed (their events stayed pending)
	spareNext  int
	master     struct{ pid, start string } // the master this run owns now
	flushMu    sync.Mutex
}

func (r *stormRun) record(e stormEvent) {
	r.mu.Lock()
	r.seq++
	e.Seq = r.seq
	r.pending = append(r.pending, e)
	r.counts[stormCountKey(e)]++
	r.mu.Unlock()
}

// stormCountKey is an event's count: kind/result, with a restore's failing
// step before the verification named (restore_attach/unknown), so only a
// restore that was verified and did not hold its writes counts as
// restore/refused.
func stormCountKey(e stormEvent) string {
	k := e.Kind
	if e.Step != "" && e.Step != "verify" {
		k += "_" + e.Step
	}
	return k + "/" + e.Result
}

// stormChunks splits events into JSON-lines chunks of at most stormChunk
// bytes (one event longer than that is a chunk of its own).
func stormChunks(events []stormEvent) [][]byte {
	var out [][]byte
	var cur []byte
	for _, e := range events {
		line, _ := json.Marshal(e)
		line = append(line, '\n')
		if len(cur) > 0 && len(cur)+len(line) > stormChunk {
			out = append(out, cur)
			cur = nil
		}
		cur = append(cur, line...)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// flush appends the pending events to the event record, a chunk at a time.
// A chunk that fails stays pending (a retried chunk may write some events
// twice: the record is read by sequence number), and the failure is counted;
// nothing recorded is dropped.
func (r *stormRun) flush(ctx context.Context) error {
	r.flushMu.Lock()
	defer r.flushMu.Unlock()
	r.mu.Lock()
	batch := append([]stormEvent(nil), r.pending...)
	r.mu.Unlock()
	written := 0
	var err error
	for _, chunk := range stormChunks(batch) {
		cmd := fmt.Sprintf("cat >> %s <<'STORM_EVENTS_EOF'\n%sSTORM_EVENTS_EOF\n", shellQuote(r.eventsAt), chunk)
		_, stderr, code, rerr := r.node.Run(ctx, cmd)
		if rerr != nil || code != 0 {
			err = fmt.Errorf("event record %s: code %d %s %v", r.eventsAt, code, setFirstLine(stderr), rerr)
			break
		}
		written += strings.Count(string(chunk), "\n")
	}
	r.mu.Lock()
	r.pending = r.pending[written:]
	if err != nil {
		r.flushFails++
	}
	r.mu.Unlock()
	return err
}

// snapshot takes one snapshot of volume i and drops the ones beyond keep.
func (r *stormRun) snapshot(ctx context.Context, i, seq int) {
	v := &r.s.Volumes[i]
	name := fmt.Sprintf("st%06d", seq)
	cmd := r.snapshotCmd(v, name)
	e := stormEvent{Kind: "snapshot", Volume: v.Name, Name: name}
	// An answer that authorizes a retry (code remote_unavailable with an
	// explicit retryable true) is asked again with the same name and request
	// id, at most stormRetryTries times with doubling backoff. The event
	// records the resolved outcome, every dispatched attempt (a wall, or -1
	// when its timing could not be read), and a window from the first
	// attempt's invoke to the last one's completion (the cut may have happened
	// in any of them); when the last attempt's timing is unknown, so is the
	// window's end (Complete 0). An outcome unresolved after the bound stays
	// unknown.
	for attempt := 1; ; attempt++ {
		e.Attempts = attempt
		out, _, _, err := r.node.Run(ctx, stormTimedCommand(cmd))
		var body string
		var code int
		if err == nil {
			var invoke, complete int64
			if invoke, complete, body, code, err = stormTimed(out); err == nil {
				if e.Invoke == 0 {
					e.Invoke = invoke
				}
				e.Complete = complete
				e.AttemptNs = append(e.AttemptNs, complete-invoke)
			}
		}
		if err != nil {
			e.Result, e.Detail = "unknown", err.Error()
			e.AttemptNs = append(e.AttemptNs, -1) // this attempt ran; its timing is not known
			e.Complete = 0                        // nor is the end of the whole operation
			break
		}
		e.Result, e.Detail = setChunkOutcome(body, code)
		if !stormRetryable(e.Result, body) || attempt >= stormRetryTries {
			break
		}
		select {
		case <-ctx.Done():
			e.Detail += " (not retried: the run ended)"
			r.record(e)
			return
		case <-time.After(stormRetryFirst << (attempt - 1)):
		}
	}
	if e.Attempts <= 1 {
		e.Attempts, e.AttemptNs = 0, nil // one attempt: the plain record
	}
	r.record(e)
	if e.Result == "unknown" {
		// The answer was lost, not a refusal: the snapshot may exist and hold
		// one of the volume's slots until its create's receipt settles it.
		r.mu.Lock()
		r.maybe[i] = append(r.maybe[i], stormSnap{Name: name, Invoke: e.Invoke, Complete: e.Complete, Handle: stormOperationHandle(e.Detail, v.Name, v.Name+"-"+name)})
		r.mu.Unlock()
		r.retain(ctx, i)
		return
	}
	if e.Result != "ok" {
		return
	}
	r.mu.Lock()
	r.snaps[i] = append(r.snaps[i], stormSnap{Name: name, Invoke: e.Invoke, Complete: e.Complete})
	r.mu.Unlock()
	r.retain(ctx, i)
}

// The bound on re-asking a snapshot whose answer said to retry the same
// operation: tries in all, and the first backoff (doubling after each).
var (
	stormRetryTries = 5
	stormRetryFirst = time.Second
)

// stormRetryable is the product's typed retry authorization: an unknown
// outcome whose answer (the CLI's JSON error body) carries code
// remote_unavailable and an explicit retryable true. The message's wording
// alone, or a false or missing flag, authorizes nothing.
func stormRetryable(result, body string) bool {
	if result != "unknown" {
		return false
	}
	var a struct {
		Code      string `json:"code"`
		Retryable *bool  `json:"retryable"`
	}
	// The whole answer must be exactly one JSON object: anything else
	// (malformed, two answers, text around it) is left as it was decided.
	dec := json.NewDecoder(strings.NewReader(body))
	var more json.RawMessage
	if dec.Decode(&a) != nil || dec.Decode(&more) != io.EOF {
		return false
	}
	return a.Code == "remote_unavailable" && a.Retryable != nil && *a.Retryable
}

// retain deletes volume i's oldest completed snapshots until it keeps
// stormKeep of them. A delete refused because a restore depends on the
// snapshot pins it: it stays, out of the rotation, and the keep is taken
// again with the new pin (the volume keeps room for its next snapshot). Any
// other failed delete puts the snapshot back, still counted against the
// limit, and ends this pass: it is tried again after the next snapshot.
func (r *stormRun) retain(ctx context.Context, i int) {
	v := &r.s.Volumes[i]
	// First the unresolved snapshots. Each holds its slot until its create's
	// own durable receipt settles it (read with the operation's handle; its
	// operation id, verb and target must be this create's). A refused receipt
	// is terminal without a snapshot and frees the slot; a succeeded one means
	// the snapshot exists, and it is then deleted by name (deleted, or already
	// gone, frees the slot; a dependents refusal pins it). Anything else (a
	// receipt still accepted/running/stalled, not found, unreadable, not this
	// create's, or no handle at all) keeps it (and the ones after it) counted
	// until the next pass, and ordinary retention goes on with room left for
	// them. Neither a by-name absence nor a re-sent create's refusal settles
	// anything: a queued create can still publish, and a re-sent create can be
	// refused before its admission reads the receipt.
unresolved:
	for {
		r.mu.Lock()
		if len(r.maybe[i]) == 0 {
			r.mu.Unlock()
			break
		}
		m := r.maybe[i][0]
		r.mu.Unlock()
		if !m.Settled {
			res, det := r.settleCreate(ctx, v, m)
			switch res {
			case "ok":
				m.Settled = true
				r.mu.Lock()
				r.maybe[i][0] = m
				r.mu.Unlock()
				r.record(stormEvent{Kind: "snapshot_settle", Volume: v.Name, Name: m.Name, Result: "ok", Detail: "published"})
			case "refused":
				r.record(stormEvent{Kind: "snapshot_settle", Volume: v.Name, Name: m.Name, Result: "refused", Detail: det})
				r.mu.Lock()
				r.maybe[i] = r.maybe[i][1:]
				r.mu.Unlock()
				continue
			default:
				break unresolved // not settled: the reservation stays
			}
		}
		res, det := r.deleteSnap(ctx, v, m.Name)
		absent := res != "ok" && stormAbsent(det)
		pinned := res != "ok" && !absent && stormPinnedRefusal(det)
		switch {
		case absent:
			res, det = "ok", "absent: "+det
		case pinned:
			res, det = "refused", "pinned: "+det
		}
		r.record(stormEvent{Kind: "delete", Volume: v.Name, Name: m.Name, Result: res, Detail: det})
		r.mu.Lock()
		if res == "ok" || pinned {
			r.maybe[i] = r.maybe[i][1:]
			if pinned {
				r.pinned[i] = append(r.pinned[i], m)
			}
			r.mu.Unlock()
			continue
		}
		r.mu.Unlock()
		break
	}
	for {
		r.mu.Lock()
		if len(r.snaps[i]) <= stormKeep(r.keep, r.limit, len(r.pinned[i])+len(r.maybe[i])) {
			r.mu.Unlock()
			return
		}
		d := r.snaps[i][0]
		r.snaps[i] = r.snaps[i][1:]
		r.mu.Unlock()
		res, det := r.deleteSnap(ctx, v, d.Name)
		pinned := res != "ok" && stormPinnedRefusal(det)
		if pinned {
			res, det = "refused", "pinned: "+det
		}
		r.record(stormEvent{Kind: "delete", Volume: v.Name, Name: d.Name, Result: res, Detail: det})
		r.mu.Lock()
		switch {
		case res == "ok":
		case pinned:
			r.pinned[i] = append(r.pinned[i], d)
		default:
			r.snaps[i] = append([]stormSnap{d}, r.snaps[i]...)
			r.mu.Unlock()
			return
		}
		r.mu.Unlock()
	}
}

// snapshotCmd is the create of snapshot name of v; its request id is fixed by
// the name, so asking it again asks the same operation.
func (r *stormRun) snapshotCmd(v *vsVolume, name string) string {
	return fmt.Sprintf("%s ops chunk snapshot --volume %s --status-addr %s --name %s --request-id %s", shellQuote(r.s.cli()),
		shellQuote(v.Name), shellQuote(v.host().Status), shellQuote(name), shellQuote(v.Name+"-"+name))
}

// stormOperationHandle is the status-read query of an unresolved create's
// operation, taken from the snapshot CLI's lost answer (its remote_unavailable
// quotes the operations URL it was polling), or "" when the answer quotes
// none, or one that is not this create's (another request id, verb or
// volume, or no instance, sequence or volume id).
func stormOperationHandle(detail, volume, requestID string) string {
	m := stormOperationURL.FindStringSubmatch(detail)
	if m == nil {
		return ""
	}
	q, err := url.ParseQuery(m[1])
	if err != nil || q.Get("request_id") != requestID || q.Get("verb") != "create" || q.Get("volume") != volume ||
		q.Get("instance") == "" || q.Get("sequence") == "" || q.Get("volume_id") == "" {
		return ""
	}
	return q.Encode()
}

var stormOperationURL = regexp.MustCompile(`/chunk/operations\?([^"\s]+)`)

// settleCreate reads an unresolved create's durable receipt from its holder
// with the operation's handle: ok (succeeded: the snapshot exists), refused
// (terminal: no snapshot), or unknown (no handle, unreadable, not yet
// terminal, or not this create's receipt: the caller keeps the reservation).
func (r *stormRun) settleCreate(ctx context.Context, v *vsVolume, m stormSnap) (string, string) {
	if m.Handle == "" {
		return "unknown", "no operation handle: the create stays reserved for the run"
	}
	q, _ := url.ParseQuery(m.Handle)
	out, _, code, err := r.node.Run(ctx, fmt.Sprintf("curl -s -m 10 -w '\\n%%{http_code}' %s",
		shellQuote("http://"+v.host().Status+"/chunk/operations?"+m.Handle)))
	if err != nil || code != 0 {
		return "unknown", fmt.Sprintf("receipt unreadable (curl exit %d %v)", code, err)
	}
	// The body, then the HTTP status alone on the last line.
	t := strings.TrimRight(out, "\n")
	i := strings.LastIndex(t, "\n")
	if i < 0 {
		return "unknown", "receipt: no answer"
	}
	body, status := t[:i], strings.TrimSpace(t[i+1:])
	if status != "200" {
		return "unknown", "receipt: HTTP " + status + " " + setFirstLine(body)
	}
	var a struct {
		ID     string `json:"operation_id"`
		Target string `json:"target"`
		Verb   string `json:"verb"`
		State  string `json:"state"`
		Code   string `json:"code"`
	}
	if json.Unmarshal([]byte(body), &a) != nil {
		return "unknown", "receipt: not an operation answer"
	}
	if a.ID != q.Get("request_id") || a.Verb != "create" || a.Target != q.Get("volume_id") {
		return "unknown", fmt.Sprintf("receipt of %s/%s on %s is not this create's", a.ID, a.Verb, a.Target)
	}
	switch a.State {
	case "succeeded":
		return "ok", "receipt: succeeded"
	case "refused":
		return "refused", "receipt: refused " + a.Code
	}
	return "unknown", "receipt: " + a.State
}

// deleteSnap deletes one of v's snapshots (a test replaces it).
func (r *stormRun) deleteSnap(ctx context.Context, v *vsVolume, name string) (string, string) {
	if r.deleter != nil {
		return r.deleter(v, name)
	}
	return r.s.snapshotDelete(ctx, r.node, v, name, false)
}

// stormKeep is how many completed snapshots a volume keeps after a new one:
// keep, less what the product's per-volume limit leaves beside the pinned
// ones and room for the next snapshot; at least the newest.
func stormKeep(keep, limit, pinned int) int {
	return max(1, min(keep, limit-1-pinned))
}

// stormAbsent is the product's answer to deleting a snapshot that does not
// exist (code not_found): the name holds no slot.
func stormAbsent(detail string) bool { return strings.HasPrefix(detail, "not_found:") }

// stormPinnedRefusal is a delete the product refused because a snapshot
// has dependents (a restored volume made from it). The holder's answer
// carries it as layout_refused with that message; the CLI's as its own code.
func stormPinnedRefusal(detail string) bool {
	return strings.HasPrefix(detail, "snapshot_has_dependents:") ||
		(strings.HasPrefix(detail, "layout_refused:") && strings.Contains(detail, "a snapshot has dependents"))
}

// stormRoom is "" when volume i may take another snapshot within the
// product's limit, or why not.
func (r *stormRun) stormRoom(i int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if held := len(r.snaps[i]) + len(r.pinned[i]) + len(r.maybe[i]); held >= r.limit {
		return fmt.Sprintf("at_limit: %d kept, %d pinned by restores and %d unresolved reach the volume's limit %d", len(r.snaps[i]), len(r.pinned[i]), len(r.maybe[i]), r.limit)
	}
	return ""
}

// skipFull records, once per volume, that it is at its snapshot limit.
func (r *stormRun) skipFull(i int, why string) {
	r.mu.Lock()
	first := !r.full[i]
	r.full[i] = true
	r.mu.Unlock()
	if first {
		r.record(stormEvent{Kind: "snapshot_skipped", Volume: r.s.Volumes[i].Name, Result: "refused", Detail: why})
	}
}

// stormRetryEvery paces retention retries on a volume at its limit.
var stormRetryEvery = 5 * time.Second

// turn is one worker's turn on volume i. At the volume's limit it first
// retries retention (a delete that failed for a transient reason is tried
// again, at most every stormRetryEvery), so a full set of ordinary snapshots
// recovers once deletes succeed again. Only a volume still at its limit after
// that skips its snapshot: recorded once per stretch at the limit, and a
// volume full of pins stays there. It reports whether a snapshot was taken.
func (r *stormRun) turn(ctx context.Context, i, seq int) bool {
	if r.stormRoom(i) != "" {
		r.mu.Lock()
		due := time.Since(r.lastRetry[i]) >= stormRetryEvery
		if due {
			r.lastRetry[i] = time.Now()
		}
		r.mu.Unlock()
		if due {
			r.retain(ctx, i)
		}
	}
	if why := r.stormRoom(i); why != "" {
		r.skipFull(i, why)
		return false
	}
	r.mu.Lock()
	r.full[i] = false // a new stretch at the limit is recorded again
	r.mu.Unlock()
	if r.snapshotFn != nil {
		r.snapshotFn(i, seq)
	} else {
		r.snapshot(ctx, i, seq)
	}
	return true
}

// restore restores volume i's newest completed snapshot into the next spare,
// attaches and mounts it, and checks it against i's ledger as of that
// snapshot's window. The spare is then unmounted and stopped, on contexts of
// their own (the storm's may have ended), and each cleanup step's result is
// recorded.
func (r *stormRun) restore(ctx context.Context, i int) {
	r.mu.Lock()
	snaps := r.snaps[i]
	spare := r.spareNext
	if len(snaps) == 0 || spare >= len(r.s.Spares) {
		r.mu.Unlock()
		why := "no spare left"
		if len(snaps) == 0 {
			why = "no completed snapshot of " + r.s.Volumes[i].Name
		}
		r.record(stormEvent{Kind: "restore_skipped", Volume: r.s.Volumes[i].Name, Result: "refused", Detail: why})
		return
	}
	snap := snaps[len(snaps)-1]
	r.spareNext++
	r.mu.Unlock()
	src, t := &r.s.Volumes[i], &r.s.Spares[spare]
	e := stormEvent{Kind: "restore", Volume: src.Name, Name: snap.Name, Target: t.Name, Invoke: snap.Invoke, Complete: snap.Complete}
	fail := func(step, result, detail string) {
		e.Step, e.Result, e.Detail = step, result, detail
		r.record(e)
	}
	cmd := fmt.Sprintf("%s ops chunk restore --source %s --snapshot %s --target %s --master %s --request-id %s", shellQuote(r.s.cli()),
		shellQuote(src.Name), shellQuote(snap.Name), shellQuote(t.Name), shellQuote(r.s.Master), shellQuote("restore-"+t.Name))
	out, _, code, err := r.node.Run(ctx, cmd)
	if err != nil {
		fail("restore", "unknown", err.Error())
		return
	}
	if res, det := setChunkOutcome(out, code); res != "ok" {
		fail("restore", res, det)
		return
	}
	stdout, _, code, err := r.node.Run(ctx, fmt.Sprintf("%s resolve --master %s --volume %s", shellQuote(r.s.v3ctl()), shellQuote(r.s.Master), shellQuote(t.Name)))
	if err != nil {
		fail("resolve", "unknown", err.Error())
		return
	}
	a, res := parseV3ctl(stdout, code, t.Name)
	if res != "ok" {
		fail("resolve", res, a.Error)
		return
	}
	t.LayoutID = a.LayoutID
	o := r.s.attach(ctx, r.node, t, 0, 60*time.Second)
	defer r.stopSpare(t) // attach records the holder's pid and start before it waits for it
	if o.Result != "ok" {
		fail("attach", o.Result, o.Detail)
		return
	}
	dev, why := setDeviceOf(ctx, r.node, t.NQN, 5*time.Second)
	if why != "" {
		fail("mount", "unknown", why)
		return
	}
	mnt := path.Join(r.mounts, t.Name)
	// A crash-consistent copy: the mount replays the file system's journal.
	if _, stderr, code, err := r.node.RunRoot(ctx, fmt.Sprintf("mkdir -p %s && mount %s %s", shellQuote(mnt), shellQuote(dev), shellQuote(mnt))); err != nil || code != 0 {
		fail("mount", "unknown", fmt.Sprintf("code %d %s %v", code, setFirstLine(stderr), err))
		r.unmount(mnt, t) // a failed mount may still have mounted
		return
	}
	defer r.unmount(mnt, t)
	vout, verr, vcode, err := r.node.RunRoot(ctx, fmt.Sprintf("%s verify --dir %s --ledger %s --invoke %d --complete %d", shellQuote(r.guestBin),
		shellQuote(mnt), shellQuote(path.Join(r.ledgers, src.Name+".jsonl")), snap.Invoke, snap.Complete))
	o = guestVerifyOutcome(vout, verr, vcode, err)
	e.Result, e.Detail = o.Result, o.Detail
	if o.Result != "ok" {
		e.Step = "verify"
	}
	r.record(e)
}

// unmount unmounts a spare's file system on its own bounded context and
// records the result (a mount point that stays is evidence for teardown).
func (r *stormRun) unmount(mnt string, t *vsVolume) {
	ctx, cancel := cleanupCtx(60 * time.Second)
	defer cancel()
	ev := stormEvent{Kind: "spare_cleanup", Target: t.Name, Step: "umount", Result: "ok"}
	out, _, code, err := r.node.RunRoot(ctx, stormUnmountCmd(mnt))
	if census := strings.TrimSpace(lastLine(out)); err != nil || code != 0 || census != "not-mounted" {
		ev.Result, ev.Detail = "unknown", fmt.Sprintf("census %q, code %d %s %v", census, code, setFirstLine(out), err)
	}
	r.record(ev)
}

// The unmount census's seams (tests run the command against a file).
var (
	stormUmount    = "umount"
	stormMountinfo = "/proc/self/mountinfo"
)

// stormUnmountCmd unmounts mnt, then reads the mount table: its last line is
// not-mounted only from a table that was read and does not hold mnt;
// still-mounted when it does; a table that cannot be read prints
// census-failed and exits non-zero (an unread census is never an absence).
func stormUnmountCmd(mnt string) string {
	q, mi := shellQuote(mnt), shellQuote(stormMountinfo)
	return fmt.Sprintf("%s %s 2>&1; test -r %s || { echo census-failed; exit 3; }; awk -v m=%s 'BEGIN{r=\"not-mounted\"} $5==m{r=\"still-mounted\"} END{print r}' %s || { echo census-failed; exit 3; }",
		stormUmount, q, mi, q, mi)
}

// stopSpare disconnects and stops a spare's holder on its own bounded
// context, signalling only the process it started, and records the result.
// Its volume stays (a deleted name cannot be created again).
func (r *stormRun) stopSpare(t *vsVolume) {
	ctx, cancel := cleanupCtx(90 * time.Second)
	defer cancel()
	ev := stormEvent{Kind: "spare_cleanup", Target: t.Name, Step: "stop", Result: "ok"}
	var whys []string
	if why := setNvmeDisconnect(ctx, r.node, t.NQN); why != "" {
		whys = append(whys, why)
	}
	if t.PID != "" {
		if why := stopOwned(ctx, r.node, t.PID, t.PIDStart, 15*time.Second); why != "" {
			whys = append(whys, why)
		}
	}
	if len(whys) > 0 {
		ev.Result, ev.Detail = "unknown", strings.Join(whys, "; ")
	}
	r.record(ev)
}

// restartMaster stops the master this run owns (TERM, then KILL, only while
// its pid still names it) and starts it again with the master_* params,
// through v3_start_blockmaster; the new master's identity is owned from then.
func (r *stormRun) restartMaster(ctx context.Context, n int) {
	e := stormEvent{Kind: "master_restart", Invoke: time.Now().UnixNano()}
	if r.master.pid != "" {
		if why := stopOwned(ctx, r.node, r.master.pid, r.master.start, 30*time.Second); why != "" {
			e.Result, e.Detail = "unknown", "stop: "+why
			r.record(e)
			return
		}
	}
	params := map[string]string{}
	for k, v := range r.act.Params {
		if p, ok := strings.CutPrefix(k, "master_"); ok && p != "pid" {
			params[p] = v
		}
	}
	if lp := params["log_path"]; lp != "" {
		params["log_path"] = fmt.Sprintf("%s.storm-%d", lp, n)
	}
	res, err := v3StartBlockmaster(ctx, r.actx, tr.Action{Action: "v3_start_blockmaster", Node: r.act.Node, Params: params})
	e.Complete = time.Now().UnixNano()
	if err != nil {
		r.master.pid, r.master.start = "", ""
		e.Result, e.Detail = "unknown", err.Error()
		r.record(e)
		return
	}
	r.master.pid = res["value"]
	r.master.start = ownedStart(ctx, r.node, r.master.pid)
	e.Result, e.Detail = "ok", fmt.Sprintf("pid %s start %s", r.master.pid, r.master.start)
	if r.master.start == "" {
		e.Result = "unknown"
		e.Detail += " (not running right after its start)"
	}
	r.record(e)
}

// stormAdmitMaster is nil when pid is still the master its launch read at
// start want; otherwise the driver owns nothing (it would adopt, and later
// signal, another process).
func stormAdmitMaster(ctx context.Context, node setRunner, pid, want string) error {
	if want == "" {
		return fmt.Errorf("v3_vs_storm: master_pid %s without master_start (the start its launch read): nothing owned", pid)
	}
	if got := ownedStart(ctx, node, pid); got != want {
		return fmt.Errorf("v3_vs_storm: master pid %s is not the master launched at start %s (now %q): nothing owned", pid, want, got)
	}
	return nil
}

// stormSparesNeeded is the spares a storm of secs with a restore every
// period needs: one per period, each attempt using one whether it succeeds
// or not.
func stormSparesNeeded(secs int, every time.Duration) int {
	if every <= 0 {
		return 0
	}
	return int((time.Duration(secs)*time.Second + every - 1) / every)
}

// v3VsStorm runs the storm for duration_seconds.
//
// Required: duration_seconds, inflight (snapshots in flight, >= 1),
// guest_bin, ledger_dir (the guests' ledgers), restore_mount_root,
// events (the event record's path on the host; appended).
// Optional: start_after_seconds (0: the guests' idle baseline before the
// storm; duration_seconds counts from the start), seed (1), keep (6:
// completed snapshots kept per volume), restore_every_seconds (60; 0: no
// restores; one at a time, into the set's spares in order: the set must hold
// one spare per period), snapshot_limit (10: the product's snapshots per
// volume; a snapshot a restore depends on cannot be deleted and stays,
// pinned, counted against it), master_restart_seconds (900; 0: none),
// master_pid with master_start (the running master's pid and the start time
// its launch read: the driver refuses a pid that is now another process, and
// only that process is ever signalled), master_bin, master_listen,
// master_authority_dir, master_lifecycle_store, master_cluster_spec,
// master_expected_slots, master_extra_args, master_log_path,
// master_ready_timeout (passed to v3_start_blockmaster). The master it owns
// at the end is saved as <save_as>_master_pid and <save_as>_master_start.
//
// It fails when a restore does not hold what its source acknowledged before
// the snapshot (refused), or when the event record could not be written
// whole; every other outcome is counted and recorded (<kind>_<result>), for
// the checkers.
func v3VsStorm(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, s, err := vsBegin(actx, act, "v3_vs_storm")
	if err != nil {
		return nil, err
	}
	secs := actions.ParseInt(requireParam(act, actx, "duration_seconds"), 0)
	inflight := actions.ParseInt(requireParam(act, actx, "inflight"), 0)
	r := &stormRun{s: s, node: node, actx: actx, act: act,
		seed: int64(actions.ParseInt(optionalParam(act, "seed"), 1)), keep: actions.ParseInt(optionalParam(act, "keep"), 6),
		guestBin: requireParam(act, actx, "guest_bin"), ledgers: requireParam(act, actx, "ledger_dir"),
		mounts: requireParam(act, actx, "restore_mount_root"), eventsAt: requireParam(act, actx, "events"),
		snaps: map[int][]stormSnap{}, pinned: map[int][]stormSnap{}, maybe: map[int][]stormSnap{}, full: map[int]bool{}, lastRetry: map[int]time.Time{}, counts: map[string]int{},
		limit: actions.ParseInt(optionalParam(act, "snapshot_limit"), 10)}
	if r.limit < 2 {
		return nil, fmt.Errorf("v3_vs_storm: snapshot_limit %d (>= 2: one kept and one being taken)", r.limit)
	}
	if secs <= 0 || inflight < 1 || r.guestBin == "" || r.ledgers == "" || r.mounts == "" || r.eventsAt == "" {
		return nil, errors.New("v3_vs_storm: duration_seconds, inflight (>= 1), guest_bin, ledger_dir, restore_mount_root and events are required")
	}
	restoreEvery := time.Duration(actions.ParseInt(optionalParam(act, "restore_every_seconds"), 60)) * time.Second
	restartEvery := time.Duration(actions.ParseInt(optionalParam(act, "master_restart_seconds"), 900)) * time.Second
	if restartEvery > 0 && optionalParam(act, "master_bin") == "" {
		return nil, errors.New("v3_vs_storm: master restarts need master_bin and the other master_* params")
	}
	if need := stormSparesNeeded(secs, restoreEvery); len(s.Spares) < need {
		return nil, fmt.Errorf("v3_vs_storm: a restore every %v for %ds needs %d spares; the set has %d", restoreEvery, secs, need, len(s.Spares))
	}
	if pid := requireParam(act, actx, "master_pid"); pid != "" {
		// The identity is the one its launch read: the pid now must still be
		// that process, or the driver would adopt (and later signal) another.
		want := requireParam(act, actx, "master_start")
		if err := stormAdmitMaster(ctx, node, pid, want); err != nil {
			return nil, err
		}
		r.master.pid, r.master.start = pid, want
	}
	if wait := time.Duration(actions.ParseInt(optionalParam(act, "start_after_seconds"), 0)) * time.Second; wait > 0 {
		actx.Log("  v3_vs_storm: idle baseline, starting in %v", wait)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
	end := time.Now().Add(time.Duration(secs) * time.Second)
	runCtx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	pick := newStormPicker(len(s.Volumes), r.seed)
	var seqMu sync.Mutex
	seq := 0
	var wg sync.WaitGroup
	for w := 0; w < inflight; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for runCtx.Err() == nil {
				i, ok := pick.take()
				if !ok {
					time.Sleep(100 * time.Millisecond)
					continue
				}
				seqMu.Lock()
				seq++
				n := seq
				seqMu.Unlock()
				took := r.turn(ctx, i, n) // ctx: a started snapshot completes past the end
				pick.done(i)
				if !took {
					time.Sleep(time.Second) // the volume is at its limit: back off
				}
			}
		}()
	}
	periodic := func(every time.Duration, f func(n int)) {
		if every <= 0 {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 1; ; n++ {
				select {
				case <-runCtx.Done():
					return
				case <-time.After(every):
				}
				f(n)
			}
		}()
	}
	restorer := rand.New(rand.NewSource(r.seed + 1))
	periodic(restoreEvery, func(int) {
		r.mu.Lock()
		var have []int
		for i, sn := range r.snaps {
			if len(sn) > 0 {
				have = append(have, i)
			}
		}
		r.mu.Unlock()
		if len(have) == 0 {
			r.record(stormEvent{Kind: "restore_skipped", Result: "refused", Detail: "no completed snapshot yet"})
			return
		}
		sort.Ints(have)
		r.restore(ctx, have[restorer.Intn(len(have))])
	})
	periodic(restartEvery, func(n int) { r.restartMaster(ctx, n) })
	periodic(30*time.Second, func(int) {
		if err := r.flush(ctx); err != nil {
			actx.Log("  v3_vs_storm: %v (kept for the next append)", err)
		}
	})
	wg.Wait()
	fctx, fcancel := cleanupCtx(5 * time.Minute)
	defer fcancel()
	flushErr := r.flush(fctx)
	s.save(actx)
	out := map[string]string{}
	refused := 0
	for k, n := range r.counts {
		out[strings.ReplaceAll(k, "/", "_")] = strconv.Itoa(n)
		if k == "restore/refused" {
			refused = n
		}
	}
	if act.SaveAs != "" {
		actx.Vars[act.SaveAs+"_master_pid"] = r.master.pid
		actx.Vars[act.SaveAs+"_master_start"] = r.master.start
	}
	out["value"] = strconv.Itoa(r.counts["snapshot/ok"])
	out["flush_failures"] = strconv.Itoa(r.flushFails)
	actx.Log("  v3_vs_storm: %v (event appends failed and retried: %d)", r.counts, r.flushFails)
	if flushErr != nil || len(r.pending) > 0 {
		return out, fmt.Errorf("v3_vs_storm: the event record %s is incomplete (%d events not written): %v", r.eventsAt, len(r.pending), flushErr)
	}
	if refused > 0 {
		return out, fmt.Errorf("v3_vs_storm: %d restore(s) do not hold what their source acknowledged before the snapshot (events %s)", refused, r.eventsAt)
	}
	return out, nil
}

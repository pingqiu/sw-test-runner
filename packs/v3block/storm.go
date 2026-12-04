package v3block

// The storm driver: while the guests write (v3_vs_guest run), it keeps K
// snapshots in flight across the set, drops each volume's snapshots beyond the
// newest few, restores one snapshot at a time into a spare volume and checks
// the restore against the source's ledger as of that snapshot's window, and
// restarts the master on a period. Every operation and its typed answer goes
// to an event record on the host (JSON lines).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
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
	Kind     string `json:"kind"` // snapshot | delete | restore | master_restart
	Volume   string `json:"volume,omitempty"`
	Name     string `json:"name,omitempty"`   // the snapshot
	Target   string `json:"target,omitempty"` // a restore's spare volume
	Invoke   int64  `json:"invoke,omitempty"` // host wall-clock ns, before the command
	Complete int64  `json:"complete,omitempty"`
	Result   string `json:"result"` // ok | refused | unknown
	Detail   string `json:"detail,omitempty"`
	Step     string `json:"step,omitempty"` // a restore's failing step
}

// stormSnap is a completed snapshot of a volume and its window.
type stormSnap struct {
	Name             string
	Invoke, Complete int64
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

// stormRetain splits a volume's completed snapshots, oldest first, into the
// newest keep and the ones to delete.
func stormRetain(snaps []stormSnap, keep int) (kept, drop []stormSnap) {
	if keep < 1 || len(snaps) <= keep {
		return snaps, nil
	}
	return snaps[len(snaps)-keep:], snaps[:len(snaps)-keep]
}

// stormTimedCommand wraps cmd so the host prints its wall clock before and
// after it, and its exit code: the window is taken on the clock the guests'
// ledgers use.
func stormTimedCommand(cmd string) string {
	return "bash -c " + shellQuote("date +%s%N; ("+cmd+"); echo \"STORM_RC=$?\"; date +%s%N")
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
	return invoke, complete, strings.Join(lines[1:len(lines)-2], "\n"), code, err
}

// stormRun is one driver run's state.
type stormRun struct {
	s         *vsSet
	node      setRunner
	actx      *tr.ActionContext
	act       tr.Action
	seed      int64
	keep      int
	guestBin  string
	ledgers   string
	mounts    string
	eventsAt  string
	mu        sync.Mutex
	snaps     map[int][]stormSnap // per volume, completed, oldest first
	events    []stormEvent        // not yet written
	counts    map[string]int      // kind/result -> n
	spareNext int
	masterPID string
}

func (r *stormRun) record(e stormEvent) {
	r.mu.Lock()
	r.events = append(r.events, e)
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

// flush appends the recorded events to the event record on the host.
func (r *stormRun) flush(ctx context.Context) error {
	r.mu.Lock()
	batch := r.events
	r.events = nil
	r.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	var b strings.Builder
	for _, e := range batch {
		line, _ := json.Marshal(e)
		b.Write(line)
		b.WriteByte('\n')
	}
	cmd := fmt.Sprintf("cat >> %s <<'STORM_EVENTS_EOF'\n%sSTORM_EVENTS_EOF\n", shellQuote(r.eventsAt), b.String())
	if _, stderr, code, err := r.node.Run(ctx, cmd); err != nil || code != 0 {
		return fmt.Errorf("event record %s: code %d %s %v", r.eventsAt, code, setFirstLine(stderr), err)
	}
	return nil
}

// snapshot takes one snapshot of volume i and drops the ones beyond keep.
func (r *stormRun) snapshot(ctx context.Context, i, seq int) {
	v := &r.s.Volumes[i]
	name := fmt.Sprintf("st%06d", seq)
	cmd := fmt.Sprintf("%s ops chunk snapshot --volume %s --status-addr %s --name %s --request-id %s", shellQuote(r.s.cli()),
		shellQuote(v.Name), shellQuote(v.host().Status), shellQuote(name), shellQuote(v.Name+"-"+name))
	out, _, _, err := r.node.Run(ctx, stormTimedCommand(cmd))
	e := stormEvent{Kind: "snapshot", Volume: v.Name, Name: name}
	if err != nil {
		e.Result, e.Detail = "unknown", err.Error()
		r.record(e)
		return
	}
	invoke, complete, body, code, perr := stormTimed(out)
	if perr != nil {
		e.Result, e.Detail = "unknown", perr.Error()
		r.record(e)
		return
	}
	e.Invoke, e.Complete = invoke, complete
	e.Result, e.Detail = setChunkOutcome(body, code)
	r.record(e)
	if e.Result != "ok" {
		return
	}
	r.mu.Lock()
	kept, drop := stormRetain(append(r.snaps[i], stormSnap{name, invoke, complete}), r.keep)
	r.snaps[i] = kept
	r.mu.Unlock()
	for _, d := range drop {
		res, det := r.s.snapshotDelete(ctx, r.node, v, d.Name, false)
		r.record(stormEvent{Kind: "delete", Volume: v.Name, Name: d.Name, Result: res, Detail: det})
		if res != "ok" { // not deleted: still counted against the product's limit
			r.mu.Lock()
			r.snaps[i] = append([]stormSnap{d}, r.snaps[i]...)
			r.mu.Unlock()
		}
	}
}

// restore restores volume i's newest completed snapshot into the next spare,
// attaches and mounts it, and checks it against i's ledger as of that
// snapshot's window. The spare is then unmounted and stopped.
func (r *stormRun) restore(ctx context.Context, i int) {
	r.mu.Lock()
	snaps := r.snaps[i]
	spare := r.spareNext
	if len(snaps) == 0 || spare >= len(r.s.Spares) {
		r.mu.Unlock()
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
	if o := r.s.attach(ctx, r.node, t, 0, 60*time.Second); o.Result != "ok" {
		fail("attach", o.Result, o.Detail)
		r.stopSpare(ctx, t)
		return
	}
	defer r.stopSpare(ctx, t)
	dev, why := setDeviceOf(ctx, r.node, t.NQN, 5*time.Second)
	if why != "" {
		fail("mount", "unknown", why)
		return
	}
	mnt := path.Join(r.mounts, t.Name)
	// A crash-consistent copy: the mount replays the file system's journal.
	if _, stderr, code, err := r.node.RunRoot(ctx, fmt.Sprintf("mkdir -p %s && mount %s %s", shellQuote(mnt), shellQuote(dev), shellQuote(mnt))); err != nil || code != 0 {
		fail("mount", "unknown", fmt.Sprintf("code %d %s %v", code, setFirstLine(stderr), err))
		return
	}
	defer r.node.RunRoot(ctx, "umount "+shellQuote(mnt))
	vout, verr, vcode, err := r.node.RunRoot(ctx, fmt.Sprintf("%s verify --dir %s --ledger %s --invoke %d --complete %d", shellQuote(r.guestBin),
		shellQuote(mnt), shellQuote(path.Join(r.ledgers, src.Name+".jsonl")), snap.Invoke, snap.Complete))
	o := guestVerifyOutcome(vout, verr, vcode, err)
	e.Result, e.Detail = o.Result, o.Detail
	if o.Result != "ok" {
		e.Step = "verify"
	}
	r.record(e)
}

// stopSpare disconnects and stops a spare's holder (its volume stays: a
// deleted name cannot be created again, and the spares are the run's own).
func (r *stormRun) stopSpare(ctx context.Context, t *vsVolume) {
	_ = setNvmeDisconnect(ctx, r.node, t.NQN)
	if t.PID != "" {
		if stopPID(ctx, r.node, t.PID, "TERM", 15*time.Second) != "" {
			_ = stopPID(ctx, r.node, t.PID, "KILL", 10*time.Second)
		}
	}
}

// restartMaster stops the master (TERM, then KILL) and starts it again with
// the master_* params, through v3_start_blockmaster.
func (r *stormRun) restartMaster(ctx context.Context, n int) {
	e := stormEvent{Kind: "master_restart", Invoke: time.Now().UnixNano()}
	if r.masterPID != "" {
		if why := stopPID(ctx, r.node, r.masterPID, "TERM", 30*time.Second); why != "" {
			if why = stopPID(ctx, r.node, r.masterPID, "KILL", 10*time.Second); why != "" {
				e.Result, e.Detail = "unknown", "stop: "+why
				r.record(e)
				return
			}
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
		e.Result, e.Detail = "unknown", err.Error()
	} else {
		r.masterPID, e.Result, e.Detail = res["value"], "ok", "pid "+res["value"]
	}
	r.record(e)
}

// v3VsStorm runs the storm for duration_seconds.
//
// Required: duration_seconds, inflight (snapshots in flight, >= 1),
// guest_bin, ledger_dir (the guests' ledgers), restore_mount_root,
// events (the event record's path on the host; appended).
// Optional: start_after_seconds (0: the guests' idle baseline before the
// storm; duration_seconds counts from the start), seed (1), keep (6:
// completed snapshots kept per volume),
// restore_every_seconds (60; 0: no restores; one at a time, into the set's
// spares in order), master_restart_seconds (900; 0: none), master_pid (the
// running master's pid), master_bin, master_listen, master_authority_dir,
// master_lifecycle_store, master_cluster_spec, master_expected_slots,
// master_extra_args, master_log_path, master_ready_timeout (passed to
// v3_start_blockmaster). The new master's pid is saved as <save_as>_master_pid.
//
// It fails when a restore does not hold what its source acknowledged
// before the snapshot (refused); every other outcome is counted and recorded
// (<save_as>_<kind>_<result>), for the checkers.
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
		snaps: map[int][]stormSnap{}, counts: map[string]int{}, masterPID: requireParam(act, actx, "master_pid")}
	if secs <= 0 || inflight < 1 || r.guestBin == "" || r.ledgers == "" || r.mounts == "" || r.eventsAt == "" {
		return nil, errors.New("v3_vs_storm: duration_seconds, inflight (>= 1), guest_bin, ledger_dir, restore_mount_root and events are required")
	}
	restoreEvery := time.Duration(actions.ParseInt(optionalParam(act, "restore_every_seconds"), 60)) * time.Second
	restartEvery := time.Duration(actions.ParseInt(optionalParam(act, "master_restart_seconds"), 900)) * time.Second
	if restartEvery > 0 && optionalParam(act, "master_bin") == "" {
		return nil, errors.New("v3_vs_storm: master restarts need master_bin and the other master_* params")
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
				r.snapshot(ctx, i, n) // ctx: a started snapshot completes past the end
				pick.done(i)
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
		if len(have) > 0 {
			sort.Ints(have)
			r.restore(ctx, have[restorer.Intn(len(have))])
		}
	})
	periodic(restartEvery, func(n int) { r.restartMaster(ctx, n) })
	periodic(30*time.Second, func(int) {
		if err := r.flush(ctx); err != nil {
			actx.Log("  v3_vs_storm: %v", err)
		}
	})
	wg.Wait()
	flushErr := r.flush(ctx)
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
		actx.Vars[act.SaveAs+"_master_pid"] = r.masterPID
	}
	out["value"] = strconv.Itoa(r.counts["snapshot/ok"])
	actx.Log("  v3_vs_storm: %v", r.counts)
	if flushErr != nil {
		return out, fmt.Errorf("v3_vs_storm: %w", flushErr)
	}
	if refused > 0 {
		return out, fmt.Errorf("v3_vs_storm: %d restore(s) do not hold what their source acknowledged before the snapshot (events %s)", refused, r.eventsAt)
	}
	return out, nil
}

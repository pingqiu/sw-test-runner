package v3block

// Operations for a volume at its full size: a journaled bulk load and its read-back, a holder restart before the
// volume's first cut, and a status sampler for a cut's attempts. The bulk load uses stage2io (built against the
// product tree from packs/v3block/stage2io, like v3ctl) on the kernel's block device of the volume.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

func (e opEnv) stage2io() string { return e.bin + "/stage2io" }

var (
	loadModes = map[string]string{"write": "load", "verify": "load_verify", "zero": "load_zero"}
	lbaSpecRe = regexp.MustCompile(`^[0-9:,-]{1,256}$`)
	absPathRe = regexp.MustCompile(`^/[A-Za-z0-9_./-]{1,255}$`)
	// the tool's own summary lines: WRITE acked=N failed=N ..., VERIFY journaled=N ok=N mismatched=N read_errors=N,
	// ZERO checked=N zero=N nonzero_or_error=N
	loadSummary = map[string]*regexp.Regexp{
		"write":  regexp.MustCompile(`(?m)^WRITE acked=([0-9]+) failed=([0-9]+) `),
		"verify": regexp.MustCompile(`(?m)^VERIFY journaled=([0-9]+) ok=([0-9]+) mismatched=([0-9]+) read_errors=([0-9]+)$`),
		"zero":   regexp.MustCompile(`(?m)^ZERO checked=([0-9]+) zero=([0-9]+) nonzero_or_error=([0-9]+)$`),
	}
)

// countLBAs is the number of distinct LBAs of a stage2io SPEC (N, A-B inclusive, stride:FROM:STEP:COUNT, comma
// separated), or an error for a spec stage2io would refuse; a load is bound to it. Ranges and single LBAs are counted
// as merged intervals (no per-LBA memory at a full volume's size); strides are expanded (each bounded to 2^28).
func countLBAs(spec string) (int, error) {
	type span struct{ lo, hi uint64 }
	var spans []span
	for _, part := range strings.Split(spec, ",") {
		switch {
		case strings.HasPrefix(part, "stride:"):
			f := strings.Split(part, ":")
			if len(f) != 4 {
				return 0, fmt.Errorf("lbas %q", part)
			}
			from, e1 := strconv.ParseUint(f[1], 10, 64)
			step, e2 := strconv.ParseUint(f[2], 10, 64)
			n, e3 := strconv.ParseUint(f[3], 10, 64)
			if e1 != nil || e2 != nil || e3 != nil || step == 0 || n == 0 || n > 1<<28 {
				return 0, fmt.Errorf("lbas %q", part)
			}
			for i := uint64(0); i < n; i++ {
				spans = append(spans, span{from + i*step, from + i*step})
			}
		case strings.Contains(part, "-"):
			a, bs, _ := strings.Cut(part, "-")
			lo, e1 := strconv.ParseUint(a, 10, 64)
			hi, e2 := strconv.ParseUint(bs, 10, 64)
			if e1 != nil || e2 != nil || hi < lo || hi-lo >= 1<<32 {
				return 0, fmt.Errorf("lbas %q", part)
			}
			spans = append(spans, span{lo, hi})
		default:
			l, err := strconv.ParseUint(part, 10, 64)
			if err != nil {
				return 0, fmt.Errorf("lbas %q", part)
			}
			spans = append(spans, span{l, l})
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].lo < spans[j].lo })
	total, cur := uint64(0), spans[0]
	for _, s := range spans[1:] {
		if s.lo <= cur.hi+1 {
			cur.hi = max(cur.hi, s.hi)
			continue
		}
		total += cur.hi - cur.lo + 1
		cur = s
	}
	total += cur.hi - cur.lo + 1
	return int(total), nil
}

type loadSpec struct {
	mode, lbas, journal string
	seed, gen           uint64
	flush               int
	bound               time.Duration
	expect              int // the blocks the load covers: write and zero from lbas, verify from expect_blocks
}

// v3OpLoad writes, verifies or zero-checks a range of the volume's blocks through its kernel block device with
// stage2io, one operation in the history (verbs load, load_verify, load_zero). A block is journaled only after
// the flush that covers it; the journal is the load's read-back evidence: load_verify reads every journaled
// block and compares its sha256. Params: mode (write|verify|zero), lbas (stage2io's SPEC; write and zero),
// journal (an absolute path on the node; write and verify), seed, gen, flush_every, timeout_seconds (default 7200).
// A read-back that differs is recorded as the device answered (outcome ok, with the counts) and fails the step.
func v3OpLoad(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, v, err := opBegin(actx, act, "v3_op_load")
	if err != nil {
		return nil, err
	}
	s, args, err := parseLoad(act, actx)
	if err != nil {
		return nil, err
	}
	checkFailed := ""
	out, err := record(actx, e, loadModes[s.mode], v.Name, args, func() (string, map[string]any) {
		r, res, failed := e.runLoad(ctx, node, v, s)
		checkFailed = failed
		return r, res
	})
	if err == nil && checkFailed != "" {
		return out, fmt.Errorf("v3_op_load %s %s: %s", s.mode, v.Name, checkFailed)
	}
	return out, err
}

func parseLoad(act tr.Action, actx *tr.ActionContext) (loadSpec, map[string]any, error) {
	s := loadSpec{mode: requireParam(act, actx, "mode"), lbas: optionalParam(act, "lbas")}
	if _, ok := loadModes[s.mode]; !ok {
		return s, nil, errors.New("v3_op_load: mode write, verify or zero")
	}
	if s.mode != "zero" {
		s.journal = opParam(act, actx, "journal")
	}
	if s.mode != "verify" && !lbaSpecRe.MatchString(s.lbas) {
		return s, nil, errors.New("v3_op_load: lbas (N, A-B, stride:FROM:STEP:COUNT, comma separated) is required for write and zero")
	}
	if s.mode != "zero" && !absPathRe.MatchString(s.journal) {
		return s, nil, errors.New("v3_op_load: journal (an absolute path) is required for write and verify")
	}
	if s.mode == "verify" {
		s.expect = actions.ParseInt(optionalParam(act, "expect_blocks"), 0)
		if s.expect < 1 {
			return s, nil, errors.New("v3_op_load: expect_blocks (the blocks the journal must cover) is required for verify")
		}
	} else {
		n, err := countLBAs(s.lbas)
		if err != nil {
			return s, nil, fmt.Errorf("v3_op_load: %w", err)
		}
		s.expect = n
	}
	s.seed = uint64(actions.ParseInt(optionalParam(act, "seed"), 7))
	s.gen = uint64(actions.ParseInt(optionalParam(act, "gen"), 1))
	s.flush = actions.ParseInt(optionalParam(act, "flush_every"), 64)
	s.bound = time.Duration(actions.ParseInt(optionalParam(act, "timeout_seconds"), 7200)) * time.Second
	if s.flush < 1 || s.bound <= 0 {
		return s, nil, errors.New("v3_op_load: flush_every and timeout_seconds must be positive")
	}
	args := map[string]any{"mode": s.mode, "blocks": s.expect}
	switch s.mode {
	case "write":
		args["lbas"], args["journal"], args["seed"], args["gen"], args["flush_every"] = s.lbas, s.journal, s.seed, s.gen, s.flush
	case "verify":
		args["journal"] = s.journal
	case "zero":
		args["lbas"] = s.lbas
	}
	return s, args, nil
}

// loadCommand is stage2io's command line on the device dev.
func (e opEnv) loadCommand(s loadSpec, dev string) string {
	cmd := []string{shellQuote(e.stage2io()), s.mode, "-dev", shellQuote(dev)}
	switch s.mode {
	case "write":
		cmd = append(cmd, "-journal", shellQuote(s.journal), "-seed", strconv.FormatUint(s.seed, 10),
			"-gen", strconv.FormatUint(s.gen, 10), "-lbas", shellQuote(s.lbas), "-flush-every", strconv.Itoa(s.flush))
	case "verify":
		cmd = append(cmd, "-journal", shellQuote(s.journal), "-expect", strconv.Itoa(s.expect))
	case "zero":
		cmd = append(cmd, "-lbas", shellQuote(s.lbas))
	}
	return strings.Join(cmd, " ")
}

// runLoad runs stage2io on the volume's kernel block device. Its outcome: ok when stage2io exits 0; ok with the
// check's finding (third value) when it exits 1 (the device answered, and its data is not the journaled data, or
// not zero); unknown for every other exit (usage, the device, the bound): the runner's environment, not the product.
func (e opEnv) runLoad(ctx context.Context, node runner, v *opVolume, s loadSpec) (string, map[string]any, string) {
	dev, why := deviceOf(ctx, node, v.NQN, 5*time.Second)
	if why != "" {
		r, res := fail(why)
		return r, res, ""
	}
	lctx, cancel := context.WithTimeout(ctx, s.bound)
	defer cancel()
	t0 := time.Now()
	stdout, stderr, code, err := node.RunRoot(lctx, e.loadCommand(s, dev))
	res := map[string]any{"device": dev, "exit": code, "seconds": time.Since(t0).Seconds(), "summary": firstLines(stdout, 3)}
	covered, summaryWhy := summaryCovers(s, stdout)
	if s.mode != "zero" {
		if sum, _, c, _ := node.Run(ctx, "sha256sum "+shellQuote(s.journal)+" | cut -c1-64"); c == 0 {
			res["journal_sha256"] = strings.TrimSpace(sum)
		}
	}
	switch {
	case err != nil:
		res["detail"] = err.Error()
		return tr.OutcomeUnknown, res, ""
	case code == 0 && covered:
		return tr.OutcomeOK, res, ""
	case code == 0:
		// exit 0 without a summary that covers the whole load is not a load of the volume
		res["detail"] = summaryWhy
		return tr.OutcomeUnknown, res, ""
	case code == 1:
		res["detail"] = firstLine(stdout)
		return tr.OutcomeOK, res, firstLine(stdout)
	default:
		res["detail"] = firstLine(stderr + " " + stdout)
		return tr.OutcomeUnknown, res, ""
	}
}

// summaryCovers checks the tool's own summary against the load: every block acked (write), journaled, read back
// equal and none unread (verify), checked and zero (zero).
func summaryCovers(s loadSpec, stdout string) (bool, string) {
	m := loadSummary[s.mode].FindStringSubmatch(stdout)
	if m == nil {
		return false, "no " + strings.ToUpper(s.mode) + " summary from stage2io"
	}
	n := make([]int, len(m)-1)
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	ok := false
	switch s.mode {
	case "write":
		ok = n[0] == s.expect && n[1] == 0
	case "verify":
		ok = n[0] == s.expect && n[1] == s.expect && n[2] == 0 && n[3] == 0
	case "zero":
		ok = n[0] == s.expect && n[1] == s.expect && n[2] == 0
	}
	if !ok {
		return false, fmt.Sprintf("summary %q does not cover the load of %d blocks", m[0], s.expect)
	}
	return true, ""
}

// cutCounters is Chunk.Stats of GET /status/durable: whether any cut of this holder process has published.
type cutCounters struct {
	CutsOK          *uint64 `json:"CutsOK"`
	CutSeq          *uint64 `json:"CutSeq"`
	KnownZeroChunks uint64  `json:"KnownZeroChunks"`
	DirtyChunks     int     `json:"DirtyChunks"`
	StagedChunks    uint64  `json:"StagedChunks"`
}

func readCutCounters(ctx context.Context, node runner, statusAddr, vol string) (cutCounters, error) {
	stdout, _, code, err := node.Run(ctx, fmt.Sprintf("curl -s -m 3 %s", shellQuote("http://"+statusAddr+"/status/durable?volume="+vol)))
	if err != nil || code != 0 {
		return cutCounters{}, fmt.Errorf("status/durable: exit %d %v", code, err)
	}
	var d struct {
		Volumes []struct {
			VolumeID string `json:"VolumeID"`
			Chunk    *struct {
				Stats cutCounters `json:"Stats"`
			} `json:"Chunk"`
		} `json:"Volumes"`
	}
	if err := json.Unmarshal([]byte(stdout), &d); err != nil {
		return cutCounters{}, fmt.Errorf("status/durable: %v", err)
	}
	if len(d.Volumes) != 1 || d.Volumes[0].VolumeID != vol {
		return cutCounters{}, fmt.Errorf("status/durable: the answer is not for volume %s", vol)
	}
	if d.Volumes[0].Chunk == nil || d.Volumes[0].Chunk.Stats.CutsOK == nil || d.Volumes[0].Chunk.Stats.CutSeq == nil {
		return cutCounters{}, errors.New("status/durable: no chunk counters for the volume")
	}
	return d.Volumes[0].Chunk.Stats, nil
}

// beforeFirstCut reads the holder's cut counters and refuses unless no cut of it has published.
func beforeFirstCut(ctx context.Context, node runner, v *opVolume) (cutCounters, error) {
	c, err := readCutCounters(ctx, node, v.Hosts[v.Cur].Status, v.Name)
	if err != nil {
		return c, err
	}
	if *c.CutsOK != 0 || *c.CutSeq != 0 {
		return c, fmt.Errorf("%s has published a cut (CutsOK=%d CutSeq=%d): not a restart before the first cut", v.Name, *c.CutsOK, *c.CutSeq)
	}
	return c, nil
}

// v3OpRestartBeforeCut kills the volume's holder (SIGKILL) and starts it again on the same host BEFORE the volume's
// first cut has published, recorded as one operation (verb restart_before_cut, HolderInterface.Start). Its
// precondition is read from the holder before the kill: Chunk.Stats CutsOK = 0 and CutSeq = 0. A holder that has
// published a cut refuses the step as a RUNNER failure (the scenario did not reach the state it names): nothing is
// killed. The counters before the kill are recorded (KnownZeroChunks, DirtyChunks, StagedChunks); the start is the
// attach's (startHolder: its own listeners, an epoch above the recorded one, the kernel host reconnected).
// Params: blocks, ready_seconds (default 120).
func v3OpRestartBeforeCut(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, v, err := opBegin(actx, act, "v3_op_restart_before_cut")
	if err != nil {
		return nil, err
	}
	c, err := beforeFirstCut(ctx, node, v)
	if err != nil {
		return nil, fmt.Errorf("v3_op_restart_before_cut: %w", err)
	}
	h := v.Hosts[v.Cur]
	blocks := uint64(actions.ParseInt(optionalParam(act, "blocks"), 4096))
	bound := time.Duration(actions.ParseInt(optionalParam(act, "ready_seconds"), 120)) * time.Second
	defer saveVolume(actx, v)
	args := map[string]any{"server": h.Server, "min_epoch": v.Epoch, "known_zero_chunks": c.KnownZeroChunks,
		"dirty_chunks": c.DirtyChunks, "staged_chunks": c.StagedChunks}
	out, err := record(actx, e, "restart_before_cut", v.Name, args, func() (string, map[string]any) {
		return e.killAndStart(ctx, node, v, h, blocks, bound)
	})
	return restartOutcome(out, err, "restart_before_cut", v.Name)
}

// killAndStart disconnects the kernel host, SIGKILLs the recorded holder by its identity (pid and start time,
// compared in the signalling command: killOwned), waits by that identity until it is gone, and starts it again
// (startHolder, whose launch records itself before it becomes the holder). A recorded holder that is not running is
// not restarted: the step's state is not the one it names.
func (e opEnv) killAndStart(ctx context.Context, node runner, v *opVolume, h vsHost, blocks uint64, bound time.Duration) (string, map[string]any) {
	if procState(ctx, node, v.PID, v.PIDStart) != procRunning {
		return fail("the recorded holder (pid " + v.PID + ") is not running: nothing to restart")
	}
	if why := nvmeDisconnect(ctx, node, v.NQN); why != "" {
		return fail("disconnect: " + why)
	}
	t0 := time.Now()
	if why := killOwned(ctx, node, v.PID, v.PIDStart, "KILL"); why != "" {
		return fail("kill: " + why)
	}
	if why := waitGone(ctx, node, v.PID, v.PIDStart, 30*time.Second); why != "" {
		return fail("kill: " + why)
	}
	v.PID, v.PIDStart = "", ""
	r, res := e.startHolderAt(ctx, node, v, h, blocks, bound, true)
	res["restart_seconds"] = time.Since(t0).Seconds()
	return r, res
}

// restartOutcome fails the step unless the recorded restart answered ok: the steps after a restart need the holder
// serving and the kernel host connected, so a restart that did not complete is not continued from.
func restartOutcome(out map[string]string, err error, verb, vol string) (map[string]string, error) {
	if err == nil && out["value"] != tr.OutcomeOK {
		return out, fmt.Errorf("v3_op_%s %s: the restart answered %s (its history record holds why)", verb, vol, out["value"])
	}
	return out, err
}

// v3SampleCut starts or stops a sampler of the volume's GET /status/durable on its node: one JSON line every
// interval_seconds (default 2) of Chunk.CurrentCut, the Chunk.Stats cut counters and the last cut's guest write
// pause record (LastCut: BarrierPauseNs, SyncNs, PauseCandidateOps, CandidateVisits), appended to out (an absolute
// path), the input of checkers/cut_attempts.py. It is not a product operation (no history record). The sampler
// bounds itself (sampleLoop), so a run that dies leaves no sampler behind.
// Params: mode (start|stop), out, interval_seconds, max_seconds (default 14400); with mode stop, after: stop when
// the cut was a stop: its holder exits, so no terminal sample can exist, and the sampler is stopped only once the
// holder the stop recorded is proven gone (by its identity; an unreadable check is not gone). The stop's terminal
// evidence is then the HEAD read after it (checkers/cut_attempts.py --stop).
func v3SampleCut(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, _, v, err := opBegin(actx, act, "v3_sample_cut")
	if err != nil {
		return nil, err
	}
	out := opParam(act, actx, "out")
	if !absPathRe.MatchString(out) {
		return nil, errors.New("v3_sample_cut: out (an absolute path) is required")
	}
	e := opEnv{ownScript: opParam(act, actx, "own_script"), work: opParam(act, actx, "work"), owner: opParam(act, actx, "owner")}
	key := "v3sample_" + v.Name
	switch requireParam(act, actx, "mode") {
	case "stop":
		pid, start, _ := strings.Cut(actx.Vars[key], " ")
		every := actions.ParseInt(optionalParam(act, "interval_seconds"), 2)
		switch after := optionalParam(act, "after"); after {
		case "stop":
			if why := holderProvenGone(ctx, node, v); why != "" {
				_ = killOwnedGroup(ctx, node, pid, start, "KILL")
				return nil, fmt.Errorf("v3_sample_cut: stop after a stop: %s", why)
			}
			actx.Log("  v3_sample_cut(%s): the stopped holder %s is proven gone: no terminal sample is awaited", v.Name, v.GonePID)
		case "":
			if why := awaitSample(ctx, node, out, float64(time.Now().UnixNano())/1e9, time.Duration(3*every+10)*time.Second); why != "" {
				_ = killOwnedGroup(ctx, node, pid, start, "KILL")
				return nil, fmt.Errorf("v3_sample_cut: stop: no terminal sample: %s", why)
			}
		default:
			return nil, fmt.Errorf("v3_sample_cut: after %q: only after: stop is known", after)
		}
		lines, why := stopSampler(ctx, node, out, pid, start, 60*time.Second)
		if why != "" {
			return nil, fmt.Errorf("v3_sample_cut: stop: %s", why)
		}
		delete(actx.Vars, key)
		actx.Log("  v3_sample_cut(%s): stopped and joined, %d samples in %s", v.Name, lines, out)
		return map[string]string{"value": strconv.Itoa(lines)}, nil
	case "start":
		if actx.Vars[key] != "" {
			return nil, fmt.Errorf("v3_sample_cut: a sampler of %s already runs", v.Name)
		}
	default:
		return nil, errors.New("v3_sample_cut: mode start or stop")
	}
	every := actions.ParseInt(optionalParam(act, "interval_seconds"), 2)
	maxS := actions.ParseInt(optionalParam(act, "max_seconds"), 14400)
	if every < 1 || maxS < every {
		return nil, errors.New("v3_sample_cut: interval_seconds >= 1 and max_seconds >= interval_seconds")
	}
	loop := sampleLoop(out, "http://"+v.Hosts[v.Cur].Status+"/status/durable?volume="+v.Name, every, maxS)
	asked := float64(time.Now().UnixNano()) / 1e9
	pid, start, why := startSampler(ctx, node, e, "sampler-"+v.Name, loop, out+".log")
	if why != "" {
		return nil, fmt.Errorf("v3_sample_cut: start: %s", why)
	}
	if why := awaitSample(ctx, node, out, asked, time.Duration(3*every+10)*time.Second); why != "" {
		_ = killOwnedGroup(ctx, node, pid, start, "KILL")
		return nil, fmt.Errorf("v3_sample_cut: start: no first sample: %s", why)
	}
	actx.Vars[key] = pid + " " + start
	actx.Log("  v3_sample_cut(%s): pid %s sampling every %d s into %s (bounded %d s)", v.Name, pid, every, out, maxS)
	return map[string]string{"value": pid}, nil
}

// holderProvenGone: the volume's holder was stopped by v3_op_stop (no holder recorded, the stopped one's identity
// kept) and that identity is gone now, from a check that read /proc successfully: a failed or unreadable check, or
// no recorded stop, is never "gone".
func holderProvenGone(ctx context.Context, node runner, v *opVolume) string {
	if v.PID != "" {
		return "a holder (pid " + v.PID + ") is recorded: the volume was not stopped"
	}
	if v.GonePID == "" || v.GoneStart == "" {
		return "no stopped holder is recorded: nothing proves the holder gone"
	}
	if s := procState(ctx, node, v.GonePID, v.GoneStart); s != procGone {
		return "the stopped holder pid " + v.GonePID + " is " + s + ", not proven gone"
	}
	return ""
}

// startSampler launches the loop owned and adopts the identity its launcher published (startOwned).
func startSampler(ctx context.Context, node runner, e opEnv, name, loop, logPath string) (string, string, string) {
	return e.startOwned(ctx, node, name, "bash -c "+shellQuote(loop), logPath)
}

// stopSampler stops the sampler by its stop file and joins it by its identity within bound; the receipt is the
// number of complete sample lines. A sampler still running at the bound is signalled by identity and the stop fails:
// its output is not complete.
func stopSampler(ctx context.Context, node runner, out, pid, start string, bound time.Duration) (int, string) {
	if pid == "" || start == "" {
		return 0, "no sampler of this run was started"
	}
	if _, _, code, err := node.Run(ctx, "touch "+shellQuote(out+".stop")); err != nil || code != 0 {
		return 0, "the stop file could not be written"
	}
	if why := waitGone(ctx, node, pid, start, bound); why != "" {
		_ = killOwnedGroup(ctx, node, pid, start, "KILL")
		return 0, "the sampler did not stop within " + bound.String() + ": " + why
	}
	stdout, _, code, err := node.Run(ctx, "wc -l < "+shellQuote(out))
	n, perr := strconv.Atoi(strings.TrimSpace(stdout))
	if err != nil || code != 0 || perr != nil || n < 1 {
		return 0, "no sample lines in " + out
	}
	return n, ""
}

// awaitSample waits until the sample file's last line was taken after since (its "t"), within bound.
func awaitSample(ctx context.Context, node runner, out string, since float64, bound time.Duration) string {
	for end := time.Now().Add(bound); ; time.Sleep(250 * time.Millisecond) {
		stdout, _, code, _ := node.Run(ctx, "tail -n 1 "+shellQuote(out)+" 2>/dev/null")
		var r struct {
			T *float64 `json:"t"`
		}
		if code == 0 && json.Unmarshal([]byte(strings.TrimSpace(stdout)), &r) == nil && r.T != nil && *r.T > since {
			return ""
		}
		if time.Now().After(end) {
			return fmt.Sprintf("no sample after %.1f within %s", since, bound)
		}
	}
}

// samplePy reads one /status/durable answer and prints the sample line the checker reads. Beside the counters it
// keeps numbers of the last successful cut's own record (Chunk.Stats.LastCut), read with CutSeq (the cut they
// belong to): BarrierPauseNs (the guest write pause), SyncNs (the device sync inside it), PauseCandidateOps
// (per-candidate operations done in it) and CandidateVisits, and the pre-barrier sync's PreSyncNs, PreSyncRounds,
// TailBytes and TailOverBound, and the barrier's release BarrierReleaseNs (outside the guest pause), as
// {"LastCut": {...}}; a field the status does not give is left out (a build without the bounded pre-barrier sync
// gives no tail, an older build no release), and LastCut too when it gives none of them.
const samplePy = `import json,sys,time,urllib.request
d=json.load(urllib.request.urlopen(sys.argv[1],timeout=3))
c=((d.get("Volumes") or [{}])[0].get("Chunk") or {});s=c.get("Stats") or {}
k=("Hydration","DirtyChunks","StagedChunks","AbsentChunks","KnownZeroChunks","CutsOK","CutsNoop","CutsFailed","CutsAborted","CutsRefused","CutSeq","PendingUnresolved","Reconciling","ReconcileDone","ReconcileTotal")
r={"t":time.time(),"CurrentCut":c.get("CurrentCut")};r.update({x:s.get(x) for x in k})
l=s.get("LastCut");l=l if isinstance(l,dict) else {}
x={f:l[f] for f in ("BarrierPauseNs","SyncNs","PauseCandidateOps","CandidateVisits","PreSyncNs","PreSyncRounds","TailBytes","TailOverBound","BarrierReleaseNs") if f in l}
if x:r["LastCut"]=x
print(json.dumps(r,separators=(",",":")))`

// sampleLoop is the sampler's shell loop: it ends at out+".stop", after maxS seconds, or after 30 failed reads in
// a row (the holder gone).
func sampleLoop(out, url string, every, maxS int) string {
	return fmt.Sprintf(`rm -f %[2]s; end=$(( $(date +%%s) + %[4]d )); miss=0
while [ ! -e %[2]s ] && [ "$(date +%%s)" -lt "$end" ] && [ "$miss" -lt 30 ]; do
  python3 -c %[5]s %[3]s >> %[1]s 2>/dev/null && miss=0 || miss=$((miss + 1)); sleep %[6]d; done`,
		shellQuote(out), shellQuote(out+".stop"), shellQuote(url), maxS, shellQuote(samplePy), every)
}

// v3OpRestart kills the volume's holder by its identity and starts it again (verb restart, HolderInterface.Start),
// whatever cuts it has published: the restart of a volume that has served (a restored target after its read-back).
// Params: blocks, ready_seconds (default 120).
func v3OpRestart(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, v, err := opBegin(actx, act, "v3_op_restart")
	if err != nil {
		return nil, err
	}
	h := v.Hosts[v.Cur]
	blocks := uint64(actions.ParseInt(optionalParam(act, "blocks"), 4096))
	bound := time.Duration(actions.ParseInt(optionalParam(act, "ready_seconds"), 120)) * time.Second
	defer saveVolume(actx, v)
	out, err := record(actx, e, "restart", v.Name, map[string]any{"server": h.Server, "min_epoch": v.Epoch}, func() (string, map[string]any) {
		return e.killAndStart(ctx, node, v, h, blocks, bound)
	})
	return restartOutcome(out, err, "restart", v.Name)
}

// reapTuples stops every process an id file names (a launcher's "pid start", or a recorded child's), by identity:
// TERM, a bounded wait, then KILL and a second wait. Only a proven settlement counts: an id file that does not exist
// names no process; a process proven absent, or a pid proven to name another process (another start time), is
// settled. An id file that exists but cannot be read or does not hold a tuple, an identity that cannot be read, and a
// process still running after KILL all keep custody unresolved: it answers what is unresolved, "" only when nothing is.
func reapTuples(ctx context.Context, node runner, idFiles []string) string {
	idRe := regexp.MustCompile(`^([0-9]+) ([0-9]+)$`)
	var left []string
	for _, f := range idFiles {
		kind, body := observe(ctx, node, readFileCmd(f))
		if kind == "ABSENT" {
			continue
		}
		m := idRe.FindStringSubmatch(strings.TrimSpace(body))
		if kind != "CONTENT" || m == nil {
			left = append(left, f+": its record cannot be read ("+strings.ToLower(kind)+")")
			continue
		}
		if why := settle(ctx, node, m[1], m[2]); why != "" {
			left = append(left, f+": "+why)
		}
	}
	if len(left) > 0 {
		return "custody unresolved: " + strings.Join(left, "; ")
	}
	return ""
}

// readFileCmd reads a file with its outcome tagged, keeping what the file holds apart from what the filesystem said:
// "CONTENT:" and the bytes; "ABSENT:" only for a proven ENOENT ("No such file or directory" under LC_ALL=C);
// "ERROR:" and the reason for every other failure (a component that is not a directory, no permission, I/O).
func readFileCmd(f string) string {
	return fmt.Sprintf(`out=$(LC_ALL=C cat -- %[1]s 2>&1); rc=$?; if [ $rc -eq 0 ]; then printf 'CONTENT:%%s' "$out"; `+
		`elif [ "${out##*: }" = "No such file or directory" ]; then printf 'ABSENT:'; else printf 'ERROR:%%s' "$out"; fi`, shellQuote(f))
}

// listDirCmd lists a directory with its outcome tagged: "LIST:" and one name per line, only after the path is proven
// a directory; "ABSENT:" only for a proven ENOENT; "ERROR:" for an unexpected type or any other failure.
func listDirCmd(d string) string {
	return fmt.Sprintf(`t=$(LC_ALL=C stat -c %%F -- %[1]s 2>&1); rc=$?; `+
		`if [ $rc -ne 0 ]; then if [ "${t##*: }" = "No such file or directory" ]; then printf 'ABSENT:'; else printf 'ERROR:%%s' "$t"; fi; `+
		`elif [ "$t" != directory ]; then printf 'ERROR:not a directory: %%s' "$t"; `+
		`else l=$(LC_ALL=C ls -1A -- %[1]s 2>&1) && printf 'LIST:%%s' "$l" || printf 'ERROR:%%s' "$l"; fi`, shellQuote(d))
}

// observe runs a tagged command and splits its tag from its body; a run that fails, or answers no known tag, is
// "ERROR".
func observe(ctx context.Context, node runner, cmd string) (string, string) {
	out, _, code, err := node.Run(ctx, cmd)
	if err != nil || code != 0 {
		return "ERROR", out
	}
	for _, tag := range []string{"CONTENT", "ABSENT", "LIST", "ERROR"} {
		if rest, ok := strings.CutPrefix(out, tag+":"); ok {
			return tag, rest
		}
	}
	return "ERROR", out
}

// settle ends (pid, start): "" once it is proven gone (absent, or the pid names another process).
func settle(ctx context.Context, node runner, pid, start string) string {
	for _, sig := range []string{"", "TERM", "KILL"} {
		switch procState(ctx, node, pid, start) {
		case procGone:
			return ""
		case procUnreadable:
			return "its identity cannot be read"
		}
		if sig != "" {
			_ = killOwned(ctx, node, pid, start, sig)
			if waitGone(ctx, node, pid, start, 10*time.Second) == "" {
				return ""
			}
		}
	}
	return "still running after TERM and KILL"
}

// reapDirs settles every *.id and *.child.id under dirs. A directory that does not exist holds no records; one that
// exists but cannot be listed leaves custody unresolved.
func reapDirs(ctx context.Context, node runner, dirs []string) (int, string) {
	var files []string
	for _, d := range dirs {
		if !absPathRe.MatchString(d) {
			return 0, fmt.Sprintf("dir %q is not absolute", d)
		}
		kind, body := observe(ctx, node, listDirCmd(d))
		switch kind {
		case "ABSENT":
			continue
		case "LIST":
		default:
			return 0, "the directory " + d + " cannot be listed (" + strings.TrimSpace(body) + "): custody unresolved"
		}
		for _, n := range strings.Split(body, "\n") {
			if n = strings.TrimSpace(n); strings.HasSuffix(n, ".id") {
				files = append(files, d+"/"+n)
			}
		}
	}
	return len(files), reapTuples(ctx, node, files)
}

// v3ReapOwned is the teardown's reaper of what this run's launches recorded (reapDirs): every *.id (a launcher's
// tuple) and *.child.id (a recorded child's) under dirs, stopped by identity. It runs on every path, the failed and
// cancelled ones included, and fails while any custody is unresolved: a disappeared leader, an unreadable record or
// an unreadable identity is never certified as gone. Params: dirs (space separated absolute directories).
func v3ReapOwned(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, err := actions.GetNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("v3_reap_owned: %w", err)
	}
	n, why := reapDirs(ctx, node, strings.Fields(opParam(act, actx, "dirs")))
	if why != "" {
		return nil, fmt.Errorf("v3_reap_owned: %s", why)
	}
	actx.Log("  v3_reap_owned: %d recorded identities, every one proven gone", n)
	return map[string]string{"value": strconv.Itoa(n)}, nil
}

var paceSummary = regexp.MustCompile(`(?m)^PACE ops=([0-9]+) failed=([0-9]+) `)

// paceReceipt is the joined guest load's result: its exit file must say 0 and its own summary must show writes and
// no failure; it answers the acknowledged writes (ops - failed).
func paceReceipt(ctx context.Context, node runner, logPath string) (int, string) {
	exit, _, c1, _ := node.Run(ctx, "cat "+shellQuote(logPath+".exit"))
	out, _, c2, _ := node.Run(ctx, "cat "+shellQuote(logPath+".out"))
	if c1 != 0 || strings.TrimSpace(exit) == "" {
		return 0, "no exit status from the guest load (it did not finish)"
	}
	if c2 != 0 {
		return 0, "no output from the guest load"
	}
	m := paceSummary.FindStringSubmatch(out)
	if m == nil {
		return 0, "no PACE summary from the guest load"
	}
	ops, _ := strconv.Atoi(m[1])
	failed, _ := strconv.Atoi(m[2])
	switch {
	case strings.TrimSpace(exit) != "0":
		return 0, fmt.Sprintf("the guest load exited %s (%d of %d writes failed)", strings.TrimSpace(exit), failed, ops)
	case ops == 0 || failed != 0:
		return 0, fmt.Sprintf("the guest load made %d writes, %d failed", ops, failed)
	}
	return ops - failed, ""
}

// v3Pace starts or stops a light guest write load on the volume's kernel block device while another step runs
// (stage2io pace: one block written and flushed every interval, cycling over lbas, until its stop file). It is not
// journaled with the bulk load: its lbas must lie outside it, and it keeps its own journal (journal) for its own
// read-back. Launched owned and joined like the sampler; the stop requires its exit status 0 and its summary to show
// writes and no failure (paceReceipt), and answers the acknowledged writes. Params: mode (start|stop), lbas, log and
// journal (absolute paths), interval_ms (default 50), max_seconds (default 14400).
func v3Pace(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, _, v, err := opBegin(actx, act, "v3_pace")
	if err != nil {
		return nil, err
	}
	logPath := opParam(act, actx, "log")
	if !absPathRe.MatchString(logPath) {
		return nil, errors.New("v3_pace: log (an absolute path) is required")
	}
	e := opEnv{bin: opParam(act, actx, "bin_dir"), ownScript: opParam(act, actx, "own_script"), work: opParam(act, actx, "work"), owner: opParam(act, actx, "owner")}
	key := "v3pace_" + v.Name
	switch requireParam(act, actx, "mode") {
	case "stop":
		pid, start, _ := strings.Cut(actx.Vars[key], " ")
		if _, why := stopSampler(ctx, node, logPath, pid, start, 60*time.Second); why != "" {
			return nil, fmt.Errorf("v3_pace: stop: %s", why)
		}
		if why := reapTuples(ctx, node, []string{logPath + ".out.id", logPath + ".child.id"}); why != "" {
			return nil, fmt.Errorf("v3_pace: stop: %s", why)
		}
		delete(actx.Vars, key)
		acked, why := paceReceipt(ctx, node, logPath)
		if why != "" {
			return nil, fmt.Errorf("v3_pace: %s (log kept: %s)", why, logPath)
		}
		actx.Log("  v3_pace(%s): stopped and joined, %d acknowledged writes in %s", v.Name, acked, logPath)
		return map[string]string{"value": strconv.Itoa(acked)}, nil
	case "start":
		if actx.Vars[key] != "" {
			return nil, fmt.Errorf("v3_pace: a load on %s already runs", v.Name)
		}
	default:
		return nil, errors.New("v3_pace: mode start or stop")
	}
	lbas := optionalParam(act, "lbas")
	if _, err := countLBAs(lbas); err != nil {
		return nil, fmt.Errorf("v3_pace: %w", err)
	}
	every := actions.ParseInt(optionalParam(act, "interval_ms"), 50)
	maxS := actions.ParseInt(optionalParam(act, "max_seconds"), 14400)
	if every < 1 || maxS < 1 {
		return nil, errors.New("v3_pace: interval_ms and max_seconds must be positive")
	}
	dev, why := deviceOf(ctx, node, v.NQN, 5*time.Second)
	if why != "" {
		return nil, fmt.Errorf("v3_pace: %s", why)
	}
	journal := opParam(act, actx, "journal")
	if !absPathRe.MatchString(journal) {
		return nil, errors.New("v3_pace: journal (an absolute path) is required: the paced writes need their own read-back")
	}
	cmd := fmt.Sprintf("%s pace -dev %s -lbas %s -log %s -journal %s -interval %dms -stop-file %s -max-duration %ds", shellQuote(e.stage2io()),
		shellQuote(dev), shellQuote(lbas), shellQuote(logPath), shellQuote(journal), every, shellQuote(logPath+".stop"), maxS)
	// not exec'd: the owned shell keeps the tool's exit status for the stop's receipt, and records the writer child's
	// own (pid, start) so a teardown can reach it by identity even after the shell is gone (v3_reap_owned)
	// the writer secures its own custody before it runs (ownedExec: recorded, then its own tuple published, then
	// exec), so no writer exists without its record; the shell waits for it and keeps its exit status
	childID := logPath + ".child.id"
	writer := "bash -c " + shellQuote(e.ownedExec("pace-writer-"+v.Name, cmd, childID))
	loop := "rm -f " + shellQuote(logPath+".stop") + " " + shellQuote(logPath+".exit") + " " + shellQuote(childID) + "; " +
		writer + " & c=$!; wait $c; echo $? > " + shellQuote(logPath+".exit")
	pid, start, why := startSampler(ctx, node, e, "pace-"+v.Name, loop, logPath+".out")
	if why != "" {
		return nil, fmt.Errorf("v3_pace: start: %s", why)
	}
	if _, _, why := adoptPublished(ctx, node, childID, ""); why != "" {
		_ = killOwnedGroup(ctx, node, pid, start, "KILL")
		return nil, fmt.Errorf("v3_pace: start: the writer: %s", why)
	}
	actx.Vars[key] = pid + " " + start
	actx.Log("  v3_pace(%s): pid %s writing %s every %d ms", v.Name, pid, lbas, every)
	return map[string]string{"value": pid}, nil
}

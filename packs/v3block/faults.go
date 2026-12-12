package v3block

// Process faults (runner spec S6, M2): kill a daemon the runner started, by
// the identity it recorded when it started it; start it again with the
// command line it ran with; and observe whether the run is healthy again.
//
// The processes are the ones this pack starts and tracks: the blockmaster
// (started through the run's ownership script, m0-own.sh spawn, and found in
// its ledger WORK/owned as "pid start name") and each volume's holder
// (started by v3_op_attach, identified by the volume's PID and PIDStart).
// Identity is (pid, start time), never a pid alone, and never a name or a
// pattern. A restarted process is recorded in the same ledger, so the run's
// teardown stops it like any other.
//
// kill and restart record invoke and complete like every typed operation
// (verb kill / restart, volume ""). Refused means the runner did nothing: an
// unknown process name, a process that is not running (kill) or still running
// (restart), or an identity it could not read. healthy is an observation.

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/declared"
)

const (
	// specOrderVar holds the volume names in v3_op_spec's order:
	// "blockvolume:<i>" is the holder of volume i (from 0).
	specOrderVar = "v3op_volumes"
	// masterVar holds the blockmaster's identity once a fault touched it.
	masterVar = "v3fault_blockmaster"
)

func init() {
	// No model action commits a process fault: like Guest.Read, these name
	// the environment, not a step of the product.
	opIDs["kill"] = "Env.Kill"
	opIDs["restart"] = "Env.Restart"
	// The store fault (actions.json v3_op_fault_apply_store and
	// v3_op_fault_restore_store): a pause of the store process and its
	// continue, the environment's as a kill is.
	opIDs["fault_apply"] = "Env.StorePause"
	opIDs["fault_restore"] = "Env.StoreContinue"
}

// actionOps names the op of a declared fault action that shares its verb
// (fault_apply, fault_restore) with the store fault: T8's network cut of
// host 0 and its uncut (actions.json v3_op_fault_apply_net,
// v3_op_fault_restore_net). The environment's, as a kill is.
var actionOps = map[string]string{
	"v3_op_fault_apply_net":   "Env.NetCut",
	"v3_op_fault_restore_net": "Env.NetUncut",
}

var digits = regexp.MustCompile(`^[0-9]+$`)

// faultProc is one daemon the runner may fault.
type faultProc struct {
	Name       string   `json:"name"`
	PID        string   `json:"pid,omitempty"`
	Start      string   `json:"start,omitempty"`
	KilledPID  string   `json:"killed_pid,omitempty"` // the pid the runner killed, while it is still the recorded one
	Argv       []string `json:"argv,omitempty"`       // that process's command line, read before the kill
	KillSeq    uint64   `json:"kill_seq,omitempty"`
	KillMonoNs int64    `json:"kill_mono_ns,omitempty"`
	Build      string   `json:"build,omitempty"` // the build it runs: product.sha of the build directory its executable matched
	vol        *opVolume
}

// ledgerEntry is one line of the ownership script's ledger.
type ledgerEntry struct{ pid, start, name string }

// ledger reads WORK/owned. An unreadable or malformed ledger is an error,
// never an empty one.
func ledger(ctx context.Context, node runner, work string) ([]ledgerEntry, string) {
	if work == "" {
		return nil, "no work directory configured: no ledger of started processes"
	}
	stdout, stderr, code, err := node.Run(ctx, "cat "+shellQuote(work+"/owned"))
	if err != nil || code != 0 {
		return nil, fmt.Sprintf("ledger unreadable (exit %d): %s", code, firstLine(stderr))
	}
	var out []ledgerEntry
	for _, l := range strings.Split(stdout, "\n") {
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		if len(f) != 3 || !digits.MatchString(f[0]) || !digits.MatchString(f[1]) {
			return nil, "ledger line malformed: " + firstLine(l)
		}
		out = append(out, ledgerEntry{f[0], f[1], f[2]})
	}
	return out, ""
}

func isMasterEntry(name string) bool {
	return name == "blockmaster" || strings.HasPrefix(name, "blockmaster-restart")
}

// latest is the last ledger entry whose name matches.
func latest(entries []ledgerEntry, match func(string) bool) (ledgerEntry, bool) {
	for i := len(entries) - 1; i >= 0; i-- {
		if match(entries[i].name) {
			return entries[i], true
		}
	}
	return ledgerEntry{}, false
}

// resolveProc finds the named process. A reason instead means the runner
// knows no such process: the operation is refused and changes nothing.
func resolveProc(ctx context.Context, actx *tr.ActionContext, node runner, e opEnv, name string) (*faultProc, string) {
	if name == "blockmaster" {
		p := &faultProc{Name: name}
		if raw := actx.Vars[masterVar]; raw != "" {
			if err := json.Unmarshal([]byte(raw), p); err != nil {
				return nil, "blockmaster state: " + err.Error()
			}
			return p, ""
		}
		entries, why := ledger(ctx, node, e.work)
		if why != "" {
			return nil, why
		}
		m, ok := latest(entries, isMasterEntry)
		if !ok {
			return nil, "no blockmaster in the ledger"
		}
		p.PID, p.Start = m.pid, m.start
		return p, ""
	}
	rest, ok := strings.CutPrefix(name, "blockvolume:")
	i, err := strconv.Atoi(rest)
	names := strings.Fields(actx.Vars[specOrderVar])
	if !ok || err != nil || !digits.MatchString(rest) || i >= len(names) {
		return nil, fmt.Sprintf("unknown process %q (blockmaster, or blockvolume:<i> for i below %d)", name, len(names))
	}
	v, err := loadVolume(actx, names[i])
	if err != nil {
		return nil, err.Error()
	}
	p := &faultProc{Name: name, PID: v.PID, Start: v.PIDStart, KilledPID: v.Extra["killed_pid"], vol: v}
	if a := v.Extra["argv"]; a != "" {
		if err := json.Unmarshal([]byte(a), &p.Argv); err != nil {
			return nil, "holder command line: " + err.Error()
		}
	}
	return p, ""
}

// args are a fault's invoke args: the process as asked and, for a holder, the
// volume it resolved to. The record's Volume stays "": a fault touches every
// volume.
func (p *faultProc) args(process string) map[string]any {
	a := map[string]any{"process": process}
	if p != nil && p.vol != nil {
		a["volume"] = p.vol.Name
	}
	return a
}

// save writes the process's state back where resolveProc reads it.
func (p *faultProc) save(actx *tr.ActionContext) {
	if p.vol == nil {
		b, _ := json.Marshal(p)
		actx.Vars[masterVar] = string(b)
		return
	}
	v := p.vol
	v.PID, v.PIDStart = p.PID, p.Start
	if v.Extra == nil {
		v.Extra = map[string]string{}
	}
	delete(v.Extra, "killed_pid")
	delete(v.Extra, "argv")
	if p.KilledPID != "" {
		v.Extra["killed_pid"] = p.KilledPID
		b, _ := json.Marshal(p.Argv)
		v.Extra["argv"] = string(b)
	}
	saveVolume(actx, v)
}

// killCmd: the identity-checked SIGKILL (declared.KillCmd).
func killCmd(proc, pid, start string) string { return declared.KillCmd(proc, pid, start) }

func decodeArgv(b64 string) ([]string, error) { return declared.DecodeArgv(b64) }

// restartMasterOp starts the blockmaster the runner killed with the command
// line it ran with, through the ownership script's spawn (ready when it
// holds its port) and then a master call that answers; then the unit:
// holders that fenced while it was down. A holder's restart is the declared
// v3_op_restart_holder (v3OpRestart hands it there).
func (e opEnv) restartMasterOp(ctx context.Context, actx *tr.ActionContext, node runner, process string, bound time.Duration, stall int, swapDir string, checkDir ...string) (map[string]string, error) {
	p, why := resolveProc(ctx, actx, node, e, process)
	args := p.args(process)
	if swapDir != "" {
		args["swap_bin_dir"] = swapDir
	}
	check := ""
	if len(checkDir) > 0 && checkDir[0] != "" {
		check = checkDir[0]
		args["check_bin_dir"] = check
	}
	out, err := recordBounded(ctx, actx, e, "restart", "", args, func(ctx context.Context) (outcome string, result map[string]any) {
		var witness masterAnswer
		if p != nil {
			killSeq, killMonoNs := p.KillSeq, p.KillMonoNs
			defer func() {
				if err := recordMasterOutage(ctx, actx.History, killSeq, killMonoNs, witness, outcome, result); err != nil {
					outcome, result = tr.OutcomeUnknown, map[string]any{"detail": err.Error()}
				}
			}()
		}
		switch {
		case why != "":
			return tr.OutcomeRefused, map[string]any{"detail": why}
		case p.vol != nil:
			return tr.OutcomeRefused, map[string]any{"detail": process + " is a holder: v3_op_restart_holder restarts it, nothing started"}
		case p.PID == "" || p.KilledPID != p.PID:
			return tr.OutcomeRefused, map[string]any{"detail": process + " was not killed by the runner: nothing started"}
		case len(p.Argv) == 0:
			return tr.OutcomeRefused, map[string]any{"detail": "the killed process's command line is unknown: nothing started"}
		}
		switch procState(ctx, node, p.PID, p.Start) {
		case procRunning:
			return tr.OutcomeRefused, map[string]any{"detail": process + " is still running: nothing started"}
		case procUnreadable:
			return tr.OutcomeRefused, map[string]any{"detail": "state of the killed process unreadable: nothing started"}
		}
		return e.restartMaster(ctx, actx, node, p, bound, stall, swapDir, func(answer masterAnswer) {
			witness = answer
		}, check)
	})
	if err == nil && p != nil && p.vol == nil {
		err = e.supervise(ctx, actx, node)
	}
	return out, err
}

// restartMaster relaunches p's recorded command line. With swapDir (a
// binary swap, an upgrade's) argv[0]'s file name comes from that directory,
// and the running executable must hash to that file's SHA256SUMS line
// (declared.ExeHash), else the restart is unknown: the swap is checked by
// the binary's hash, not its path.
//
// The stall watch (r2.562): spawn runs with --stall (seconds; 0 off): when
// the master's own log holds "durable authority reload" and no "listen="
// line that long, spawn writes the stall's facts to WORK/log/NAME.PID.stall
// and sends SIGQUIT to the owned pid, identity-checked, so the master's log
// carries every goroutine's stack (the log stays in the run's bundle). A
// stall file makes the restart unknown, the stall named and recorded as an
// observation (verb stall), whatever spawn answered.
func (e opEnv) restartMaster(ctx context.Context, actx *tr.ActionContext, node runner, p *faultProc, bound time.Duration, stall int, swapDir string, onAnswer func(masterAnswer), checkDir ...string) (string, map[string]any) {
	if e.ownScript == "" || e.work == "" || e.owner == "" {
		return tr.OutcomeRefused, map[string]any{"detail": "no ownership script, work directory or owner configured: nothing started"}
	}
	before, why := ledger(ctx, node, e.work)
	if why != "" {
		return tr.OutcomeRefused, map[string]any{"detail": why + ": nothing started"}
	}
	n := 0
	for _, x := range before {
		if isMasterEntry(x.name) {
			n++
		}
	}
	name := fmt.Sprintf("blockmaster-restart%d", n) // its own log: the killed one's stays
	argv := p.Argv
	if swapDir != "" {
		argv = append([]string{strings.TrimRight(swapDir, "/") + "/" + path.Base(p.Argv[0])}, p.Argv[1:]...)
	}
	// The store format the run asked, against the binary this restart runs
	// (a swapped one included: store_format.go).
	checked, ferr := startStoreFormat(ctx, node, argv[0], runBuilds(actx))
	if ferr != nil {
		return tr.OutcomeRefused, map[string]any{"detail": ferr.Error() + ": nothing started"}
	}
	watch := ""
	if stall > 0 {
		watch = fmt.Sprintf("--stall %d ", stall)
	}
	_, stderr, code, err := node.Run(ctx, fmt.Sprintf("bash %s spawn %s %s %s %s%s -- %s", shellQuote(e.ownScript), shellQuote(e.work), shellQuote(e.owner),
		name, watch, portOf(e.master), strings.Join(quoteAll(argv), " ")))
	// The wall clock just after the spawn: the restarted master holds its
	// port, so its start (when it re-arms every lease: core/authority/
	// authority.go:316-322) is at or before this; the checkers bound a
	// lease expiry across the restart by it (checks.json
	// across_master_restart).
	startedWall := nowFn().UnixNano()
	res := map[string]any{"name": name}
	for k, v := range checked {
		res[k] = v
	}
	// The identity spawn recorded, whatever its exit: it records before it waits.
	after, lwhy := ledger(ctx, node, e.work)
	started, found := latest(after, func(s string) bool { return s == name })
	if found {
		p.PID, p.Start, p.KilledPID, p.Argv = started.pid, started.start, "", nil
		p.KillSeq, p.KillMonoNs = 0, 0
		p.save(actx)
		res["pid"], res["pid_start"] = started.pid, started.start
	}
	if err == nil && code == 0 && found {
		res["started_wall_ns"] = startedWall
	}
	if found && stall > 0 {
		if out, why := e.stallSeen(ctx, actx, node, name, started.pid); out != "" {
			res["detail"] = why
			if err != nil || code != 0 {
				res["detail"] = fmt.Sprintf("%s; spawn exit %d: %s", why, code, firstLine(stderr))
			}
			return out, res
		}
	}
	if err != nil || code != 0 {
		res["detail"] = fmt.Sprintf("spawn exit %d: %s", code, firstLine(stderr))
		if strings.Contains(stderr, "stall not recorded") {
			// spawn saw a stall it could not record: it sent no signal.
			res["detail"] = fmt.Sprintf("stall not recorded: spawn exit %d: %s", code, firstLine(stderr))
		}
		if lwhy == "" && !found {
			return tr.OutcomeRefused, res // spawn refused before starting anything
		}
		return tr.OutcomeUnknown, res
	}
	if !found {
		res["detail"] = "spawn succeeded but the ledger names no " + name + " " + lwhy
		return tr.OutcomeUnknown, res
	}
	dirs := []string{swapDir}
	if len(checkDir) > 0 {
		dirs = append(dirs, checkDir[0])
	}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		got, want, why := declared.ExeHash(ctx, node, p.PID, strings.TrimRight(dir, "/"), argv[0])
		res["exe"], res["exe_sha256"], res["exe_want"] = argv[0], got, want
		if why != "" {
			res["detail"] = "binary swap: " + why
			return tr.OutcomeUnknown, res
		}
	}
	if builds := strings.Fields(opParamVars(actx, "builds")); len(builds) > 0 {
		got, build, dir := declared.ExeBuild(ctx, node, p.PID, builds, argv[0])
		res["exe_sha256"], res["build"], res["build_dir"] = got, build, dir
		if build != "unknown" {
			p.Build = build
		} else {
			p.Build = ""
		}
		p.save(actx)
	}
	vol := firstOf(strings.Fields(actx.Vars[specOrderVar]))
	answer, why := waitMasterServing(ctx, node, e, p, vol, bound, actx.History.Now)
	if why != "" {
		res["detail"], res["code"] = why, "master_answering_unconfirmed"
		return tr.OutcomeUnknown, res
	}
	if onAnswer != nil {
		onAnswer(answer)
	}
	return tr.OutcomeOK, res
}

// stallSeen reads WORK/log/NAME.PID.stall, the stall spawn's watch wrote:
// (outcome, why) unknown with the stall named and recorded as an
// observation (verb stall: its facts and the launch name) when it exists or
// cannot be read; ("", "") only when spawn certainly wrote none: the log
// directory listed and the file not in it. A lookup that cannot list the
// directory or read the file (a permission error, an unsearchable parent)
// is unknown, never "no stall".
func (e opEnv) stallSeen(ctx context.Context, actx *tr.ActionContext, node runner, name, pid string) (string, string) {
	dir, base := e.work+"/log", name+"."+pid+".stall"
	f := dir + "/" + base
	out, stderr, code, err := node.Run(ctx, stallLookupCmd(dir, base))
	facts := killStartFacts(out)
	if err == nil && code == 0 && facts["stall_absent"] == "1" && len(facts) == 1 {
		return "", ""
	}
	rec := map[string]any{"name": name, "file": f}
	for k, v := range facts {
		rec[k] = v
	}
	// The main goroutine's top frames from the SIGQUIT dump in the master's
	// log, so the history holds where it stood (the checker reads them).
	if lg := facts["log"]; lg != "" {
		// An extraction that fails (the log unreadable, the command cut or
		// failed) is recorded as such, never as an empty dump.
		dump, derr, dcode, err := node.Run(ctx, goroutineOneCmd(lg))
		header, frames := parseGoroutineOne(dump)
		rec["dump_header"], rec["dump_frames"] = header, frames
		switch {
		case err != nil || dcode != 0:
			rec["dump_error"] = fmt.Sprintf("the extraction failed (exit %d): %s", dcode, firstLine(derr))
		case strings.Contains(dump, "dump_error=read_failed"):
			rec["dump_error"] = "reading the log " + lg + " failed"
		case strings.Contains(dump, "dump_error="):
			rec["dump_error"] = "the log " + lg + " is unreadable"
		case header == "":
			rec["dump_error"] = "no goroutine 1 in the log " + lg
		}
	}
	why := fmt.Sprintf("stall: blockmaster pid %s logged \"durable authority reload\" and no \"listen=\" for %s ms (bound %s s); state %s, wchan %s; SIGQUIT %s; its goroutine stacks are in %s",
		pid, facts["since_reload_ms"], facts["bound_s"], facts["state"], facts["wchan"], facts["sigquit"], facts["log"])
	if facts["catch_stop"] != "" {
		why += "; a STOP of it recorded by this run's catch " + facts["catch_stop"]
	}
	if facts["sigquit"] == "pending" {
		why += "; the SIGQUIT's result was not recorded (it may have been sent)"
	}
	if err != nil || code != 0 || facts["pid"] == "" {
		rec["unreadable"] = fmt.Sprintf("exit %d: %s", code, firstLine(stderr))
		why = fmt.Sprintf("stall: the stall file %s is unreadable (exit %d): %s", f, code, firstLine(stderr))
		if facts["stall_lookup"] == "unreadable" {
			why = fmt.Sprintf("stall: the stall lookup is unreadable (the log directory %s cannot be listed, or %s cannot be read): not known to be absent", dir, base)
		}
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "stall", Result: rec}); err != nil {
		return tr.OutcomeUnknown, why + "; the stall observation was not recorded: " + err.Error()
	}
	return tr.OutcomeUnknown, why
}

// goroutineOneCmd prints goroutine 1's block of the last SIGQUIT dump in
// log (from its "goroutine 1 [" or "goroutine 1 gp=... [" line, the
// runtime's system traceback form, to the blank line after it), or
// dump_error=unreadable when the log cannot be read, dump_error=read_failed
// when the reader fails (its status is kept, not lost in a pipeline).
func goroutineOneCmd(log string) string {
	return fmt.Sprintf(`if [ -r %[1]s ]; then if d=$(awk '/^goroutine 1( \[| gp=)/{b=""; p=1} p{b=b $0 "\n"} p&&/^$/{p=0; last=b} END{if (p) last=b; printf "%%s", last}' %[1]s); then printf '%%s\n' "$d" | head -60; else echo dump_error=read_failed; fi; else echo dump_error=unreadable; fi`, shellQuote(log))
}

// parseGoroutineOne is goroutine 1's header and its top frames (up to 8,
// "function at file:line") from a Go goroutine dump block.
func parseGoroutineOne(dump string) (string, []string) {
	lines := strings.Split(strings.ReplaceAll(dump, "\r", ""), "\n")
	header, frames := "", []string{}
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if header == "" {
			if strings.HasPrefix(l, "goroutine 1 [") || strings.HasPrefix(l, "goroutine 1 gp=") {
				header = strings.TrimSuffix(l, ":")
			}
			continue
		}
		if l == "" || len(frames) == 8 {
			break
		}
		if strings.HasPrefix(l, "\t") || strings.HasPrefix(l, "created by ") {
			continue
		}
		frame := l
		if i+1 < len(lines) && strings.HasPrefix(lines[i+1], "\t") {
			loc := strings.TrimSpace(lines[i+1])
			if k := strings.Index(loc, " +0x"); k >= 0 {
				loc = loc[:k]
			}
			frame += " at " + loc
		}
		frames = append(frames, frame)
	}
	return header, frames
}

// stallLookupCmd prints the stall file dir/base, or stall_absent=1 only
// when dir lists and base is not in it, else stall_lookup=unreadable.
func stallLookupCmd(dir, base string) string {
	return fmt.Sprintf(`if l=$(ls -1A -- %[1]s 2>/dev/null); then if printf '%%s\n' "$l" | grep -qxF -- %[2]s; then cat -- %[3]s 2>/dev/null || echo stall_lookup=unreadable; else echo stall_absent=1; fi; else echo stall_lookup=unreadable; fi`,
		shellQuote(dir), shellQuote(base), shellQuote(dir+"/"+base))
}

func firstOf(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

// masterAnswers: the master answers a resolve of vol (the call v3_op_attach
// makes) with an answer naming vol, ok or refused. No answer, or one that
// does not confirm the request, is not an answer.
func masterAnswers(ctx context.Context, node runner, e opEnv, vol string) bool {
	return masterResolveAnswers(ctx, node, e, vol, 0)
}

func masterResolveAnswers(ctx context.Context, node runner, e opEnv, vol string, timeout time.Duration) bool {
	if vol == "" {
		return false
	}
	command := e.cliEnv() + fmt.Sprintf("%s resolve --master %s --volume %s", shellQuote(e.v3ctl()), shellQuote(e.master), shellQuote(vol))
	if timeout > 0 {
		command += " --timeout " + shellQuote(timeout.String())
	}
	stdout, _, code, err := node.Run(ctx, command)
	if err != nil {
		return false
	}
	_, r := parseV3ctl(stdout, code, vol)
	return r == tr.OutcomeOK || r == tr.OutcomeRefused
}

// healthCheck is one look. It first places every UNSETTLED volume by
// observation (settle; each placement a "settled" record), then demands:
// the blockmaster runs and answers; every HELD volume serves from a live
// holder (down names processes, not_serving volumes); no holder serves a
// NOT HELD volume (served_not_held); and no volume is in the third state
// (third_state: an UNSETTLED volume observation cannot place). In a run
// with the T8 topology it also answers, per HELD volume, that volume's
// serving observation from the same look (servingObservation), for the
// caller to record with the look.
func (e opEnv) healthCheck(ctx context.Context, actx *tr.ActionContext, node runner) (map[string]any, []tr.HistoryRecord, bool, error) {
	down, notServing, holders := []string{}, []string{}, map[string]any{}
	var looks []tr.HistoryRecord
	thirdState, pending, servedNotHeld := []map[string]any{}, []map[string]any{}, []string{}
	names := strings.Fields(actx.Vars[specOrderVar])
	if p, why := resolveProc(ctx, actx, node, e, "blockmaster"); why != "" || !alive(ctx, node, p.PID, p.Start) {
		down = append(down, "blockmaster")
	}
	answers := masterAnswers(ctx, node, e, firstOf(names))
	for i, n := range names {
		v, err := loadVolume(actx, n)
		if err != nil {
			return nil, nil, false, err
		}
		if v.Extra["intent"] == intentUnsettled {
			state, ev, why := e.settle(ctx, actx, node, v)
			if state == "" {
				// Neither consistent state: pending until the recovery
				// deadline, the third state after it.
				left, err := settleDeadline(v)
				if err != nil {
					return nil, nil, false, err
				}
				if left > 0 {
					pending = append(pending, map[string]any{"volume": n, "why": why, "deadline_in_s": left.Seconds()})
				} else {
					thirdState = append(thirdState, map[string]any{"volume": n, "why": why})
				}
			} else {
				setIntent(v, state)
				if state == intentNotHeld {
					v.PID, v.PIDStart = "", ""
				}
				saveVolume(actx, v)
				if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "settled", Result: map[string]any{"volume": n, "state": state, "evidence": ev}}); err != nil {
					return nil, nil, false, err
				}
			}
		}
		var live map[string]any // the holder named by this look, when read
		switch v.Extra["intent"] {
		case intentHeld:
			if v.PID != "" && !alive(ctx, node, v.PID, v.PIDStart) {
				down = append(down, fmt.Sprintf("blockvolume:%d", i))
			}
			if label := hostLabel(actx, v); label != "" {
				// The status read bracketed by its listener's owner (servingLook).
				from := actx.History.Now()
				st, ok, after, res := servingLook(ctx, hostNode(actx, node, v.Hosts[v.Cur]), v.Hosts[v.Cur].Status, n, label)
				if !ok || !st.serving(n) {
					notServing = append(notServing, n)
				}
				live = after
				looks = append(looks, tr.HistoryRecord{Client: "runner", Verb: servingVerb, Volume: n, FromNs: from, Result: res})
			} else if st, ok := readStatus(ctx, hostNode(actx, node, v.Hosts[v.Cur]), v.Hosts[v.Cur].Status, n); !ok || !st.serving(n) {
				notServing = append(notServing, n)
			}
		case intentNotHeld:
			for _, h := range v.Hosts {
				if st, ok := readStatus(ctx, hostNode(actx, node, h), h.Status, n); ok && st.serving(n) {
					servedNotHeld = append(servedNotHeld, n)
					break
				}
			}
		}
		if v.PID != "" {
			if live == nil {
				live = liveHolder(ctx, hostNode(actx, node, v.Hosts[v.Cur]), v.Hosts[v.Cur].Status)
			}
			holders[n] = live
		}
	}
	healthy := len(down) == 0 && answers && len(notServing) == 0 && len(thirdState) == 0 && len(pending) == 0 && len(servedNotHeld) == 0
	return map[string]any{"healthy": healthy, "down": down, "not_serving": notServing, "master_answers": answers, "holders": holders,
		"third_state": thirdState, "unsettled_pending": pending, "served_not_held": servedNotHeld}, looks, healthy, nil
}

// servingVerb is the verb of a healthy look's per-volume serving
// observation: its own verb, so the readers of the full observation
// (verb observe: HEAD, files, workspace) never take it for one.
const servingVerb = "serving"

// The serving look's typed result (result.look), so no reader takes the
// error text for evidence: lookNamed, a bracketed identity (one process on
// the status listener, the same pid and start before and after the status
// read, and the status read answered); lookNothingListening, both owner
// reads succeeded and found NO process on the status port, before and
// after the status read (a real observation: nothing serves the volume
// there); lookCouldNotLook, anything else (an owner read failed, a
// listener with more than one or an unnamed owner, the owner changed
// across the status read, an owner present but the status read failed):
// it says nothing either way. product/actions.json documents the same
// three values for the observe part's serving read.
//
// A could_not_look answer also names its cause (result.look_reason, set
// only beside could_not_look), so a reader can tell the product's doing
// from the runner's blindness: reasonOwnerChanged, the owner changed
// across the read (a different process, an owner appearing or vanishing,
// or the listed owner gone before its start time was read);
// reasonStatusFailed, the status read failed under a named owner;
// reasonOwnerReadFailed, an owner read itself failed (the listener
// listing, or the owner's /proc entry unreadable); reasonOwnerUnnamed, a
// listener ss lists with no pid (an owner it cannot name);
// reasonOwnerMultiple, two or more NAMED processes on the status port (the
// runner saw them: the product's). NH's V2 keeps the strict failure for
// owner_changed, status_failed and owner_multiple (the product's) and
// takes owner_read_failed and owner_unnamed as coverage (the runner could
// not look): checks.json net_cut look_reason_field and look_runner_blind.
const (
	servingLookField     = "look"
	lookNamed            = "named"
	lookNothingListening = "nothing_listening"
	lookCouldNotLook     = "could_not_look"

	servingLookReasonField = "look_reason"
	reasonOwnerChanged     = "owner_changed"
	reasonStatusFailed     = "status_failed"
	reasonOwnerReadFailed  = "owner_read_failed"
	reasonOwnerUnnamed     = "owner_unnamed"
	reasonOwnerMultiple    = "owner_multiple"
)

// servingObservation is the T8 rules' serving observation of one volume,
// the shape v3_op_observe's serving part records (product/actions.json,
// scripts/holder_serving.py): {host, serving, pid, start, look}, host the
// volume's current host's label (host0 / host1, checks.json net_cut
// host0/host1 under host_field), serving its status answer's serving
// (vsStatus.serving) AND one process named on its status listener
// (liveHolder), pid and start that process's, look lookNamed; with no
// single nameable process, serving false, pid and start null and look
// lookCouldNotLook (NH takes no such record as serving). servingLook
// brackets the identity it is given.
func servingObservation(host string, serving bool, live map[string]any) map[string]any {
	pid, start := live["pid"], live["start"]
	if pid == nil || start == nil {
		return map[string]any{"host": host, "serving": false, "pid": nil, "start": nil, servingLookField: lookCouldNotLook}
	}
	return map[string]any{"host": host, "serving": serving, "pid": pid, "start": start, servingLookField: lookNamed}
}

// servingLook reads one volume's serving observation with its identity
// bracketed: the process on its status listener (listenerOwner) read
// BEFORE and AFTER the status read. The status answer names no process, so
// only the same pid and start on both sides of it tie its serving to that
// process. No process on the port on either side (both reads succeeding):
// look nothing_listening, serving false, no identity. A holder replaced
// between the reads, an owner read that failed or named no single process,
// or a status read that failed under a named owner: look could_not_look
// with its look_reason (the typed cause), serving false with no identity
// and serving_error naming why (the observe part's error field; a human's
// text, never a reader's evidence). It
// answers the status read, the owner after it, and the observation.
func servingLook(ctx context.Context, h runner, statusAddr, vol, label string) (vsStatus, bool, map[string]any, map[string]any) {
	before, kb := listenerOwner(ctx, h, statusAddr)
	st, ok := readStatus(ctx, h, statusAddr, vol)
	after, ka := listenerOwner(ctx, h, statusAddr)
	couldNot := func(reason, why string) map[string]any {
		return map[string]any{"host": label, "serving": false, "pid": nil, "start": nil, servingLookField: lookCouldNotLook,
			servingLookReasonField: reason, "serving_error": why}
	}
	// The reason a side's owner read gives (the other side named one).
	reason := func(k ownerKind) string {
		switch k {
		case ownerReadFailed:
			return reasonOwnerReadFailed
		case ownerUnnamed:
			return reasonOwnerUnnamed
		case ownerMultiple:
			return reasonOwnerMultiple
		}
		return reasonOwnerChanged // none on one side only, or the owner gone
	}
	switch {
	case kb == ownerNone && ka == ownerNone:
		return st, ok, after, map[string]any{"host": label, "serving": false, "pid": nil, "start": nil, servingLookField: lookNothingListening}
	case kb != ownerOne:
		return st, ok, after, couldNot(reason(kb), fmt.Sprintf("the status listener's owner before the status read: %v", before["error"]))
	case ka != ownerOne:
		return st, ok, after, couldNot(reason(ka), fmt.Sprintf("the status listener's owner after the status read: %v", after["error"]))
	case before["pid"] != after["pid"] || before["start"] != after["start"]:
		return st, ok, after, couldNot(reasonOwnerChanged, fmt.Sprintf("the status listener changed owner across the status read: pid %v start %v before, pid %v start %v after",
			before["pid"], before["start"], after["pid"], after["start"]))
	case !ok:
		return st, ok, after, couldNot(reasonStatusFailed, fmt.Sprintf("the status read failed under pid %v start %v", after["pid"], after["start"]))
	}
	return st, ok, after, servingObservation(label, st.serving(vol), after)
}

// v3OpCutLook is the look inside a network cut's fence hold (the random
// run's CutLook): for each HELD volume whose current host is one the cut
// leaves (its label set and not cut_host), its status answer and the
// process on its status listener, recorded as its serving observation
// (servingObservation); and for each held volume whose holder is cut off
// (its current host is cut_host), the same bracketed look asked of each
// host the cut leaves at the volume's status address there, recorded in
// the same shape with host the ASKED host (NH's V3, the one-holder rule:
// a second holder serving a cut-off volume). A volume with no status
// address on a host the cut leaves records nothing for that pair but a
// note (cutLookNoteVerb) naming why; an unsettled volume on the cut host
// (its holder not known) is not asked, a note says so. Nothing else: no supervision, no
// healthy look, no restart, nothing sent to the cut host. It answers
// "observed"; the context bounds it (a volume not reached by then is not
// recorded).
func v3OpCutLook(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	cut := optionalParam(act, "cut_host")
	if cut == "" {
		return nil, fmt.Errorf("v3_op_cut_look: cut_host is required")
	}
	node, _, err := opConfig(actx, act, "v3_op_cut_look")
	if err != nil {
		return nil, err
	}
	if err := cutLook(ctx, actx, node, cut); err != nil {
		return nil, err
	}
	return map[string]string{"value": "observed"}, nil
}

// cutLookNoteVerb is the verb of the cut look's note on what it did not
// ask: a cut-off volume with no status address on a host the cut leaves
// (result {asked_host, holder_host, why}), or an UNSETTLED volume on the
// cut host (result {holder_host, intent: unsettled, why}: its holder is
// not known, so it is not asked). Never a serving observation (no
// host_field, no serving_field), so no checker counts it as one; NH counts
// them in its notes.
const cutLookNoteVerb = "cut_look_note"

// cutLook records the serving observations of v3OpCutLook, per volume in
// the spec's order: a held volume on a host the cut leaves, read on its
// current host; a held volume on the cut host, asked of every host the
// cut leaves (each of its addresses there), or a note per such host where
// it has none; an unsettled volume on the cut host, a note only.
func cutLook(ctx context.Context, actx *tr.ActionContext, node runner, cut string) error {
	var left []string // the hosts the cut leaves: the topology's hosts (hostLabelOf) but cut
	if actx.Vars[cutSpecVar] != "" {
		for _, l := range []string{"host0", "host1"} {
			if l != cut {
				left = append(left, l)
			}
		}
	}
	order := strings.Fields(actx.Vars[specOrderVar])
	vols := make([]*opVolume, 0, len(order))
	for _, n := range order {
		v, err := loadVolume(actx, n)
		if err != nil {
			return err
		}
		vols = append(vols, v)
	}
	look := func(v *opVolume, h vsHost, label string) error {
		from := actx.History.Now()
		_, _, _, res := servingLook(ctx, hostNode(actx, node, h), h.Status, v.Name, label)
		return actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: servingVerb, Volume: v.Name, FromNs: from, Result: res})
	}
	for _, v := range vols {
		if ctx.Err() != nil {
			break
		}
		label := hostLabel(actx, v)
		if label != "" && label == cut && v.Extra["intent"] == intentUnsettled {
			note := map[string]any{"holder_host": label, "intent": intentUnsettled,
				"why": fmt.Sprintf("%s is unsettled on the cut host %s: not asked", v.Name, label)}
			if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: cutLookNoteVerb, Volume: v.Name, Result: note}); err != nil {
				return err
			}
			continue
		}
		if label == "" || v.Extra["intent"] != intentHeld {
			continue
		}
		if label != cut {
			if err := look(v, v.Hosts[v.Cur], label); err != nil {
				return err
			}
			continue
		}
		// Its holder is cut off: ask each host the cut leaves.
		for _, l := range left {
			asked := false
			for i, h := range v.Hosts {
				if i == v.Cur || hostLabelOf(actx, h) != l || h.Status == "" || ctx.Err() != nil {
					continue
				}
				asked = true
				if err := look(v, h, l); err != nil {
					return err
				}
			}
			if !asked && ctx.Err() == nil {
				note := map[string]any{"asked_host": l, "holder_host": label,
					"why": fmt.Sprintf("%s has no status address on %s: not asked", v.Name, l)}
				if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: cutLookNoteVerb, Volume: v.Name, Result: note}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// recordLooks records a look's serving observations, after its healthy
// record.
func recordLooks(actx *tr.ActionContext, looks []tr.HistoryRecord) error {
	for _, r := range looks {
		if err := actx.History.Observe(tr.HistoryObserve, r); err != nil {
			return err
		}
	}
	return nil
}

// liveHolder is the process that holds the volume's status listener now, read
// from the host (the status answer names no pid), not from the runner's
// record: {"pid": n, "start": "<start time>"}, or {"error": why} when no
// single process can be named. A holder restarted behind the runner's back
// shows its own pid and start time here.
func liveHolder(ctx context.Context, node runner, statusAddr string) map[string]any {
	live, _ := listenerOwner(ctx, node, statusAddr)
	return live
}

// ownerKind is what one read of a status listener's owner found.
type ownerKind int

const (
	ownerOne        ownerKind = iota // one process, named with its start time
	ownerNone                        // the listing succeeded: no process on the port
	ownerUnnamed                     // a listener ss lists with no pid (an owner it cannot name)
	ownerMultiple                    // two or more named processes on the port
	ownerReadFailed                  // the listing, or the owner's /proc entry, unreadable
	ownerGone                        // the listed owner was gone when its start time was read
)

// listenerOwner is liveHolder, also answering what the read found
// (ownerKind): nothing listening is a fact (the listing succeeded with no
// process on the port), never a failure to look; a listener ss lists
// without a nameable process is an owner it cannot name, never nothing.
func listenerOwner(ctx context.Context, node runner, statusAddr string) (map[string]any, ownerKind) {
	port := portOf(statusAddr)
	owners, err := listenerPIDs(ctx, node, []string{port})
	if err != nil {
		return map[string]any{"error": "listeners: " + err.Error()}, ownerReadFailed
	}
	var pids []string // one process may list its listener twice (IPv4 and IPv6)
	for _, p := range owners[port] {
		if !contains(pids, p) {
			pids = append(pids, p)
		}
	}
	if len(pids) != 1 || !digits.MatchString(pids[0]) {
		k := ownerMultiple
		switch {
		case len(pids) == 0:
			k = ownerNone
		case slices.ContainsFunc(pids, func(p string) bool { return !digits.MatchString(p) }):
			k = ownerUnnamed
		}
		return map[string]any{"error": fmt.Sprintf("status port :%s held by %v", port, pids)}, k
	}
	start, state := procStart(ctx, node, pids[0])
	switch state {
	case procRunning:
	case procGone:
		return map[string]any{"error": fmt.Sprintf("pid %s: %s", pids[0], state)}, ownerGone
	default:
		return map[string]any{"error": fmt.Sprintf("pid %s: %s", pids[0], state)}, ownerReadFailed
	}
	n, _ := strconv.Atoi(pids[0])
	return map[string]any{"pid": n, "start": start}, ownerOne
}

// healthy writes one healthy observation: the first healthy look within wait,
// or the last look when wait runs out (wait 0: one look).
func (e opEnv) healthy(ctx context.Context, actx *tr.ActionContext, node runner, wait time.Duration) (map[string]string, error) {
	start := time.Now()
	var res map[string]any
	var looks []tr.HistoryRecord
	var ok bool
	var err error
	for attempts := 1; ; attempts++ {
		if err = e.supervise(ctx, actx, node); err != nil {
			return nil, err
		}
		if res, looks, ok, err = e.healthCheck(ctx, actx, node); err != nil {
			return nil, err
		}
		res["attempts"] = attempts
		if ok || time.Since(start) >= wait || !pause(ctx, 500*time.Millisecond) {
			break
		}
	}
	res["elapsed_ms"] = time.Since(start).Milliseconds()
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "healthy", Result: res}); err != nil {
		return nil, err
	}
	if err := recordLooks(actx, looks); err != nil {
		return nil, err
	}
	actx.Log("  v3_op_healthy: %v", res)
	return map[string]string{"value": tr.OutcomeOK, "healthy": strconv.FormatBool(ok)}, nil
}

// The holder's unit. In a deployment the product's systemd unit restarts a
// holder that exits by itself; here the runner plays that unit, with the
// policy read from the product's shipped unit file (unit.go). Every holder is
// launched through a wrapper that keeps the holder's own pid and start time
// as its identity (it is the wrapper's child, not the wrapper) and writes the
// holder's exit status to a per-launch file; the supervision step reads that
// file, never the holder's log.
// holderLaunchCmd starts argv under the unit wrapper and prints the holder's
// pid. The wrapper (its own session) starts the holder with its output in
// logPath, writes its pid to logPath.pid, waits for it and writes
// "<wait status> <unix ns>" to logPath.exit (each file written whole, by a
// rename). A wait status above 128 is a signal (128+n), as the shell reports it.
// (declared.WrapperLaunch, the launcher of every declared process.)
func holderLaunchCmd(argv []string, logPath string) string {
	return declared.WrapperLaunch(argv, logPath)
}

// setLaunch records the running holder's command line and exit-status file.
func setLaunch(v *opVolume, argv []string, logPath string) {
	if v.Extra == nil {
		v.Extra = map[string]string{}
	}
	b, _ := json.Marshal(argv)
	v.Extra["launch_argv"], v.Extra["exit_file"] = string(b), logPath+".exit"
}

// readExit reads a holder's exit file: its wait status and how long ago it
// exited, by the host's clock. why is set when there is no status (yet).
func readExit(ctx context.Context, node runner, file string) (status int, ago time.Duration, why string) {
	status, ago, _, why = readExitStatus(ctx, node, file)
	return
}

func readExitStatus(ctx context.Context, node runner, file string) (status int, ago time.Duration, wall int64, why string) {
	stdout, stderr, code, err := node.Run(ctx, fmt.Sprintf(`if [ -e %[1]s ]; then cat %[1]s || exit 3; else echo none; fi; date +%%s%%N`, shellQuote(file)))
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if err != nil || code != 0 || len(lines) != 2 {
		return 0, 0, 0, fmt.Sprintf("exit file unreadable (exit %d): %s", code, firstLine(stderr))
	}
	if lines[0] == "none" {
		return 0, 0, 0, "no exit status written"
	}
	f := strings.Fields(lines[0])
	now, err1 := strconv.ParseInt(strings.TrimSpace(lines[1]), 10, 64)
	if len(f) != 2 || err1 != nil {
		return 0, 0, 0, "exit file malformed: " + firstLine(lines[0])
	}
	s, err2 := strconv.Atoi(f[0])
	at, err3 := strconv.ParseInt(f[1], 10, 64)
	if err2 != nil || err3 != nil || at <= 0 || now < at {
		return 0, 0, 0, "exit file malformed: " + firstLine(lines[0])
	}
	return s, time.Duration(now - at), at, ""
}

// A volume's intended state has three values, set by the answer of the last
// holder-lifecycle operation on it: HELD when an attach (also the one on a
// move's target) answered ok; NOT HELD when a stop or a move (its hand-over)
// answered ok; UNSETTLED when such an operation answered unknown (an unknown
// stop that did not take effect leaves a serving holder). A refusal changes
// nothing. An UNSETTLED volume is placed by observation at a healthy look
// (settle) and the placement is a "settled" record in the history. A
// restart, by the schedule or the unit, is not a lifecycle operation.
const (
	intentHeld      = "held"
	intentNotHeld   = "not_held"
	intentUnsettled = "unsettled"
)

func setIntent(v *opVolume, intent string) {
	if v.Extra == nil {
		v.Extra = map[string]string{}
	}
	v.Extra["intent"] = intent
}

// lifecycle records a lifecycle operation's answer as the volume's intended
// state: ok sets target, unknown leaves it UNSETTLED, a refusal changes
// nothing. Used as lifecycle(v, target)(record(...)).
func lifecycle(v *opVolume, target string) func(map[string]string, error) (map[string]string, error) {
	return func(out map[string]string, err error) (map[string]string, error) {
		if err == nil {
			switch out["value"] {
			case tr.OutcomeOK:
				setIntent(v, target)
			case tr.OutcomeUnknown:
				setIntent(v, intentUnsettled)
				v.Extra["unsettled_at"] = strconv.FormatInt(nowFn().UnixNano(), 10) // its completion
			}
		}
		return out, err
	}
}

// held: the volume is to be served, so its holder is the unit's to restart
// and healthy demands that it serve.
func held(v *opVolume) bool { return v.Extra["intent"] == intentHeld }

// nowFn is the runner's clock for recovery deadlines (a test sets it).
var nowFn = time.Now

// recoveryTerms are the product's recovery terms (product/checks.json
// recovery, each with its cite): regrant and start_wait.
func recoveryTerms() (regrant, startWait time.Duration, err error) {
	var c struct {
		Recovery []struct {
			Term    string  `json:"term"`
			Seconds float64 `json:"seconds"`
			Cite    string  `json:"cite"`
		} `json:"recovery"`
	}
	if err := json.Unmarshal(checksJSON, &c); err != nil {
		return 0, 0, err
	}
	for _, r := range c.Recovery {
		d := time.Duration(r.Seconds * float64(time.Second))
		if r.Cite == "" || d <= 0 {
			continue
		}
		switch r.Term {
		case "regrant":
			regrant = d
		case "start_wait":
			startWait = d
		}
	}
	if regrant == 0 || startWait == 0 {
		return 0, 0, fmt.Errorf("product/checks.json states no cited recovery regrant and start_wait")
	}
	return regrant, startWait, nil
}

// settleDeadline is how long an UNSETTLED volume may stay in neither
// consistent state: until its lifecycle operation's completion + regrant +
// start_wait, or, when a kill of its holder completed before that,
// max(kill completion + regrant, operation completion) + start_wait (the
// checker's C6 formula). Negative or zero: past the deadline.
func settleDeadline(v *opVolume) (time.Duration, error) {
	regrant, startWait, err := recoveryTerms()
	if err != nil {
		return 0, err
	}
	end, err := strconv.ParseInt(v.Extra["unsettled_at"], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("volume %s is unsettled with no completion time", v.Name)
	}
	base := time.Unix(0, end).Add(regrant)
	if k, kerr := strconv.ParseInt(v.Extra["killed_at"], 10, 64); kerr == nil && k <= end {
		base = time.Unix(0, k).Add(regrant)
		if e := time.Unix(0, end); e.After(base) {
			base = e
		}
	}
	return base.Add(startWait).Sub(nowFn()), nil
}

// wsLeaseState reads `ops workspace show`: the lease state ("granted",
// "revoking", "expired", "none") and the recorded ACK ("none" or the ack).
func wsLeaseState(out string) (lease, ack string) {
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if s, ok := strings.CutPrefix(l, "lease state: "); ok {
			lease = s
		}
		if s, ok := strings.CutPrefix(l, "recorded ACK: "); ok {
			ack = s
		}
	}
	return lease, ack
}

// settle places an UNSETTLED volume by observation: its recorded holder
// still runs and serves it from its own status listener (the operation did
// not take effect): HELD; the holder is gone and the master's workspace
// shows the lease revoked, acknowledged or lapsed: NOT HELD. Anything else
// is the third state, and why says which.
func (e opEnv) settle(ctx context.Context, actx *tr.ActionContext, node runner, v *opVolume) (state string, evidence map[string]any, why string) {
	h := v.Hosts[v.Cur]
	// The holder's pid and its status are read on its host (one node); the
	// workspace show below is the master's and stays on node.
	hn := hostNode(actx, node, h)
	if v.PID != "" {
		switch procState(ctx, hn, v.PID, v.PIDStart) {
		case procRunning:
			st, ok := readStatus(ctx, hn, h.Status, v.Name)
			live := liveHolder(ctx, hn, h.Status)
			if ok && st.serving(v.Name) && fmt.Sprint(live["pid"]) == v.PID && live["start"] == v.PIDStart {
				return intentHeld, map[string]any{"pid": v.PID, "start": v.PIDStart, "epoch": st.Epoch, "serving": true}, ""
			}
			return "", nil, fmt.Sprintf("holder pid %s alive but not serving from its own status listener", v.PID)
		case procUnreadable:
			return "", nil, fmt.Sprintf("holder pid %s: state unreadable", v.PID)
		}
	}
	out, _, code, err := e.workspace(ctx, node, v.Name, "show")
	if err != nil || code != 0 {
		return "", nil, fmt.Sprintf("holder gone; workspace show exit %d", code)
	}
	lease, ack := wsLeaseState(out)
	ev := map[string]any{"holder_gone": v.PID, "lease": lease, "ack": ack}
	switch {
	case lease == "":
		return "", nil, "holder gone; workspace show names no lease state"
	case lease == "revoking" || lease == "expired" || lease == "none" || (ack != "" && ack != "none"):
		return intentNotHeld, ev, ""
	}
	return "", nil, fmt.Sprintf("holder gone; workspace lease still %s, no ACK", lease)
}

// supervise is the unit: every held volume whose holder (not one the runner
// killed) exited by itself with a restartable status is launched again with
// its recorded command line, RestartSec after the exit. As the unit does,
// each due holder is relaunched at its own exit + RestartSec, concurrently
// with the others: a serial relaunch would make the last of N holders that
// exited together late by N launch times, and that lateness would be the
// runner's, not the product's. Each relaunch is an observe record
// "unit_restart" carrying, on the history's clock (ns), exit_ts (the exit:
// the look's time minus the exit's age on the host's clock, an upper-bound
// estimate from one remote age sample, not an exact event time across the
// two clocks). A separate exit bound uses the last verified live
// non-zombie observation and the later gone observation of the same
// PID/start pair; with no live observation, it is explicitly unbounded.
// due_ts is exit_ts + RestartSec and launch_ts is when the launch
// command was dispatched: after its session permit and the launch's
// preparation, so a delay there is the runner's and shows as launch_ts -
// due_ts. The optional product reason is read from its last-exit file,
// bound to the old incarnation, before the relaunch. Every volume of the
// spec is read before any holder is relaunched: a bad volume state stops the
// step with no launch made, never with a launch left unrecorded. The records
// are written in spec order once every launch returned. A holder whose
// status is not written yet is looked at again at the next step.
func (e opEnv) supervise(ctx context.Context, actx *tr.ActionContext, node runner) error {
	if opParamVars(actx, "holder_unit") != "" {
		// The units are read on the step's node; with holders on slot
		// nodes they would be another host's.
		for _, n := range strings.Fields(actx.Vars[specOrderVar]) {
			if v, err := loadVolume(actx, n); err == nil {
				for _, h := range v.Hosts {
					if h.Node != "" {
						return fmt.Errorf("holder units are not read with slot_nodes (volume %s host %s is on node %s)", v.Name, h.Server, h.Node)
					}
				}
			}
		}
		// The holders are units: systemd starts them again; the runner reads it (units.go).
		_, err := e.readUnits(ctx, actx, node)
		return err
	}
	pol, err := loadUnitPolicy(ctx, actx, node, e)
	if err != nil {
		return err
	}
	lim := newSessionLimit(node, superviseSessions)
	// A holder's exit, its identity and its relaunch are read and run on the
	// node it is on: its slot's node (each with its own session limit),
	// else the step's.
	slotLims := map[string]runner{}
	limOf := func(h vsHost) runner {
		if h.Node == "" {
			return lim
		}
		if l, ok := slotLims[h.Node]; ok {
			return l
		}
		l := newSessionLimit(slotRunner(actx, node, h), superviseSessions)
		slotLims[h.Node] = l
		return l
	}
	var build recordedProductBuild
	var holderSHA string
	// The unit commit identifies the old holder only for a single-build run.
	// In an upgrade it identifies the relaunch binary, so its registry cannot
	// certify the exited holder.
	if opParamVars(actx, "builds") == "" && json.Unmarshal([]byte(actx.Vars[productBuildState]), &build) == nil &&
		build.Commit == pol.Commit && build.GoEnv == pinnedProductGoEnv && executableSHA256.MatchString(build.SHA256[unitHolderBinary]) {
		holderSHA = build.SHA256[unitHolderBinary]
	}
	registry := sync.OnceValue(func() map[string]int {
		return readHolderExitRegistry(ctx, lim, actx.Vars["product_src"], pol.Commit)
	})
	type relaunch struct {
		v                     *opVolume
		status                int
		ago                   time.Duration
		argv                  []string
		exitTS, dueTS         int64
		exitWall, goneBy      int64
		goneBoot              string
		witness               *holderExitWitness
		lastExit              map[string]any
		launchTS              int64
		oldPID, oldStart, out string
		res                   map[string]any
		launched              bool
	}
	var vols []*opVolume
	for _, n := range strings.Fields(actx.Vars[specOrderVar]) {
		v, err := loadVolume(actx, n)
		if err != nil {
			return err
		}
		vols = append(vols, v)
	}
	var due []*relaunch
	var wg sync.WaitGroup
	for _, v := range vols {
		if !held(v) || v.PID == "" || v.Extra["exit_file"] == "" || v.Extra["killed_pid"] == v.PID {
			continue
		}
		var argv []string
		if json.Unmarshal([]byte(v.Extra["launch_argv"]), &argv) != nil || len(argv) == 0 {
			continue
		}
		vlim := limOf(v.Hosts[v.Cur])
		state, goneBoot := observeHolderExitIdentity(ctx, vlim, v, argv, actx.History.Now)
		goneBy := actx.History.Now()
		if state == procRunning {
			saveVolume(actx, v)
		}
		if state != procGone {
			continue
		}
		status, ago, exitWall, why := readExitStatus(ctx, vlim, v.Extra["exit_file"])
		// This estimate comes from the wrapper's post-wait clock sample.
		// It schedules the relaunch but cannot prove when the holder died.
		now := actx.History.Now()
		if why != "" || !pol.restartable(status) {
			continue
		}
		r := &relaunch{v: v, status: status, ago: ago, argv: argv, exitTS: now - ago.Nanoseconds(),
			exitWall: exitWall, goneBy: goneBy, goneBoot: goneBoot, witness: v.ExitWitness, oldPID: v.PID, oldStart: v.PIDStart}
		r.dueTS = r.exitTS + pol.restartSec().Nanoseconds()
		due = append(due, r)
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.lastExit = readIncarnationLastExit(ctx, vlim, r.v, r.argv, r.status, r.exitWall, r.goneBoot, holderSHA, registry)
			if wait := time.Duration(r.dueTS - actx.History.Now()); wait > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
			}
			stamp := func() { r.launchTS = actx.History.Now() }
			r.out, r.res = e.launchHolder(ctx, vlim, r.v, r.v.Hosts[r.v.Cur], r.argv, 0, true, stamp)
			r.launched = true
		}()
	}
	wg.Wait()
	for _, x := range due {
		if !x.launched {
			continue
		}
		v := x.v
		saveVolume(actx, v)
		r := map[string]any{"volume": v.Name, "exit_status": x.status, "exited_ms_before": x.ago.Milliseconds(), "restart_sec": pol.RestartSec,
			"old_pid": x.oldPID, "old_start": x.oldStart, "launch": x.out, "exit_ts": x.exitTS, "due_ts": x.dueTS, "launch_ts": x.launchTS}
		if v.PID != x.oldPID {
			r["new_pid"], r["new_start"] = v.PID, v.PIDStart
		}
		if d, ok := x.res["detail"]; ok {
			r["detail"] = d
		}
		r["exit_time_bounded"] = false
		if w := x.witness; w != nil && x.goneBoot != "" && w.Boot == x.goneBoot &&
			w.PID == x.oldPID && w.PIDStart == x.oldStart && w.LiveFrom <= x.goneBy {
			r["exit_time_bounded"] = true
			r["exit_ts_lower_ns"], r["exit_ts_upper_ns"] = w.LiveFrom, x.goneBy
		}
		for k, value := range x.lastExit {
			r[k] = value
		}
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "unit_restart", Result: r}); err != nil {
			return err
		}
		actx.Log("  unit_restart(%s): exit %d, pid %s -> %s (%s), launched %.3f s after due", v.Name, x.status, x.oldPID, v.PID, x.out,
			float64(x.launchTS-x.dueTS)/1e9)
	}
	return ctx.Err()
}

// superviseSessions bounds the remote commands the concurrent relaunches
// run at once over the node's one connection: sshd allows 10 sessions per
// connection by default (MaxSessions), and the run's other work shares it.
const superviseSessions = 6

// sessionLimit is a runner that runs at most cap commands at once.
type sessionLimit struct {
	inner runner
	sem   chan struct{}
}

func newSessionLimit(inner runner, n int) sessionLimit {
	return sessionLimit{inner: inner, sem: make(chan struct{}, n)}
}

func (s sessionLimit) acquire(ctx context.Context) error {
	select {
	case s.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s sessionLimit) Run(ctx context.Context, cmd string) (string, string, int, error) {
	if err := s.acquire(ctx); err != nil {
		return "", "", -1, err
	}
	defer func() { <-s.sem }()
	dispatching(ctx)
	return s.inner.Run(ctx, cmd)
}

func (s sessionLimit) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	if err := s.acquire(ctx); err != nil {
		return "", "", -1, err
	}
	defer func() { <-s.sem }()
	dispatching(ctx)
	return s.inner.RunRoot(ctx, cmd)
}

// dispatchKey carries, for one command, the function a runner that holds a
// command back (sessionLimit) calls when it lets the command go: the caller's
// own stamp before the call is then moved past the wait.
type dispatchKey struct{}

// atDispatch is ctx carrying f for the command run with it.
func atDispatch(ctx context.Context, f func()) context.Context {
	return context.WithValue(ctx, dispatchKey{}, f)
}

// dispatching calls the function ctx carries, if any.
func dispatching(ctx context.Context) {
	if f, ok := ctx.Value(dispatchKey{}).(func()); ok {
		f()
	}
}

// v3OpRestart starts a killed daemon again (product/actions.json lists it
// as an exception): the blockmaster here; every other process through the
// declared v3_op_restart_holder, unchanged. Params: process, ready_seconds
// (60).
func v3OpRestart(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if optionalParam(act, "process") != "blockmaster" {
		if act.Action == "" {
			act.Action = "v3_op_restart"
		}
		return onSlotNode("v3_op_restart_holder", blockActions.Handler("v3_op_restart_holder"))(ctx, actx, act)
	}
	node, e, err := opConfig(actx, act, "v3_op_restart")
	if err != nil {
		return nil, err
	}
	return e.restartMasterOp(ctx, actx, node, optionalParam(act, "process"), time.Duration(actions.ParseInt(optionalParam(act, "ready_seconds"), 60))*time.Second,
		actions.ParseInt(optionalParam(act, "stall_seconds"), 5), optionalParam(act, "swap_bin_dir"), optionalParam(act, "check_bin_dir"))
}

// v3OpStopMaster stops the blockmaster gracefully (T5 R3): SIGTERM to the
// recorded process by its pid and start time (declared.SignalCmd, its
// command line read first, so a later restart or swap relaunches it), a
// wait until it is gone, and its exit status (the spawn's waiter writes
// WORK/log/<ledger name>.<pid>.exit, one per launch) as the answer: ok on status 0 (blockmaster
// closes and returns 0 on SIGTERM: cmd/blockmaster/main.go:366-376, :222),
// unknown on any other status, on an exit not seen within stop_seconds, or
// with no status recorded; refused when nothing was sent (not running, or
// another process holds the pid). It is recorded as the kill it is (verb
// kill, Env.Kill, args signal TERM): to every checker the master is down.
//
// restart "true" (the master restart at scale) starts the stopped master
// again in the same step, right after the stop answered: v3_op_restart of
// the blockmaster (its own operation, verb restart, with ready_seconds
// restart_ready_seconds and stall_seconds restart_stall_seconds), so a
// parallel phase can hold the stop and the restart in one of its steps (the
// engine gives each step its own copy of the run's vars: a restart in
// another step would not see the stop). The step answers the stop's
// outcome as value and the restart's as restart; a stop that was refused
// (nothing sent) starts nothing (restart "not run").
func v3OpStopMaster(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	restart := false
	switch optionalParam(act, "restart") {
	case "", "false":
	case "true":
		restart = true
	default:
		return nil, fmt.Errorf("v3_op_stop_master: restart %q is not true or false", optionalParam(act, "restart"))
	}
	out, err := stopMaster(ctx, actx, act)
	if err != nil || !restart {
		return out, err
	}
	if out["value"] == tr.OutcomeRefused {
		out["restart"] = "not run"
		return out, nil
	}
	params := map[string]string{"process": "blockmaster"}
	for k, to := range map[string]string{"restart_ready_seconds": "ready_seconds", "restart_stall_seconds": "stall_seconds"} {
		if v := optionalParam(act, k); v != "" {
			params[to] = v
		}
	}
	r, err := v3OpRestart(ctx, actx, tr.Action{Action: "v3_op_restart", Node: act.Node, Params: params})
	if err != nil {
		return nil, err
	}
	out["restart"] = r["value"]
	return out, nil
}

// stopMaster is the graceful stop itself.
func stopMaster(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_op_stop_master")
	if err != nil {
		return nil, err
	}
	bound := time.Duration(actions.ParseInt(optionalParam(act, "stop_seconds"), 20)) * time.Second
	p, why := resolveProc(ctx, actx, node, e, "blockmaster")
	args := map[string]any{"process": "blockmaster", "signal": "TERM"}
	return recordBounded(ctx, actx, e, "kill", "", args, func(ctx context.Context) (string, map[string]any) {
		switch {
		case why != "":
			return tr.OutcomeRefused, map[string]any{"detail": why}
		case p.PID == "" || !digits.MatchString(p.PID) || !digits.MatchString(p.Start):
			return tr.OutcomeRefused, map[string]any{"detail": "no blockmaster identity recorded: nothing sent"}
		case p.KilledPID == p.PID:
			return tr.OutcomeRefused, map[string]any{"detail": "the blockmaster was already stopped by the runner: nothing sent"}
		}
		entries, lwhy := ledger(ctx, node, e.work)
		var name string
		for _, x := range entries {
			if x.pid == p.PID && x.start == p.Start && isMasterEntry(x.name) {
				name = x.name
			}
		}
		if lwhy != "" || name == "" {
			return tr.OutcomeRefused, map[string]any{"detail": "the blockmaster (pid " + p.PID + ") is not in the ledger: nothing sent " + lwhy}
		}
		res := map[string]any{"pid": p.PID, "pid_start": p.Start}
		stdout, stderr, code, err := node.Run(ctx, declared.SignalCmd("/proc", p.PID, p.Start, "TERM"))
		out := strings.TrimSpace(stdout)
		switch {
		case err == nil && code == 0 && out == "gone":
			res["detail"] = "the blockmaster (pid " + p.PID + ") is not running: nothing sent"
			return tr.OutcomeRefused, res
		case err != nil || code != 0 || !strings.HasPrefix(out, "sent "):
			res["detail"] = fmt.Sprintf("SIGTERM not known sent (exit %d): %s", code, firstLine(stderr))
			if code == 3 {
				return tr.OutcomeRefused, res // its identity could not be read: nothing sent
			}
			return tr.OutcomeUnknown, res
		}
		argv, aerr := declared.DecodeArgv(strings.TrimPrefix(out, "sent "))
		if aerr != nil {
			res["detail"] = "SIGTERM sent, but its command line is unreadable: " + aerr.Error()
			return tr.OutcomeUnknown, res
		}
		p.KilledPID, p.Argv = p.PID, argv
		p.markMasterKill(ctx)
		p.save(actx)
		if why := waitGone(ctx, node, p.PID, p.Start, bound); why != "" {
			res["detail"] = why
			return tr.OutcomeUnknown, res
		}
		exitf := e.work + "/log/" + name + "." + p.PID + ".exit"
		var status string
		for end := time.Now().Add(5 * time.Second); ; {
			o, _, c, err := node.Run(ctx, "cat "+shellQuote(exitf))
			if f := strings.Fields(o); err == nil && c == 0 && len(f) == 2 {
				status = f[0]
				break
			}
			if time.Now().After(end) || !declared.Pause(ctx, 100*time.Millisecond) {
				res["detail"] = "the blockmaster is gone but no exit status was recorded in " + exitf
				return tr.OutcomeUnknown, res
			}
		}
		res["exit_status"] = actions.ParseInt(status, -1)
		if status != "0" {
			res["detail"] = "the blockmaster exited with status " + status + " on SIGTERM"
			return tr.OutcomeUnknown, res
		}
		return tr.OutcomeOK, res
	})
}

// installNames are the binaries v3_op_install replaces.
var installNames = map[string]bool{"blockmaster": true, "blockvolume": true, "sw-block": true, "v3ctl": true}

// v3OpInstall replaces one binary where the processes run it from (T5 R2,
// the in-place upgrade's swap, r2.489): from/NAME must match its line in
// from/SHA256SUMS; it is copied beside to/NAME and renamed over it (one
// atomic rename, so a process starting meanwhile runs the old bytes or the
// new, never a mix); then to/NAME must hash to that line. Params: name,
// from (the new build's directory), to (default the run's bin_dir). It
// writes one observe record "binary_install" {name, from, to, product_sha
// (from's product.sha), sha256}: the record a mixed window is read by. A
// process already running keeps its old bytes until it is started again
// (and then its launch names its build). Anything that fails is the
// runner's error: the environment is not the one asked for.
func v3OpInstall(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_op_install")
	if err != nil {
		return nil, err
	}
	_ = e
	name, from := optionalParam(act, "name"), strings.TrimRight(opParam(act, actx, "from"), "/")
	to := strings.TrimRight(optionalParam(act, "to"), "/")
	if to == "" {
		to = strings.TrimRight(opParam(tr.Action{Params: map[string]string{}}, actx, "bin_dir"), "/")
	}
	if !installNames[name] || from == "" || to == "" || from == to {
		return nil, fmt.Errorf("v3_op_install: name (blockmaster, blockvolume, sw-block or v3ctl), from and to (two directories) are required; got %q %q %q", name, from, to)
	}
	src, dst := from+"/"+name, to+"/"+name
	tmp := fmt.Sprintf("%s/.%s.install.%d", to, name, nowFn().UnixNano())
	cmd := fmt.Sprintf(`set -e; w=$(awk -v n=%[1]s '$2 == n || $2 == "*" n { print $1 }' %[2]s); [ -n "$w" ] || { echo "no SHA256SUMS line for %[1]s" >&2; exit 3; }; g=$(sha256sum < %[3]s | cut -c1-64); [ "$g" = "$w" ] || { echo "%[3]s is $g, its SHA256SUMS says $w" >&2; exit 3; }; cp %[3]s %[4]s; chmod 0755 %[4]s; mv -f %[4]s %[5]s; h=$(sha256sum < %[5]s | cut -c1-64); [ "$h" = "$w" ] || { echo "%[5]s is $h after the rename, not $w" >&2; exit 4; }; echo "$h $(cat %[6]s)"`,
		shellQuote(name), shellQuote(from+"/SHA256SUMS"), shellQuote(src), shellQuote(tmp), shellQuote(dst), shellQuote(from+"/product.sha"))
	stdout, stderr, code, rerr := node.Run(ctx, cmd)
	f := strings.Fields(stdout)
	if rerr != nil || code != 0 || len(f) != 2 {
		return nil, fmt.Errorf("v3_op_install %s from %s to %s: exit %d: %s", name, from, to, code, firstLine(stderr))
	}
	res := map[string]any{"name": name, "from": from, "to": to, "sha256": f[0], "product_sha": f[1]}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "binary_install", Result: res}); err != nil {
		return nil, err
	}
	actx.Log("  v3_op_install %s: %s -> %s (build %s)", name, from, dst, f[1])
	return map[string]string{"value": "installed", "build": f[1]}, nil
}

// opParamVars is a run var, its {{var}} references expanded.
func opParamVars(actx *tr.ActionContext, k string) string {
	return opParam(tr.Action{Params: map[string]string{}}, actx, k)
}

// v3OpSwap switches a process from its old binary to a new one (T5 R2):
// the restart of a process the runner stopped or killed, with argv[0]'s file
// name from swap_bin_dir (required), the running executable checked by its
// hash against that directory's SHA256SUMS. It records the restart's verb
// and op (Env.Restart): to every checker a swap is the restart it is. The
// blockmaster goes through restartMasterOp, a holder through the declared
// v3_op_restart_holder, both with the same swap.
func v3OpSwap(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if optionalParam(act, "swap_bin_dir") == "" && optionalParam(act, "check_bin_dir") == "" {
		return nil, fmt.Errorf("v3_op_swap: swap_bin_dir (relaunch from the new binaries' directory) or check_bin_dir (the binary renamed in place, checked against the new build) is required")
	}
	act.Action = "v3_op_swap"
	return v3OpRestart(ctx, actx, act)
}

// singleLook writes one healthy observation of exactly one look, with no
// wait, marked result.look "single" (a short master outage's looks).
func (e opEnv) singleLook(ctx context.Context, actx *tr.ActionContext, node runner) (map[string]string, error) {
	start := time.Now()
	if err := e.supervise(ctx, actx, node); err != nil {
		return nil, err
	}
	res, looks, ok, err := e.healthCheck(ctx, actx, node)
	if err != nil {
		return nil, err
	}
	res["look"], res["attempts"], res["elapsed_ms"] = "single", 1, time.Since(start).Milliseconds()
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "healthy", Result: res}); err != nil {
		return nil, err
	}
	if err := recordLooks(actx, looks); err != nil {
		return nil, err
	}
	actx.Log("  v3_op_healthy look=single: %v", res)
	down, _ := res["down"].([]string)
	return map[string]string{"value": tr.OutcomeOK, "healthy": strconv.FormatBool(ok), "down": strings.Join(down, " ")}, nil
}

// v3OpHealthy writes the healthy observation. Params: wait_seconds (0), look
// ("single": one look, no wait, recorded as such).
func v3OpHealthy(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	look := optionalParam(act, "look")
	if look != "" && look != "single" {
		return nil, fmt.Errorf("v3_op_healthy: look %q (single, or absent)", look)
	}
	node, e, err := opConfig(actx, act, "v3_op_healthy")
	if err != nil {
		return nil, err
	}
	// A healthy point: look at every abandoned child once.
	if err := declared.Check(ctx, node, actx.History, false); err != nil {
		return nil, err
	}
	if look == "single" {
		return e.singleLook(ctx, actx, node)
	}
	return e.healthy(ctx, actx, node, time.Duration(actions.ParseInt(optionalParam(act, "wait_seconds"), 0))*time.Second)
}

package v3block

// Holders run as transient systemd units (env holder_unit: the product's
// unit file, passed to the launcher as m0-own.sh spawn --unit). systemd,
// not the runner, then starts an exited holder again, with the unit's own
// Restart, RestartSec, RestartPreventExitStatus and start limit. The runner
// only reads what the unit did: v3_unit_restarts (and supervise, which
// every healthy look runs) records each start after the volume's recorded
// holder as one observe "unit_restart", and a final exit the unit did not
// restart as one observe "holder_exit", then moves the volume's recorded
// holder to the unit's latest start.
//
// What is read, per held volume, on the host: the unit's NRestarts,
// ActiveState and MainPID (systemctl show); the run's ledger lines of the
// holder's name (WORK/owned: unit-exec appends "pid start name" at every
// start, in order); each start's wall time (WORK/log/NAME.PID.start) and
// each stop's wait status and wall time (WORK/log/NAME.PID.exit, unit-exit);
// the host's clock once. Wall times become history times by that one clock
// sample (the record's exit_ts and launch_ts: estimates across two clocks,
// as supervise's exit_ts is).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// unitReadSettle bounds how long a read waits for a ledger gap or an
// incoherent snapshot to close (systemd counts a restart, and gives it its
// InvocationID and MainPID, a moment before the start records itself),
// looking again every unitReadEvery; one still open at the bound is a
// runner error.
var (
	unitReadSettle = 5 * time.Second
	unitReadEvery  = 250 * time.Millisecond
)

// unitHolderName is the holder's name in the run's ledger and its unit's
// (the declared launcher's: blockvolume-<server>).
func unitHolderName(v *opVolume) string { return "blockvolume-" + v.Hosts[v.Cur].Server }

// holderUnitName is m0-own.sh unit_name: swt-<first 12 of the token>-NAME.
func holderUnitName(owner, name string) string {
	if len(owner) > 12 {
		owner = owner[:12]
	}
	return "swt-" + owner + "-" + name + ".service"
}

// unitStart is one start of a holder's unit: its ledger identity, its
// start record (the wall time, ns, and the unit's InvocationID it ran in;
// inv empty when not written), and its exit record (the wall time and the
// wait status, -1 when not written).
type unitStart struct {
	pid, start      string
	startNs, exitNs int64
	inv             string
	status          int
}

// unitView is what one read of a holder's unit shows.
type unitView struct {
	nRestarts int
	active    string
	mainPID   string
	inv       string // the unit's InvocationID
	nowNs     int64
	starts    []unitStart
	// fails are the lines of NAME.exit.fail: exits the hook could not tie
	// to a start.
	fails []string
}

// readUnitView reads one holder's unit and its ledger lines in one command.
func readUnitView(ctx context.Context, node runner, work, unit, name string) (unitView, error) {
	cmd := fmt.Sprintf(`u=%s; n=%s; w=%s
systemctl show -p NRestarts -p ActiveState -p MainPID -p InvocationID "$u" || exit 3
echo "now=$(date +%%s%%N)"
awk -v n="$n" '$3 == n { print "inc=" $1 " " $2 }' "$w/owned" || exit 3
for p in $(awk -v n="$n" '$3 == n { print $1 }' "$w/owned"); do
  if [ -f "$w/log/$n.$p.start" ]; then echo "start=$p $(cat "$w/log/$n.$p.start")" || exit 3; fi
  if [ -f "$w/log/$n.$p.exit" ]; then echo "exit=$p $(cat "$w/log/$n.$p.exit")" || exit 3; fi
done
if [ -f "$w/log/$n.exit.fail" ]; then sed 's/^/fail=/' "$w/log/$n.exit.fail" || exit 3; fi
exit 0`, shellQuote(unit), shellQuote(name), shellQuote(work))
	out, stderr, code, err := node.Run(ctx, cmd)
	if err != nil || code != 0 {
		return unitView{}, fmt.Errorf("unit %s unreadable (exit %d): %s", unit, code, firstLine(stderr))
	}
	return parseUnitView(out)
}

// parseUnitView reads the command's lines: systemctl show's properties in
// one call (one snapshot), the ledger's starts, and the records. A start
// line is "PID NS INVOCATION" and an exit line "PID STATUS NS" (pid, ns and
// status all digits), of a pid the ledger names; any other is malformed,
// never skipped.
func parseUnitView(out string) (unitView, error) {
	v := unitView{nRestarts: -1}
	for _, l := range strings.Split(out, "\n") {
		k, val, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok {
			continue
		}
		f := strings.Fields(val)
		switch k {
		case "NRestarts":
			n, err := strconv.Atoi(val)
			if err != nil {
				return v, fmt.Errorf("NRestarts %q", val)
			}
			v.nRestarts = n
		case "ActiveState":
			v.active = val
		case "MainPID":
			v.mainPID = val
		case "InvocationID":
			v.inv = val
		case "now":
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil {
				return v, fmt.Errorf("host clock %q", val)
			}
			v.nowNs = n
		case "inc":
			if len(f) != 2 || !digits.MatchString(f[0]) || !digits.MatchString(f[1]) {
				return v, fmt.Errorf("ledger line %q", val)
			}
			v.starts = append(v.starts, unitStart{pid: f[0], start: f[1], status: -1})
		case "start", "exit":
			if len(f) != 3 {
				return v, fmt.Errorf("malformed %s record %q", k, val)
			}
			numeric := f
			if k == "start" {
				numeric = f[:2] // the invocation is the third word
			}
			nums := make([]int64, len(f))
			for i, x := range numeric {
				n, err := strconv.ParseInt(x, 10, 64)
				if err != nil || !digits.MatchString(x) {
					return v, fmt.Errorf("malformed %s record %q", k, val)
				}
				nums[i] = n
			}
			i := slices.IndexFunc(v.starts, func(s unitStart) bool { return s.pid == f[0] })
			if i < 0 {
				return v, fmt.Errorf("malformed %s record %q: pid %s is not in the ledger", k, val, f[0])
			}
			if k == "start" {
				v.starts[i].startNs, v.starts[i].inv = nums[1], f[2]
			} else {
				v.starts[i].status, v.starts[i].exitNs = int(nums[1]), nums[2]
			}
		case "fail":
			v.fails = append(v.fails, val)
		}
	}
	if v.nRestarts < 0 || v.active == "" || v.nowNs == 0 {
		return v, fmt.Errorf("systemctl show or the host clock answered incompletely")
	}
	return v, nil
}

// errLedgerGap: the ledger's starts of a holder are not its unit's starts
// (NRestarts + 1). It closes by itself only in the moment between systemd
// counting a restart and the start recording itself (unit-exec), so a read
// looks again within unitReadSettle before it fails.
var errLedgerGap = errors.New("ledger gap")

// errIncoherent: the unit's snapshot and the ledger name different starts
// (its InvocationID is not the last start's, a running unit's MainPID is
// not the last start's pid, or the last start's record is not written
// yet). Like a ledger gap it closes only in the moment a start records
// itself, so a read looks again within unitReadSettle before it fails.
var errIncoherent = errors.New("incoherent snapshot")

// checkUnitView fails closed: every start of the unit is in the ledger,
// every start the unit restarted has its exit, a stopped unit's last start
// has its exit, and the exit hook recorded every exit it saw. A read that
// cannot account for one of these is a runner error, never a record.
func checkUnitView(uv unitView, unit, name string) error {
	if len(uv.fails) > 0 {
		return fmt.Errorf("%s: the exit hook could not record an exit (%s.exit.fail): %s", unit, name, strings.Join(uv.fails, "; "))
	}
	if len(uv.starts) != uv.nRestarts+1 {
		return fmt.Errorf("%s: %w: %d starts of %s in the run's ledger, the unit counts NRestarts %d", unit, errLedgerGap, len(uv.starts), name, uv.nRestarts)
	}
	for _, s := range uv.starts[:len(uv.starts)-1] {
		if s.status < 0 {
			return fmt.Errorf("%s: start pid %s was restarted but has no exit record (%s.%s.exit)", unit, s.pid, name, s.pid)
		}
	}
	last := uv.starts[len(uv.starts)-1]
	if (uv.active == "inactive" || uv.active == "failed") && last.status < 0 {
		return fmt.Errorf("%s: the unit is %s but its last start pid %s has no exit record (%s.%s.exit)", unit, uv.active, last.pid, name, last.pid)
	}
	for _, s := range uv.starts[:len(uv.starts)-1] {
		if s.inv == "" {
			return fmt.Errorf("%s: start pid %s has no start record (%s.%s.start)", unit, s.pid, name, s.pid)
		}
	}
	switch {
	case last.inv == "":
		return fmt.Errorf("%s: %w: the last start pid %s has no start record (%s.%s.start)", unit, errIncoherent, last.pid, name, last.pid)
	case uv.inv != last.inv:
		return fmt.Errorf("%s: %w: the unit's InvocationID %s is not the last start's (pid %s, %s)", unit, errIncoherent, uv.inv, last.pid, last.inv)
	case uv.active == "active" && uv.mainPID != last.pid:
		return fmt.Errorf("%s: %w: the unit runs MainPID %s, the last start in the ledger is pid %s", unit, errIncoherent, uv.mainPID, last.pid)
	}
	return nil
}

// unitRead is one held volume's checked read.
type unitRead struct {
	v          *opVolume
	unit, name string
	uv         unitView
	hist, u    int64
	cur        int
}

// readUnits records, for every held volume, the unit's starts after the
// volume's recorded holder (unit_restart) and a final exit it did not
// restart (holder_exit), and moves the recorded holder to the latest start.
// Every volume is read and checked before anything is recorded: a read
// that fails leaves no partial record.
func (e opEnv) readUnits(ctx context.Context, actx *tr.ActionContext, node runner) (n int, err error) {
	// A read that fails leaves the run's unit evidence incomplete: the mark
	// stays for the judge phase (v3_judgeable), which then judges nothing.
	defer func() {
		if err != nil {
			actx.Vars[unitEvidenceVar] = err.Error()
		}
	}()
	pol, err := loadUnitPolicy(ctx, actx, node, e)
	if err != nil {
		return 0, err
	}
	var reads []unitRead
	for _, name := range strings.Fields(actx.Vars[specOrderVar]) {
		v, err := loadVolume(actx, name)
		if err != nil {
			return 0, err
		}
		if !held(v) || v.PID == "" {
			continue
		}
		if v.Extra == nil {
			v.Extra = map[string]string{}
		}
		r := unitRead{v: v, name: unitHolderName(v)}
		r.unit = holderUnitName(e.owner, r.name)
		settle := time.Now().Add(unitReadSettle)
		for {
			// The read's clock sample (now=) is taken inside the command:
			// History.Now before and after it bracket that sample, so a
			// wall time maps to the bracket's middle within u (exit_ts_u).
			before := actx.History.Now()
			r.uv, err = readUnitView(ctx, node, e.work, r.unit, r.name)
			after := actx.History.Now()
			r.hist, r.u = before+(after-before)/2, after-before
			if err == nil {
				err = checkUnitView(r.uv, r.unit, r.name)
			}
			if !(errors.Is(err, errLedgerGap) || errors.Is(err, errIncoherent)) || !time.Now().Before(settle) {
				break
			}
			if !pause(ctx, unitReadEvery) {
				return 0, ctx.Err()
			}
		}
		if err != nil {
			return 0, fmt.Errorf("%s: %w", name, err)
		}
		r.cur = slices.IndexFunc(r.uv.starts, func(s unitStart) bool { return s.pid == v.PID && s.start == v.PIDStart })
		if r.cur < 0 {
			return 0, fmt.Errorf("%s: its recorded holder (pid %s, start %s) is not in the ledger as %s", name, v.PID, v.PIDStart, r.name)
		}
		reads = append(reads, r)
	}
	for _, r := range reads {
		v, uv, unit, name := r.v, r.uv, r.unit, r.v.Name
		at := func(ns int64) int64 { return r.hist - (uv.nowNs - ns) }
		for j := r.cur + 1; j < len(uv.starts); j++ {
			old, nw := uv.starts[j-1], uv.starts[j]
			rec := map[string]any{"volume": name, "unit": unit, "source": "systemd", "restart_sec": pol.RestartSec,
				"old_pid": old.pid, "old_start": old.start, "new_pid": nw.pid, "new_start": nw.start,
				"n_restarts": uv.nRestarts, "starts_in_ledger": len(uv.starts),
				"exit_status": old.status, "exit_ts": at(old.exitNs), "exit_ts_u": r.u, "due_ts": at(old.exitNs) + pol.restartSec().Nanoseconds()}
			if nw.startNs > 0 {
				rec["launch_ts"] = at(nw.startNs)
			}
			if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "unit_restart", Volume: name, Result: rec}); err != nil {
				return n, err
			}
			actx.Log("  unit_restart(%s): %s exit %d, pid %s -> %s", name, unit, old.status, old.pid, nw.pid)
			n++
			v.PID, v.PIDStart = nw.pid, nw.start
			v.Extra["exit_file"] = e.work + "/log/" + r.name + "." + nw.pid + ".exit"
		}
		// The latest start exited and the unit will not start it again
		// (inactive or failed: a prevented status, a clean exit, or the
		// start limit): one holder_exit, once per start.
		last := uv.starts[len(uv.starts)-1]
		if last.status >= 0 && (uv.active == "inactive" || uv.active == "failed") && v.Extra["unit_exit_seen"] != last.pid {
			rec := map[string]any{"volume": name, "unit": unit, "source": "systemd", "pid": last.pid, "start": last.start,
				"exit_status": last.status, "exit_ts": at(last.exitNs), "exit_ts_u": r.u, "active_state": uv.active, "n_restarts": uv.nRestarts}
			if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "holder_exit", Volume: name, Result: rec}); err != nil {
				return n, err
			}
			actx.Log("  holder_exit(%s): %s exit %d, not restarted (%s)", name, unit, last.status, uv.active)
			v.Extra["unit_exit_seen"] = last.pid
		}
		saveVolume(actx, v)
	}
	return n, ctx.Err()
}

// v3_unit_restarts: one read of every held volume's unit (readUnits).
// Refused in a run whose holders are not units (no holder_unit).
func v3UnitRestarts(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_unit_restarts")
	if err != nil {
		return nil, err
	}
	return e.unitRestarts(ctx, actx, node, optionalParam(act, "read"))
}

// unitReadVar is the run variable a completed read of that name leaves.
func unitReadVar(read string) string { return "unit_read_complete." + read }

// unitRestarts is v3_unit_restarts on a node: the read named read (its
// param), which leaves its completion record (unitReadVar) only when the
// whole read is recorded; v3_judgeable requires one per declared read.
func (e opEnv) unitRestarts(ctx context.Context, actx *tr.ActionContext, node runner, read string) (map[string]string, error) {
	if read == "" {
		return nil, fmt.Errorf("v3_unit_restarts: no read name (param read): a read the judge phase cannot require")
	}
	if opParamVars(actx, "holder_unit") == "" {
		return nil, fmt.Errorf("v3_unit_restarts: no holder_unit: the holders are not units")
	}
	n, err := e.readUnits(ctx, actx, node)
	if err != nil {
		return nil, fmt.Errorf("v3_unit_restarts: %w", err)
	}
	actx.Vars[unitReadVar(read)] = strconv.Itoa(n)
	return map[string]string{"value": tr.OutcomeOK, "restarts": strconv.Itoa(n)}, nil
}

// unitEvidenceVar holds the error of a unit read that failed (readUnits):
// the run's unit evidence is incomplete.
const unitEvidenceVar = "unit_evidence_incomplete"

// judgeable is the judge phase's gate (v3_judgeable): a run is judged only
// when every read it requires (reads: v3_judgeable's unit_reads, which a
// run whose holders are units must declare) left its completion record,
// no unit read failed, and the teardown certified its cleanup with this
// run's token (m0-own.sh teardown writes it to WORK/teardown.certified on
// exit 0; the claim step clears one left before). A stale WORK/judgeable is
// removed first; it is written again only when all hold. Otherwise one
// observe not_judgeable {reasons} is recorded and the action fails: the
// judge phase's checkers and judges exit 3 (UNKNOWN) without
// WORK/judgeable, while the history end and the collection still run.
func (e opEnv) judgeable(ctx context.Context, actx *tr.ActionContext, node runner, reads []string) (map[string]string, error) {
	w := shellQuote(e.work)
	var reasons []string
	out, stderr, code, err := node.Run(ctx, `w=`+w+`; rm -f "$w/judgeable" || exit 3; [ ! -e "$w/judgeable" ] || exit 3
if [ -e "$w/teardown.certified" ]; then c=$(cat "$w/teardown.certified") || exit 3; echo "teardown=$c"; fi
exit 0`)
	switch {
	case err != nil || code != 0:
		reasons = append(reasons, fmt.Sprintf("the run's marks cannot be checked (exit %d): %s", code, firstLine(stderr)))
	case e.owner == "" || strings.TrimSpace(out) != "teardown="+e.owner:
		reasons = append(reasons, "the teardown did not certify its cleanup with this run's token (WORK/teardown.certified)")
	}
	if len(reads) == 0 && opParamVars(actx, "holder_unit") != "" {
		reasons = append(reasons, "no unit reads declared (unit_reads) in a run whose holders are units")
	}
	for _, rd := range reads {
		if actx.Vars[unitReadVar(rd)] == "" {
			reasons = append(reasons, "unit read "+rd+" did not complete (it failed before or in its read, or was never reached)")
		}
	}
	if m := actx.Vars[unitEvidenceVar]; m != "" {
		reasons = append(reasons, "a unit read failed: "+m)
	}
	if len(reasons) == 0 {
		if _, stderr, code, err := node.Run(ctx, `: > `+w+`/judgeable`); err != nil || code != 0 {
			reasons = append(reasons, fmt.Sprintf("WORK/judgeable cannot be written (exit %d): %s", code, firstLine(stderr)))
		} else {
			return map[string]string{"value": tr.OutcomeOK}, nil
		}
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "not_judgeable", Result: map[string]any{"reasons": reasons}}); err != nil {
		return nil, fmt.Errorf("v3_judgeable: not judgeable (%s), and not recorded: %w", strings.Join(reasons, "; "), err)
	}
	return nil, fmt.Errorf("v3_judgeable: not judgeable: %s", strings.Join(reasons, "; "))
}

// v3_judgeable: the judge phase's gate (judgeable).
func v3Judgeable(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_judgeable")
	if err != nil {
		return nil, err
	}
	return e.judgeable(ctx, actx, node, strings.Fields(optionalParam(act, "unit_reads")))
}

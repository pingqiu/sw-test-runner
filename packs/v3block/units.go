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
	"fmt"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// unitReadSettle bounds how long a read waits for a ledger gap to close
// (systemd counts a restart a moment before its start records itself in the
// ledger), looking again every unitReadEvery; a gap still open at the
// bound is a runner error.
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

// unitStart is one start of a holder's unit: its ledger identity and the
// wall times (ns, 0 when not written) of its start and of its exit, with
// the exit's wait status (-1 when not written).
type unitStart struct {
	pid, start      string
	startNs, exitNs int64
	status          int
}

// unitView is what one read of a holder's unit shows.
type unitView struct {
	nRestarts int
	active    string
	mainPID   string
	nowNs     int64
	starts    []unitStart
}

// readUnitView reads one holder's unit and its ledger lines in one command.
func readUnitView(ctx context.Context, node runner, work, unit, name string) (unitView, error) {
	cmd := fmt.Sprintf(`u=%s; n=%s; w=%s
systemctl show -p NRestarts -p ActiveState -p MainPID "$u" || exit 3
echo "now=$(date +%%s%%N)"
awk -v n="$n" '$3 == n { print "inc=" $1 " " $2 }' "$w/owned" || exit 3
for p in $(awk -v n="$n" '$3 == n { print $1 }' "$w/owned"); do
  [ -f "$w/log/$n.$p.start" ] && echo "start=$p $(cat "$w/log/$n.$p.start")"
  [ -f "$w/log/$n.$p.exit" ] && echo "exit=$p $(cat "$w/log/$n.$p.exit")"
done
exit 0`, shellQuote(unit), shellQuote(name), shellQuote(work))
	out, stderr, code, err := node.Run(ctx, cmd)
	if err != nil || code != 0 {
		return unitView{}, fmt.Errorf("unit %s unreadable (exit %d): %s", unit, code, firstLine(stderr))
	}
	return parseUnitView(out)
}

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
			if len(f) < 2 {
				continue
			}
			ns, _ := strconv.ParseInt(f[len(f)-1], 10, 64)
			for i := range v.starts {
				s := &v.starts[i]
				if s.pid != f[0] {
					continue
				}
				if k == "start" {
					s.startNs = ns
				} else if len(f) == 3 {
					s.exitNs = ns
					if n, err := strconv.Atoi(f[1]); err == nil {
						s.status = n
					}
				}
			}
		}
	}
	if v.nRestarts < 0 || v.active == "" || v.nowNs == 0 {
		return v, fmt.Errorf("systemctl show or the host clock answered incompletely")
	}
	return v, nil
}

// readUnits records, for every held volume, the unit's starts after the
// volume's recorded holder (unit_restart) and a final exit it did not
// restart (holder_exit), and moves the recorded holder to the latest start.
func (e opEnv) readUnits(ctx context.Context, actx *tr.ActionContext, node runner) (int, error) {
	pol, err := loadUnitPolicy(ctx, actx, node, e)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, name := range strings.Fields(actx.Vars[specOrderVar]) {
		v, err := loadVolume(actx, name)
		if err != nil {
			return n, err
		}
		if !held(v) || v.PID == "" {
			continue
		}
		if v.Extra == nil {
			v.Extra = map[string]string{}
		}
		hname := unitHolderName(v)
		unit := holderUnitName(e.owner, hname)
		uv, err := readUnitView(ctx, node, e.work, unit, hname)
		if err != nil {
			return n, err
		}
		hist := actx.History.Now()
		at := func(ns int64) int64 { return hist - (uv.nowNs - ns) }
		cur := -1
		for i, s := range uv.starts {
			if s.pid == v.PID && s.start == v.PIDStart {
				cur = i
			}
		}
		if cur < 0 {
			return n, fmt.Errorf("%s: its recorded holder (pid %s, start %s) is not in the ledger as %s", name, v.PID, v.PIDStart, hname)
		}
		for j := cur + 1; j < len(uv.starts); j++ {
			old, nw := uv.starts[j-1], uv.starts[j]
			r := map[string]any{"volume": name, "unit": unit, "source": "systemd", "restart_sec": pol.RestartSec,
				"old_pid": old.pid, "old_start": old.start, "new_pid": nw.pid, "new_start": nw.start,
				"n_restarts": uv.nRestarts, "starts_in_ledger": len(uv.starts)}
			if old.status >= 0 {
				r["exit_status"], r["exit_ts"], r["due_ts"] = old.status, at(old.exitNs), at(old.exitNs)+pol.restartSec().Nanoseconds()
			} else {
				r["detail"] = "no exit record of the earlier start (WORK/log/" + hname + "." + old.pid + ".exit)"
			}
			if nw.startNs > 0 {
				r["launch_ts"] = at(nw.startNs)
			}
			if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "unit_restart", Volume: name, Result: r}); err != nil {
				return n, err
			}
			actx.Log("  unit_restart(%s): %s exit %v, pid %s -> %s", name, unit, r["exit_status"], old.pid, nw.pid)
			n++
			v.PID, v.PIDStart = nw.pid, nw.start
			v.Extra["exit_file"] = e.work + "/log/" + hname + "." + nw.pid + ".exit"
		}
		// The latest start exited and the unit will not start it again
		// (inactive or failed: a prevented status, a clean exit, or the
		// start limit): one holder_exit, once per start.
		last := uv.starts[len(uv.starts)-1]
		if last.status >= 0 && (uv.active == "inactive" || uv.active == "failed") && v.Extra["unit_exit_seen"] != last.pid {
			r := map[string]any{"volume": name, "unit": unit, "source": "systemd", "pid": last.pid, "start": last.start,
				"exit_status": last.status, "exit_ts": at(last.exitNs), "active_state": uv.active, "n_restarts": uv.nRestarts}
			if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "holder_exit", Volume: name, Result: r}); err != nil {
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
	if opParam(act, actx, "holder_unit") == "" {
		return nil, fmt.Errorf("v3_unit_restarts: no holder_unit: the holders are not units")
	}
	n, err := e.readUnits(ctx, actx, node)
	if err != nil {
		return nil, fmt.Errorf("v3_unit_restarts: %w", err)
	}
	return map[string]string{"value": tr.OutcomeOK, "restarts": strconv.Itoa(n)}, nil
}

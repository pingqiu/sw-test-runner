package v3block

// v3_op_force_move (T8 G3b, F4): one `sw-block ops workspace force-move` of a
// volume to the other host, or its --dry-run preview, recorded in the
// history contract of the FM checker (checks.json net_cut: verb force_move,
// args {target_host, dry_run (a JSON boolean), request, confirm}; on an
// admitted move result kept_gen, kept_lsn, new_epoch, new_host and
// new_replica (host 1's holder identity, FM's check of its first HEAD); on a refusal before the
// barrier result reason "barrier" with the "admissible at" text in detail).
//
// Params: volume, epoch (the expected epoch, retyped into --confirm-forced
// V@EPOCH), target_host, target_data, target_ctrl, dry_run (required,
// exactly true or false: anything else is refused locally, nothing sent),
// request (default <volume>-force-<epoch>).
//
// The product's answers (cmd/sw-block/workspace.go at the runner's pin):
// a move issued prints "forced move issued: volume V request R: r@E on H ->
// r@E2 on H2 (kept HEAD gen G, remote LSN L)" (:215) and exits 0, or exits
// 4 when the move is issued but its lost range is not proven (:171-177); a
// refusal exits 1 and prints "admissible at <RFC3339Nano>, master clock" when
// the barrier is the reason (:179-183); 2 refused locally, nothing sent; 3
// unknown; 5 not authorized, nothing done (:15-22). The --dry-run preview
// exits 0 whatever its verdict (:219-255): "forced move admitted" or "forced
// move not admitted[: reason]", and "admissible at ..., master clock" while
// the barrier holds. A preview that is not admitted is recorded REFUSED (the
// master would refuse the move now): FM fails a move answered ok before the
// barrier, a dry run included.

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

func init() {
	opIDs["force_move"] = "HolderInterface.ForcedMove"
}

var (
	forceIssuedRE      = regexp.MustCompile(`(?m)^forced move issued: volume (\S+) request (\S+): (\S+)@(\d+) on (\S+) -> (\S+)@(\d+) on (\S+) \(kept HEAD gen (\d+), remote LSN (\d+)\)\r?$`)
	forceAdmissibleRE  = regexp.MustCompile(`admissible at (\S+), master clock`)
	forcePreviewRE     = regexp.MustCompile(`(?m)^forced move (admitted|not admitted)(?:: (.*?))?\r?$`)
	forceBarrierReason = "barrier"
	// The lost range's readout (core/rpc/wsclient/wsclient.go Readout): the
	// LSN at or below which writes are preserved, and the master-clock time
	// before which the old holder's acknowledged writes above it may be lost.
	forceLostRE    = regexp.MustCompile(`writes with LSN <= (\d+) are preserved; writes acknowledged by \S+ after that and before (\S+), master clock, may be lost`)
	forceNoImageRE = regexp.MustCompile(`no remote image exists: everything written by \S+ is lost\.`)
)

// forceMoveOutcome maps one force-move answer (its exit code, stdout and
// stderr) to the history's outcome and result. volume and request name the
// attempt: an issued line that names another volume or request is unknown,
// never this move.
func forceMoveOutcome(dryRun bool, volume, request string, exit int, stdout, stderr string) (string, map[string]any) {
	res := map[string]any{"exit": exit}
	both := stdout + "\n" + stderr
	barrier := func() {
		if m := forceAdmissibleRE.FindStringSubmatch(both); m != nil {
			res["reason"] = forceBarrierReason
			if t, err := time.Parse(time.RFC3339Nano, m[1]); err == nil {
				res["admissible_at_ns"] = t.UnixNano()
			}
		}
	}
	detail := strings.TrimSpace(firstLine(strings.TrimSpace(stderr)))
	if dryRun {
		if exit != 0 {
			return forceExitOutcome(exit, res, both, detail, barrier)
		}
		m := forcePreviewRE.FindStringSubmatch(stdout)
		if m == nil {
			res["detail"] = "the preview names no verdict: " + firstLine(stdout)
			return tr.OutcomeUnknown, res
		}
		res["preview"] = m[1]
		if m[1] == "admitted" {
			return tr.OutcomeOK, res
		}
		res["detail"] = strings.TrimSpace("forced move not admitted: " + m[2])
		if a := forceAdmissibleRE.FindString(stdout); a != "" {
			res["detail"] = res["detail"].(string) + "; " + a
		}
		res["reason"] = "not_admitted"
		barrier()
		return tr.OutcomeRefused, res
	}
	switch exit {
	case 0, 4:
		m := forceIssuedRE.FindStringSubmatch(stdout)
		if m == nil || m[1] != volume || m[2] != request {
			res["detail"] = "the answer does not name this move: " + firstLine(stdout)
			return tr.OutcomeUnknown, res
		}
		gen, gerr := strconv.ParseUint(m[9], 10, 64)
		lsn, lerr := strconv.ParseUint(m[10], 10, 64)
		newEpoch, eerr := strconv.ParseUint(m[7], 10, 64)
		if gerr != nil || lerr != nil || eerr != nil {
			res["detail"] = "the issued line's numbers do not parse: " + firstLine(stdout)
			return tr.OutcomeUnknown, res
		}
		res["kept_gen"], res["kept_lsn"], res["new_epoch"], res["new_host"], res["new_replica"] = gen, lsn, newEpoch, m[8], m[6]
		res["lost_range_proven"] = exit == 0
		// The declared loss (C1 and DUR exclude it, FM counts it): writes
		// above lost_after_lsn acknowledged before lost_until_ns may be lost;
		// lost_all when no remote image existed. Absent: not printed.
		if m := forceLostRE.FindStringSubmatch(stdout); m != nil {
			if after, err := strconv.ParseUint(m[1], 10, 64); err == nil {
				res["lost_after_lsn"] = after
			}
			if t, err := time.Parse(time.RFC3339Nano, m[2]); err == nil {
				res["lost_until_ns"] = t.UnixNano()
			}
		} else if forceNoImageRE.MatchString(stdout) {
			res["lost_all"] = true
		}
		if exit == 4 {
			res["detail"] = "the move is issued; its lost range is not proven: " + detail
		}
		return tr.OutcomeOK, res
	}
	return forceExitOutcome(exit, res, both, detail, barrier)
}

// forceExitOutcome maps a non-zero, non-issued exit: 1 refused by the
// master (the barrier when "admissible at" is printed), 2 refused locally
// and 5 not authorized (nothing sent or done), anything else unknown.
func forceExitOutcome(exit int, res map[string]any, both, detail string, barrier func()) (string, map[string]any) {
	res["detail"] = detail
	switch exit {
	case 1:
		res["reason"] = "refused"
		barrier()
		if a := forceAdmissibleRE.FindString(both); a != "" && !strings.Contains(detail, "admissible at") {
			res["detail"] = detail + "; " + a
		}
		return tr.OutcomeRefused, res
	case 2:
		res["reason"] = "refused_locally"
		return tr.OutcomeRefused, res
	case 5:
		res["reason"] = "not_authorized"
		return tr.OutcomeRefused, res
	}
	return tr.OutcomeUnknown, res
}

// orDefault is v, or def when v is empty.
func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// forceMoveArgs are the command's arguments; "" means refused before any
// command (a missing parameter).
func forceMoveArgs(master, volume, epoch, host, data, ctrl, request string, dryRun bool) ([]string, string) {
	for _, p := range [][2]string{{"master", master}, {"volume", volume}, {"epoch", epoch}, {"target_host", host}, {"target_data", data}, {"target_ctrl", ctrl}, {"request", request}} {
		if p[1] == "" {
			return nil, p[0] + " is required: nothing sent"
		}
	}
	if !digits.MatchString(epoch) {
		return nil, fmt.Sprintf("epoch %q is not a number: nothing sent", epoch)
	}
	args := []string{"ops", "workspace", "force-move", "--master", master, "--volume", volume, "--target-host", host, "--target-data", data,
		"--target-ctrl", ctrl, "--request-id", request, "--confirm-forced", volume + "@" + epoch}
	if dryRun {
		args = append(args, "--dry-run")
	}
	return args, ""
}

func v3OpForceMove(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_op_force_move")
	if err != nil {
		return nil, err
	}
	volume, epoch := optionalParam(act, "volume"), optionalParam(act, "epoch")
	host, data, ctrl := optionalParam(act, "target_host"), optionalParam(act, "target_data"), optionalParam(act, "target_ctrl")
	// From the volume's own state when it is one of the run's: the move's
	// target is its other host, the epoch its current one; FM reads the
	// target as its host label (host1), the server id is recorded beside it.
	label := host
	v, _ := loadVolume(actx, volume)
	to := -1
	if v != nil && len(v.Hosts) == 2 && v.Cur >= 0 && v.Cur < 2 {
		to = 1 - v.Cur
		t := v.Hosts[to]
		host, data, ctrl = orDefault(host, t.Server), orDefault(data, t.Data), orDefault(ctrl, t.Ctrl)
		if epoch == "" && v.Epoch > 0 {
			epoch = strconv.FormatUint(v.Epoch, 10)
		}
		moved := *v
		moved.Cur = to
		if l := hostLabel(actx, &moved); l != "" {
			label = l
		} else {
			label = host
		}
	}
	// dry_run is required and exactly true or false: a misspelt or
	// unresolved value must never select the authority-moving command.
	rawDry := optionalParam(act, "dry_run")
	dryRun, dryOK := map[string]bool{"true": true, "false": false}[rawDry]
	request := optionalParam(act, "request")
	if request == "" && volume != "" && epoch != "" {
		request = volume + "-force-" + epoch
	}
	args := map[string]any{"target_host": label, "target_server": host, "request": request, "confirm": volume + "@" + epoch}
	if dryOK {
		args["dry_run"] = dryRun
	} else {
		args["dry_run_param"] = rawDry
	}
	return recordBounded(ctx, actx, e, "force_move", volume, args, func(ctx context.Context) (string, map[string]any) {
		if !dryOK {
			return tr.OutcomeRefused, map[string]any{"detail": fmt.Sprintf("dry_run %q is not true or false: nothing sent", rawDry), "reason": "refused_locally"}
		}
		argv, why := forceMoveArgs(e.master, volume, epoch, host, data, ctrl, request, dryRun)
		if why != "" {
			return tr.OutcomeRefused, map[string]any{"detail": why, "reason": "refused_locally"}
		}
		stdout, stderr, code, err := node.Run(ctx, e.cliEnv()+shellQuote(e.cli())+" "+strings.Join(quoteAll(argv), " "))
		if err != nil {
			return tr.OutcomeUnknown, map[string]any{"detail": "the command did not run to an answer: " + err.Error()}
		}
		out, res := forceMoveOutcome(dryRun, volume, request, code, stdout, stderr)
		if out == tr.OutcomeOK && !dryRun && v != nil && to >= 0 {
			// Authority moved: the volume is host 1's now (attach starts its
			// holder there); host 0's holder is kept for its exit record.
			if v.Extra == nil {
				v.Extra = map[string]string{}
			}
			v.Extra["moved_from_pid"], v.Extra["moved_from_start"], v.Extra["moved_from_host"] = v.PID, v.PIDStart, strconv.Itoa(v.Cur)
			v.Extra["moved_from_argv"], v.Extra["moved_from_exit_file"] = v.Extra["launch_argv"], v.Extra["exit_file"]
			v.Cur, v.PID, v.PIDStart = to, "", ""
			// The epoch stays the one before the move: host 1's attach must
			// serve ABOVE it (its min_epoch), and its holder serves at the
			// move's new epoch (kept beside, moved_epoch); the attach records
			// the epoch it then serves at.
			if ep, ok := res["new_epoch"].(uint64); ok {
				v.Extra["moved_epoch"] = strconv.FormatUint(ep, 10)
			}
			saveVolume(actx, v)
		}
		return out, res
	})
}

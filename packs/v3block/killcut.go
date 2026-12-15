package v3block

// T5's cut crash cells: the status sign times the kill; only the ordered
// pre-kill status plus unchanged pre-Start HEAD establishes coverage. HEAD
// Position is the layout's remote durable LSN (not the local WAL's H).
import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

type cutCrashStatus struct {
	CurrentCut *struct {
		Phase string `json:"phase"`
	}
	Stats struct{ StagedChunks, CutSeq *uint64 }
}
type cutCrashHead struct{ Gen, Position *uint64 }

// cutCrashSampleMS is the default pause, in milliseconds, after each status
// sample that shows no in-flight cut, before the next HEAD read and status
// sample. The step's sample_ms param replaces it (1..1000): S1's old-build
// trigger reads counters, which a short cut can rise and commit between two
// samples. The pause is the observer's whole knob; the two typed HEAD reads
// still judge coverage.
const cutCrashSampleMS = 20

// cutCrashPause waits between samples; tests record the interval.
var cutCrashPause = pause

// cutCrashSampleInterval is the step's pause between samples: sample_ms when
// given, else cutCrashSampleMS.
func cutCrashSampleInterval(act tr.Action) (time.Duration, bool, error) {
	raw := optionalParam(act, "sample_ms")
	if raw == "" {
		return cutCrashSampleMS * time.Millisecond, false, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || !digits.MatchString(raw) || n < 1 || n > 1000 {
		return 0, false, fmt.Errorf("sample_ms %q: whole milliseconds in 1..1000", raw)
	}
	return time.Duration(n) * time.Millisecond, true, nil
}

// The same ordinary typed action, with a private variable map, runs beside
// the observer. Tests replace the call with a bounded typed operation.
var cutCrashRun = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) error {
	_, err := blockActions.Handler("v3_op_cut")(ctx, actx, act)
	return err
}

func cutCrashInFlight(mode string, previous, last *cutCrashStatus) bool {
	if last == nil {
		return false
	}
	if mode == "current" {
		return last.CurrentCut != nil && last.CurrentCut.Phase != ""
	}
	if mode != "counters" || previous == nil {
		return false
	}
	p, l := previous.Stats, last.Stats
	return p.StagedChunks != nil && l.StagedChunks != nil && p.CutSeq != nil && l.CutSeq != nil &&
		*l.StagedChunks > *p.StagedChunks && *l.CutSeq == *p.CutSeq
}

func cutCrashUnpublished(before, after *cutCrashHead) bool {
	return before != nil && after != nil && before.Gen != nil && after.Gen != nil &&
		before.Position != nil && after.Position != nil && *before.Gen == *after.Gen && *before.Position == *after.Position
}

func cutCrashRead(ctx context.Context, node runner, cmd string, out any) (any, error) {
	stdout, stderr, code, err := node.Run(ctx, cmd)
	if err != nil || code != 0 {
		return map[string]any{"stdout": stdout, "stderr": stderr, "exit": code}, fmt.Errorf("read exit %d: %v %s", code, err, firstLine(stderr))
	}
	raw := json.RawMessage(stdout)
	if err := json.Unmarshal(raw, out); err != nil {
		return map[string]any{"malformed_json": stdout}, err
	}
	return raw, nil
}

// cutCrashNow is the clock of the status cadence (the time of each status
// read). A test replaces it: two reads in a row can share a timestamp on a
// coarse or loaded clock.
var cutCrashNow = time.Now

func v3OpKillCut(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_op_kill_cut")
	if err != nil {
		return nil, err
	}
	process, mode := optionalParam(act, "process"), optionalParam(act, "trigger")
	if mode != "current" && mode != "counters" {
		return nil, fmt.Errorf("trigger must be current or counters")
	}
	interval, given, err := cutCrashSampleInterval(act)
	if err != nil {
		return nil, err
	}
	p, why := resolveProc(ctx, actx, node, e, process)
	args := p.args(process)
	args["signal"], args["during"], args["trigger"] = "KILL", "cut", mode
	if given {
		args["sample_ms"] = interval.Milliseconds()
	}
	return recordBounded(ctx, actx, e, "kill", "", args, func(ctx context.Context) (outcome string, result map[string]any) {
		res := map[string]any{"not_exercised": true}
		miss := func(why string) (string, map[string]any) { res["detail"] = why; return tr.OutcomeUnknown, res }
		if why != "" || p.vol == nil || p.PID == "" || p.vol.Cur < 0 || p.vol.Cur >= len(p.vol.Hosts) {
			return miss("no recorded live holder: " + why)
		}
		v := p.vol
		var lastSample time.Time
		var samples, maxGap int64
		statusCmd := "curl -fsS --max-time 2 " + shellQuote("http://"+v.Hosts[v.Cur].Status+"/status/durable?volume="+v.Name)
		headCmd := strings.Join(quoteAll([]string{e.cli(), "ops", "chunk", "show", "--volume", v.Name, "--master", e.master, "--chunk-filer", e.filer, "--chunk-path", e.chunkPath, "--timeout", "5s"}), " ")
		readStatus := func() (*cutCrashStatus, any, error) {
			var d struct {
				Volumes []struct {
					VolumeID string
					Chunk    *cutCrashStatus
				}
			}
			raw, err := cutCrashRead(ctx, node, statusCmd, &d)
			now := cutCrashNow()
			if !lastSample.IsZero() {
				gap := now.Sub(lastSample).Nanoseconds()
				maxGap = max(maxGap, gap)
				res["status_gap_last_ns"], res["status_gap_max_ns"] = gap, maxGap
			}
			lastSample = now
			samples++
			res["status_samples"] = samples
			if err != nil {
				return nil, raw, err
			}
			var found *cutCrashStatus
			matches := 0
			for _, st := range d.Volumes {
				if st.VolumeID == v.Name {
					matches++
					if matches > 1 {
						return nil, raw, fmt.Errorf("duplicate volume")
					}
					found = st.Chunk
				}
			}
			if found == nil {
				return nil, raw, fmt.Errorf("chunk status absent")
			}
			return found, raw, nil
		}
		previous, raw, err := readStatus()
		previousRaw := raw
		res["baseline_status"] = raw
		if err != nil {
			return miss(err.Error())
		}
		// The ordinary typed cut retains its own invoke/complete pair. Its
		// private vars cannot race the fault's process-state update. Join it
		// before returning, including when the observation misses its window.
		child := *actx
		child.Vars = maps.Clone(actx.Vars)
		cutCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			done <- cutCrashRun(cutCtx, &child, tr.Action{Action: "v3_op_cut", Node: act.Node, Params: map[string]string{"volume": v.Name}})
		}()
		defer func() {
			cancel()
			if err := <-done; err != nil {
				outcome = tr.OutcomeUnknown
				res["not_exercised"], res["exercised"], res["detail"] = true, false, "cut history failed: "+err.Error()
			}
		}()
		end := time.Now().Add(30 * time.Second)
		for ctx.Err() == nil && time.Now().Before(end) {
			// The last HEAD is read BEFORE the last status sample, then the
			// identity-checked signal, then HEAD again while no Start can run.
			var before struct {
				Head *cutCrashHead `json:"head"`
			}
			hraw, err := cutCrashRead(ctx, node, headCmd, &before)
			res["pre_kill_head"] = hraw
			if err != nil {
				return miss(err.Error())
			}
			last, sraw, err := readStatus()
			res["previous_status"], res["last_status"] = previousRaw, sraw
			if err != nil {
				return miss(err.Error())
			}
			if !cutCrashInFlight(mode, previous, last) {
				previous, previousRaw = last, sraw
				if !cutCrashPause(ctx, interval) {
					break
				}
				continue
			}
			stdout, stderr, code, err := node.Run(ctx, killCmd("/proc", p.PID, p.Start))
			res["signal_answer"] = stdout
			if err != nil || code != 0 || !strings.HasPrefix(strings.TrimSpace(stdout), "sent ") {
				return miss(fmt.Sprintf("kill not certified: %v %s", err, stderr))
			}
			argv, err := decodeArgv(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(stdout), "sent ")))
			if err != nil {
				return miss("killed but command line unreadable: " + err.Error())
			}
			p.KilledPID, p.Argv = p.PID, argv
			p.markMasterKill(ctx)
			p.save(actx)
			res["pid"], res["start"], res["killed"] = p.PID, p.Start, true
			if why := waitGone(ctx, node, p.PID, p.Start, 5*time.Second); why != "" {
				return miss(why)
			}
			var after struct {
				Head *cutCrashHead `json:"head"`
			}
			raw, err := cutCrashRead(ctx, node, headCmd, &after)
			res["before_first_start_head"] = raw
			if err != nil {
				return miss(err.Error())
			}
			if !cutCrashUnpublished(before.Head, after.Head) {
				return miss("HEAD changed or missing: kill after publication, not exercised")
			}
			res["not_exercised"], res["exercised"] = false, true
			res["in_flight_inferred"] = mode == "counters"
			if mode == "counters" {
				res["detail"] = "S1 inferred staging sign (StagedChunks rose, CutSeq unchanged), plus unchanged unpublished HEAD; not a direct in-flight report"
			}
			return tr.OutcomeOK, res
		}
		return miss("no in-flight status sample before the kill window ended")
	})
}

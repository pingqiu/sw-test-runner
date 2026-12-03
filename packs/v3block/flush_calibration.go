package v3block

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	tr "github.com/pingqiu/sw-test-runner"
)

// minCalibrationRuns is the fewest timed runs a calibration may take (checkers/pause_flatness.py counts no fewer).
const minCalibrationRuns = 50

// v3FlushCalibration runs scenarios/v3block/flush-calibration.sh in the volume's current host's durable root, the
// directory the holder's --durable-root names (opEnv.durableRoot, the one derivation of it), so the measurement is
// made where the holder's WAL lives. mode calibrate (before the holder starts) makes that directory as the start
// makes it and times runs of a 1 MiB O_DIRECT write with fdatasync there; mode identify (after the holder starts)
// records the directory's filesystem identity, which checkers/pause_flatness.py requires the calibration to match.
// It is the runner's measurement, not a product operation: no history record. Params: volume, mode (calibrate or
// identify), script (the script's absolute path), out (an absolute path), runs (calibrate; at least 50).
func v3FlushCalibration(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, v, err := opBegin(actx, act, "v3_flush_calibration")
	if err != nil {
		return nil, err
	}
	mode := optionalParam(act, "mode")
	runs := 0
	if mode == "calibrate" {
		if runs, err = strconv.Atoi(optionalParam(act, "runs")); err != nil {
			return nil, fmt.Errorf("v3_flush_calibration: runs %q is not a number", optionalParam(act, "runs"))
		}
	}
	h := v.Hosts[v.Cur]
	cmd, err := flushCalibrationCmd(e, h, mode, opParam(act, actx, "script"), opParam(act, actx, "out"), runs)
	if err != nil {
		return nil, err
	}
	stdout, stderr, code, err := node.Run(ctx, cmd)
	if err != nil || code != 0 {
		return nil, fmt.Errorf("v3_flush_calibration(%s, %s): exit %d %v: %s", v.Name, mode, code, err, firstLine(stderr))
	}
	actx.Log("  v3_flush_calibration(%s, %s): %s", v.Name, mode, firstLine(stdout))
	return map[string]string{"value": "ok"}, nil
}

// flushCalibrationCmd is the command of one calibration step in the durable root of host h.
func flushCalibrationCmd(e opEnv, h vsHost, mode, script, out string, runs int) (string, error) {
	if !absPathRe.MatchString(script) || !absPathRe.MatchString(out) {
		return "", fmt.Errorf("v3_flush_calibration: script %q and out %q must be absolute paths", script, out)
	}
	root := e.durableRoot(h)
	if strings.Contains(root, "{{") || !strings.HasPrefix(root, "/") {
		return "", fmt.Errorf("v3_flush_calibration: durable root %q is not an absolute path", root)
	}
	switch mode {
	case "calibrate":
		if runs < minCalibrationRuns {
			return "", fmt.Errorf("v3_flush_calibration: runs %d (at least %d)", runs, minCalibrationRuns)
		}
		return fmt.Sprintf("mkdir -p %s && bash %s %s %s %d", shellQuote(root), shellQuote(script), shellQuote(root), shellQuote(out), runs), nil
	case "identify":
		// the holder made its directory: identify does not make it
		return fmt.Sprintf("bash %s --identify-only %s %s", shellQuote(script), shellQuote(root), shellQuote(out)), nil
	}
	return "", errors.New("v3_flush_calibration: mode calibrate or identify")
}

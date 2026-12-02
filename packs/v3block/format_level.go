package v3block

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

// formatLevelObserves is the model state the reading observes: FormatGate.level, the master's durable, raise-only
// cluster format level. A reading is an observation of that state, not an action, so its record carries no op (op is
// the Module.Action of an operation, opIDs); the state is named in its result as "observes".
const formatLevelObserves = "FormatGate.level"

// formatLevelLine is the product's whole answer on success: `sw-block cluster format-level` prints "format level N"
// and exits 0.
var formatLevelLine = regexp.MustCompile(`^format level (0|[1-9][0-9]*)$`)

// v3OpFormatLevel reads the cluster's store format level from the master with the product's command, `sw-block
// cluster format-level --master ADDR`, and records it in the history as an observation of FormatGate.level (verb
// format_level, no volume, no op; result observes FormatGate.level): a fact for the checkers
// (checkers/format_level.py), never a verdict. Params: at (start: after the master is up, before any volume is
// created; end: after the last operation); bin_dir, master and client from params or vars.
func v3OpFormatLevel(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, errors.New("v3_op_format_level: no history (typed operations run only with a run bundle)")
	}
	node, err := actions.GetNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("v3_op_format_level: %w", err)
	}
	e := opEnv{bin: opParam(act, actx, "bin_dir"), master: opParam(act, actx, "master"), client: opParam(act, actx, "client")}
	for _, f := range []string{e.bin, e.master, e.client} {
		if strings.Contains(f, "{{") {
			return nil, fmt.Errorf("v3_op_format_level: unresolved configuration %q", f)
		}
	}
	if e.bin == "" || e.master == "" {
		return nil, errors.New("v3_op_format_level: bin_dir and master are required (params or vars)")
	}
	if e.client == "" {
		e.client = "c1"
	}
	return observeFormatLevel(ctx, actx, node, e, optionalParam(act, "at"))
}

// observeFormatLevel takes one reading and records it as an observation.
func observeFormatLevel(ctx context.Context, actx *tr.ActionContext, node runner, e opEnv, at string) (map[string]string, error) {
	if at != "start" && at != "end" {
		return nil, fmt.Errorf("v3_op_format_level: at %q (start or end)", at)
	}
	res := readFormatLevel(ctx, node, e, at)
	res["observes"] = formatLevelObserves
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: e.client, Verb: "format_level", Result: res}); err != nil {
		return nil, err
	}
	actx.Log("  v3_op_format_level(%s): %v", at, res)
	return map[string]string{"value": res["answer"].(string)}, nil
}

// readFormatLevel runs the product's command and maps its answer: ok, with format_level, only on exit 0 and exactly
// the line "format level N"; exit 0 with anything else is unknown, and so is a nonzero exit (1: the master did not
// answer; 2: usage): the product has no typed refusal for this read. The answer's exit code and output are kept.
func readFormatLevel(ctx context.Context, node runner, e opEnv, at string) map[string]any {
	stdout, stderr, code, err := node.Run(ctx, fmt.Sprintf("%s cluster format-level --master %s", shellQuote(e.cli()), shellQuote(e.master)))
	res := map[string]any{"at": at, "exit": code, "output": firstLines(stdout, 4)}
	switch {
	case err != nil:
		res["answer"], res["detail"] = tr.OutcomeUnknown, "the command did not run: "+err.Error()
	case code != 0:
		res["answer"], res["detail"] = tr.OutcomeUnknown, fmt.Sprintf("exit %d: %s", code, firstLine(strings.TrimSpace(stderr)))
	default:
		lines := strings.Split(strings.TrimRight(stdout, "\r\n"), "\n")
		m := formatLevelLine.FindStringSubmatch(strings.TrimRight(lines[0], "\r"))
		if len(lines) != 1 || m == nil {
			res["answer"], res["detail"] = tr.OutcomeUnknown, fmt.Sprintf("exit 0 without one line \"format level N\": %q", firstLines(stdout, 4))
			break
		}
		n, perr := strconv.Atoi(m[1])
		if perr != nil {
			res["answer"], res["detail"] = tr.OutcomeUnknown, "format level "+m[1]+": "+perr.Error()
			break
		}
		res["answer"], res["format_level"] = tr.OutcomeOK, n
	}
	return res
}

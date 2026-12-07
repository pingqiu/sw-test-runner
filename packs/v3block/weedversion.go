package v3block

// v3_weed_version: one observe record weed_version, the store's version as
// the run's weed binary reports it (WEED version), beside the version the
// scenario declares. The capacity cell's timings (U5, a put refused just
// after the store add) were measured on named weed versions, so a stated
// version must be a checked one: the overload judge's VERSION line compares
// the two and reads another version, or none read, as UNKNOWN (environment:
// version). The step decides nothing itself.
//
// The version is the first number after the word version in the binary's
// answer (weed prints "version 30GB 4.56 <commit> linux amd64"; the size
// tag is optional). An answer with no such number, or a command that does
// not run, is recorded with version "" (and the exit code and the first
// line of its error), so the record exists whatever the binary answered.
//
// Params: weed (the binary, an absolute path), declared (the scenario's
// version, digits and dots).

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

var (
	weedVersionOf   = regexp.MustCompile(`\bversion\s+(?:[0-9]+[KMGT]B\s+)?([0-9]+\.[0-9]+(?:\.[0-9]+)?)\b`)
	weedVersionDecl = regexp.MustCompile(`^[0-9]+\.[0-9]+(\.[0-9]+)?$`)
)

// weedVersionBound bounds the version command.
const weedVersionBound = 30 * time.Second

func v3WeedVersion(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	const action = "v3_weed_version"
	if actx.History == nil {
		return nil, fmt.Errorf("%s: no history (a run bundle is needed)", action)
	}
	weed, declared := optionalParam(act, "weed"), optionalParam(act, "declared")
	if !strings.HasPrefix(weed, "/") {
		return nil, fmt.Errorf("%s: weed %q: the binary's absolute path", action, weed)
	}
	if !weedVersionDecl.MatchString(declared) {
		return nil, fmt.Errorf("%s: declared %q: a version (digits and dots)", action, declared)
	}
	node, err := opNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", action, err)
	}
	cctx, cancel := context.WithTimeout(ctx, weedVersionBound)
	defer cancel()
	stdout, stderr, code, rerr := node.Run(cctx, shellQuote(weed)+" version")
	res := map[string]any{"declared": declared, "version": "", "output": firstLine(stdout)}
	if rerr != nil || code != 0 {
		res["exit_code"] = code
		res["error"] = firstLine(stderr)
		if rerr != nil {
			res["error"] = rerr.Error()
		}
	} else if m := weedVersionOf.FindStringSubmatch(stdout); m != nil {
		res["version"] = m[1]
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "weed_version", Result: res}); err != nil {
		return nil, fmt.Errorf("%s: %w", action, err)
	}
	return map[string]string{"value": tr.OutcomeOK, "version": res["version"].(string)}, nil
}

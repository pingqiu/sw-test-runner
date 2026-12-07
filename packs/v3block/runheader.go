package v3block

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// runHeaderFields are the run settings v3_run_header records, each a step
// param (empty allowed) a checker reads and no other step records.
var runHeaderFields = []string{"product_loop_interval"}

// runHeaderOptional are the settings recorded only when a step gives them:
// deviation, the scenario's declared departure from the product's normal
// setup that a reader of the result must see (T8's single-host relay: the
// holder-host identity check not exercised); variant and gen_seed, a T8
// loss run's draw (loss_kill or loss_live) and the seed it came from;
// tls_fingerprints, the sha256 fingerprints of a mutual-TLS run's
// certificates (never a key); scale_pattern and build_tags, a V0 scale run's
// data pattern (zero or perchunk) and the go build tags its product
// binaries were built with (a lab-only tag lifts product limits);
// product_sha and runner_sha, the builds of record: the product commit the
// run's binaries were built from and the runner checkout's commit, each a
// lowercase hex commit id (7 to 64 digits, as git prints it) or refused.
// upgrade_cell, the v1.1 upgrade scenario's cell, from which UP reads which
// rows the run exercises (rolling, finalize: the format gate's).
// scenario, scenario_sha256 and box_class, with product_sha, runner_sha and
// gen_seed the run's identity, by which a chaos cell's twin is shown to be
// its fault run's twin: the scenario file and the hash of its content (the
// run bundle's, given to the scenario as scenario_file and scenario_sha256;
// 64 lowercase hex digits) and the class of box the run ran on; none of
// them may hold a space or an unresolved template.
var runHeaderOptional = []string{"deviation", "variant", "gen_seed", "tls_fingerprints", "scale_pattern", "build_tags", "product_sha", "runner_sha", "upgrade_cell", "scenario", "scenario_sha256", "box_class"}

// runHeaderWords are the optional fields that must be one word (no space,
// no unresolved template) when set.
var runHeaderWords = map[string]bool{"scenario": true, "scenario_sha256": true, "box_class": true}

// sha256Hex is a SHA-256 as lowercase hex.
var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// runHeaderGiven are the settings recorded whenever a step gives the param,
// empty included: upgrade_back, the v1.1 upgrade scenario's back cell, where
// "" declares a run with no back cell (gate row 2), so UP reads the back
// cell's items as not applicable rather than unexercised.
var runHeaderGiven = []string{"upgrade_back"}

// runHeaderSHAs are the optional fields that must be a commit id when set.
var runHeaderSHAs = map[string]bool{"product_sha": true, "runner_sha": true}

// commitID is a git commit id as git prints it (an abbreviated one too).
var commitID = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// The master's clock against the runner's (the architect's ruling on a
// forced move's lost range, whose end is a master-clock time compared with
// acknowledgments the runner stamps): master_same_host, "true" when the
// master runs on the runner's host (one clock: compared directly), "false"
// when not; then master_clock_offset_ns (the master's clock minus the
// runner's, measured) and master_clock_offset_err_ns (its uncertainty, at
// least 0). Recorded typed (a bool, integers) when a step gives them; a
// value that does not parse refuses the step.
var runHeaderClock = []string{"master_same_host", "master_clock_offset_ns", "master_clock_offset_err_ns"}

// The master's lease settings (the expectation rows' fact lease: the
// holder's validity H = min(TTL, TTL - skew/2)): workspace_ttl (the
// product's workspace lease TTL, core/authority/authority.go workspaceTTL;
// no flag sets it) and workspace_max_clock_skew (the master's
// --workspace-max-clock-skew), each a positive Go duration the scenario
// passes to the master too, recorded as workspace_ttl_ns and
// workspace_max_clock_skew_ns. A value that is not a positive duration
// refuses the step.
var runHeaderLease = []string{"workspace_ttl", "workspace_max_clock_skew"}

// The retention fact (the expectation rows' fact retention: whether a
// retention policy prunes a volume's snapshots, so an eleventh can succeed
// by pruning): retention_on lists the volumes whose snapshots a retention
// policy prunes, retention_off those it does not, each space separated;
// retention_keep_last lists volume=keep_last pairs (the session's
// retention keeping the last keep_last snapshots) and retention_checkpoint
// the same volumes' session checkpoint modes (per_step, every or none);
// each is true only when keep_last > 0 and the mode is not none (the
// session installs no retention policy with mode none). Recorded as
// retention, volume -> bool, when any is given, with retention_basis
// "declared": the header states the configuration the scenario declares,
// written before the session installs any policy; the installed state is
// the session's own retain_policy completion in the history. A name that
// is not a volume name, listed twice, a keep count that is not an integer
// of 0 or more, a keep count without its checkpoint mode, a mode for no
// keep count, or a mode that is not a session mode refuses the step.
var runHeaderRetention = []string{"retention_on", "retention_off", "retention_keep_last"}

// v3RunHeader writes one observe record run_header: the run's settings a
// checker reads from the history alone. product_loop_interval is the
// master's --lifecycle-product-loop-interval, empty when the loop is off
// (the v1.0.0 standalone default); the unknown-cut placement reads it to
// tell the product moving a volume itself (loop on) from a holder changed
// unasked (loop off). It calls no product command. Each field is a
// required param: a step that leaves one out is refused, not defaulted.
func v3RunHeader(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, fmt.Errorf("v3_run_header: no history (a run bundle is needed)")
	}
	res := map[string]any{}
	for _, k := range runHeaderFields {
		v, ok := act.Params[k]
		if !ok {
			return nil, fmt.Errorf("v3_run_header: param %s is required (empty: off)", k)
		}
		res[k] = v
	}
	for _, k := range runHeaderOptional {
		if v := act.Params[k]; v != "" {
			if runHeaderSHAs[k] && !commitID.MatchString(v) {
				return nil, fmt.Errorf("v3_run_header: %s %q is not a commit id (7 to 64 lowercase hex digits)", k, v)
			}
			if runHeaderWords[k] && (strings.ContainsAny(v, " \t\r\n") || strings.Contains(v, "{{")) {
				return nil, fmt.Errorf("v3_run_header: %s %q is not one word (a space or an unresolved template)", k, v)
			}
			if k == "scenario_sha256" && !sha256Hex.MatchString(v) {
				return nil, fmt.Errorf("v3_run_header: scenario_sha256 %q is not 64 lowercase hex digits", v)
			}
			res[k] = v
		}
	}
	for _, k := range runHeaderGiven {
		if v, ok := act.Params[k]; ok {
			res[k] = v
		}
	}
	for _, k := range runHeaderClock {
		v := strings.TrimSpace(act.Params[k])
		if v == "" {
			continue
		}
		if k == "master_same_host" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return nil, fmt.Errorf("v3_run_header: %s %q is not true or false", k, v)
			}
			res[k] = b
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || (k == "master_clock_offset_err_ns" && n < 0) {
			return nil, fmt.Errorf("v3_run_header: %s %q is not an integer (ns; the uncertainty at least 0)", k, v)
		}
		res[k] = n
	}
	for _, k := range runHeaderLease {
		v := strings.TrimSpace(act.Params[k])
		if v == "" {
			continue
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("v3_run_header: %s %q is not a positive duration", k, v)
		}
		res[k+"_ns"] = int64(d)
	}
	modes := map[string]string{}
	for _, n := range strings.Fields(act.Params["retention_checkpoint"]) {
		name, mode, ok := strings.Cut(n, "=")
		if !ok || (mode != sessionPerStep && mode != sessionEvery && mode != sessionNone) {
			return nil, fmt.Errorf("v3_run_header: retention_checkpoint %q is not volume=mode (%s, %s or %s)", n, sessionPerStep, sessionEvery, sessionNone)
		}
		if _, dup := modes[name]; dup {
			return nil, fmt.Errorf("v3_run_header: volume %s listed twice in retention_checkpoint", name)
		}
		modes[name] = mode
	}
	keeps := map[string]bool{}
	retention := map[string]bool{}
	for _, k := range runHeaderRetention {
		for _, n := range strings.Fields(act.Params[k]) {
			on := k == "retention_on"
			if k == "retention_keep_last" {
				name, keep, ok := strings.Cut(n, "=")
				c, err := strconv.Atoi(keep)
				if !ok || err != nil || c < 0 {
					return nil, fmt.Errorf("v3_run_header: %s %q is not volume=keep_last (an integer of 0 or more)", k, n)
				}
				mode, ok := modes[name]
				if !ok {
					return nil, fmt.Errorf("v3_run_header: retention_keep_last names %s with no retention_checkpoint mode", name)
				}
				n, on = name, c > 0 && mode != sessionNone
				keeps[name] = true
			}
			if !spareRe.MatchString(n) {
				return nil, fmt.Errorf("v3_run_header: %s names %q, not a volume name", k, n)
			}
			if _, dup := retention[n]; dup {
				return nil, fmt.Errorf("v3_run_header: volume %s listed twice in %s", n, strings.Join(runHeaderRetention, " and "))
			}
			retention[n] = on
		}
	}
	for name := range modes {
		if !keeps[name] {
			return nil, fmt.Errorf("v3_run_header: retention_checkpoint names %s with no retention_keep_last", name)
		}
	}
	if len(retention) > 0 {
		res["retention"] = retention
		res["retention_basis"] = "declared"
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "run_header", Result: res}); err != nil {
		return nil, err
	}
	return nil, nil
}

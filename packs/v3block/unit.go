package v3block

// The holder's unit policy, read from the product's shipped unit file at the
// product commit the run built (holder_unit.file in product/checks.json;
// the commit is WORK/product.sha, written by the build step), never re-typed.
// The runner emulates the unit with it (supervise, faults.go); a run that
// does says so in its header (unitHeader), and is not evidence for the
// unit's own behaviour.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const unitPolicyVar = "v3unit_policy"

// unitPolicy is what the runner reads from the unit's [Service] section.
type unitPolicy struct {
	File    string `json:"file"`
	Commit  string `json:"commit"`
	Restart string `json:"restart"`
	// Exit statuses that never restart (RestartPreventExitStatus).
	PreventStatus []int `json:"restart_prevent_exit_status"`
	// Seconds; TimeoutStopSec is -1 when the file does not set it.
	RestartSec     float64 `json:"restart_sec"`
	TimeoutStopSec float64 `json:"timeout_stop_sec"`
}

func (p unitPolicy) restartSec() time.Duration {
	return time.Duration(p.RestartSec * float64(time.Second))
}

// cleanSignals are the signals systemd counts as a clean exit for
// Restart=on-failure: SIGHUP, SIGINT, SIGPIPE, SIGTERM.
var cleanSignals = map[int]bool{1: true, 2: true, 13: true, 15: true}

// restartable: would the unit start the holder again after this wait status?
// A status above 128 is read as death by signal status-128 (the wrapper's
// shell cannot tell it from an exit code above 128).
func (p unitPolicy) restartable(status int) bool {
	for _, s := range p.PreventStatus {
		if s == status {
			return false
		}
	}
	switch p.Restart {
	case "always":
		return true
	case "on-failure":
		clean := status == 0 || (status > 128 && cleanSignals[status-128])
		return !clean
	}
	return false // "no"
}

// parseUnit reads Restart, RestartPreventExitStatus, RestartSec and
// TimeoutStopSec from a unit file's [Service] section. Restart and RestartSec
// must be set; a value the runner cannot emulate is an error, never a guess.
func parseUnit(text string) (unitPolicy, error) {
	p := unitPolicy{TimeoutStopSec: -1}
	keys := map[string]string{}
	section := ""
	var logical []string
	cont := ""
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.HasSuffix(l, "\\") {
			cont += strings.TrimSuffix(l, "\\") + " "
			continue
		}
		logical = append(logical, cont+l)
		cont = ""
	}
	for _, l := range logical {
		l = strings.TrimSpace(l)
		switch {
		case l == "" || l[0] == '#' || l[0] == ';':
			continue
		case l[0] == '[':
			section = l
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if section == "[Service]" && ok {
			keys[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	p.Restart = keys["Restart"]
	switch p.Restart {
	case "no", "always", "on-failure":
	case "":
		return p, fmt.Errorf("unit file sets no Restart in [Service]")
	default:
		return p, fmt.Errorf("unit Restart=%s: the runner emulates only no, always and on-failure", p.Restart)
	}
	for _, f := range strings.Fields(keys["RestartPreventExitStatus"]) {
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 || n > 255 {
			return p, fmt.Errorf("unit RestartPreventExitStatus entry %q: the runner emulates exit statuses only", f)
		}
		p.PreventStatus = append(p.PreventStatus, n)
	}
	rs, ok := keys["RestartSec"]
	if !ok {
		return p, fmt.Errorf("unit file sets no RestartSec in [Service]")
	}
	var err error
	if p.RestartSec, err = systemdSeconds(rs); err != nil {
		return p, fmt.Errorf("unit RestartSec: %w", err)
	}
	if ts, ok := keys["TimeoutStopSec"]; ok {
		if p.TimeoutStopSec, err = systemdSeconds(ts); err != nil {
			return p, fmt.Errorf("unit TimeoutStopSec: %w", err)
		}
	}
	return p, nil
}

var spanRe = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([a-z]*)$`)

// systemdSeconds reads a systemd time span ("5s", "500ms", "1min 30s", "30").
func systemdSeconds(s string) (float64, error) {
	unit := map[string]float64{"": 1, "s": 1, "sec": 1, "second": 1, "seconds": 1, "ms": 1e-3, "msec": 1e-3, "us": 1e-6, "usec": 1e-6,
		"m": 60, "min": 60, "minute": 60, "minutes": 60, "h": 3600, "hr": 3600, "hour": 3600, "hours": 3600}
	f := strings.Fields(s)
	if len(f) == 0 {
		return 0, fmt.Errorf("empty time span")
	}
	total := 0.0
	for _, x := range f {
		m := spanRe.FindStringSubmatch(x)
		if m == nil {
			return 0, fmt.Errorf("time span %q", s)
		}
		k, ok := unit[m[2]]
		if !ok {
			return 0, fmt.Errorf("time span %q: unit %q", s, m[2])
		}
		n, _ := strconv.ParseFloat(m[1], 64)
		total += n * k
	}
	return total, nil
}

// unitFile is the unit's path in the product tree (product/checks.json).
func unitFile() (string, error) {
	var c struct {
		Unit *struct {
			File string `json:"file"`
		} `json:"holder_unit"`
	}
	if json.Unmarshal(checksJSON, &c) != nil || c.Unit == nil || c.Unit.File == "" || strings.Contains(c.Unit.File, "..") || strings.HasPrefix(c.Unit.File, "/") {
		return "", fmt.Errorf("product/checks.json names no holder_unit file")
	}
	return c.Unit.File, nil
}

// readUnitPolicy reads the unit file from the product checkout src at the
// commit WORK/product.sha names. src may be a subdirectory of its repository:
// the unit path is relative to src ("<sha>:./<path>"), not to the root.
func readUnitPolicy(ctx context.Context, node runner, src, work string) (unitPolicy, error) {
	path, err := unitFile()
	if err != nil {
		return unitPolicy{}, err
	}
	if src == "" || work == "" {
		return unitPolicy{}, fmt.Errorf("product_src and work are needed to read the unit file %s", path)
	}
	sha, stderr, code, rerr := node.Run(ctx, "cat "+shellQuote(work+"/product.sha"))
	sha = strings.TrimSpace(sha)
	if rerr != nil || code != 0 || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(sha) {
		return unitPolicy{}, fmt.Errorf("the product commit (%s/product.sha) is unreadable: %s", work, firstLine(stderr))
	}
	text, stderr, code, rerr := node.Run(ctx, fmt.Sprintf("git -C %s show %s", shellQuote(src), shellQuote(sha+":./"+path)))
	if rerr != nil || code != 0 {
		return unitPolicy{}, fmt.Errorf("the unit file %s at %s is unreadable: %s", path, sha, firstLine(stderr))
	}
	p, err := parseUnit(text)
	if err != nil {
		return unitPolicy{}, fmt.Errorf("%s at %s: %w", path, sha, err)
	}
	p.File, p.Commit = path, sha
	return p, nil
}

// unitVars are the run vars the unit is read from, as alternatives: the
// one product checkout, or the two builds' directories and checkouts.
var unitVars = [][]string{{"product_src"}, {"builds", "build_srcs"}}

// unitHolderBinary is the file a holder runs, in the directory every
// process runs from (bin_dir): the unit relaunches it.
const unitHolderBinary = "blockvolume"

// unitBuild is, in a run of two builds (config builds, and build_srcs the
// checkout of each, in the same order), the build whose holder binary is
// in bin_dir now: the one the unit would start. Its checkout and its
// directory (whose product.sha names the commit) are returned; ok false
// in a run of one build.
func unitBuild(ctx context.Context, actx *tr.ActionContext, node runner) (src, dir string, ok bool, err error) {
	builds := strings.Fields(opParamVars(actx, "builds"))
	if len(builds) == 0 {
		return "", "", false, nil
	}
	srcs := strings.Fields(opParamVars(actx, "build_srcs"))
	if len(srcs) != len(builds) {
		return "", "", true, fmt.Errorf("build_srcs names %d checkouts for the %d builds %v", len(srcs), len(builds), builds)
	}
	bin := strings.TrimRight(opParamVars(actx, "bin_dir"), "/")
	if bin == "" || strings.Contains(bin, "{{") {
		return "", "", true, fmt.Errorf("bin_dir is unset: the build the unit would start is not known")
	}
	q := make([]string, len(builds))
	for i, d := range builds {
		q[i] = shellQuote(strings.TrimRight(d, "/"))
	}
	cmd := fmt.Sprintf(`g=$(sha256sum < %[1]s | cut -c1-64) || exit 3; for d in %[2]s; do w=$(awk -v n=%[3]s '$2 == n || $2 == "*" n { print $1 }' "$d/SHA256SUMS" 2>/dev/null); if [ -n "$w" ] && [ "$w" = "$g" ]; then echo "$d"; exit 0; fi; done; echo "no build lists sha256 $g" >&2; exit 4`,
		shellQuote(bin+"/"+unitHolderBinary), strings.Join(q, " "), shellQuote(unitHolderBinary))
	out, stderr, code, rerr := node.Run(ctx, cmd)
	if rerr != nil || code != 0 {
		return "", "", true, fmt.Errorf("the build of %s/%s is not known: %s", bin, unitHolderBinary, firstLine(stderr))
	}
	dir = strings.TrimSpace(out)
	for i, d := range builds {
		if strings.TrimRight(d, "/") == dir {
			return srcs[i], dir, true, nil
		}
	}
	return "", "", true, fmt.Errorf("the build directory %q is not one of %v", dir, builds)
}

// loadUnitPolicy returns the policy of the unit the run plays: read once
// per product commit, from the one product checkout (var product_src, the
// commit in the run's work/product.sha) or, in a run of two builds, from
// the checkout of the build whose holder binary bin_dir holds now (the
// commit in that build's product.sha): the build a relaunch starts. An
// error refuses emulation.
func loadUnitPolicy(ctx context.Context, actx *tr.ActionContext, node runner, e opEnv) (unitPolicy, error) {
	var p unitPolicy
	key := unitPolicyVar
	src, work := actx.Vars["product_src"], e.work
	bsrc, bdir, two, err := unitBuild(ctx, actx, node)
	if err != nil {
		return p, fmt.Errorf("the runner refuses to emulate the holder's unit: %w", err)
	}
	if two {
		key, src, work = unitPolicyVar+"@"+bdir, bsrc, bdir
	}
	if raw := actx.Vars[key]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return p, fmt.Errorf("unit policy state: %w", err)
		}
		return p, nil
	}
	p, err = readUnitPolicy(ctx, node, src, work)
	if err != nil {
		return p, fmt.Errorf("the runner refuses to emulate the holder's unit: %w", err)
	}
	b, _ := json.Marshal(p)
	actx.Vars[key] = string(b)
	return p, nil
}

// unitNotEvidence is the header's sentence for a run that emulated the unit.
const unitNotEvidence = "a unit-emulated run is not evidence for the unit's own behaviour"

// unitHeader is the run header's entry for an emulated unit: the policy as
// read, its cite (the file at the product commit) and the sentence.
func unitHeader(p unitPolicy) map[string]any {
	return map[string]any{"emulated": true, "policy": p, "cite": p.File + " at " + p.Commit, "note": unitNotEvidence}
}

// withUnit returns a run header function that adds the unit entry to what
// base (nil: nothing) adds.
func withUnit(base func(func(string) string) (map[string]any, error), p unitPolicy) func(func(string) string) (map[string]any, error) {
	return func(get func(string) string) (map[string]any, error) {
		h := map[string]any{}
		if base != nil {
			b, err := base(get)
			if err != nil {
				return nil, err
			}
			for k, v := range b {
				h[k] = v
			}
		}
		h["unit"] = unitHeader(p)
		return h, nil
	}
}

// unitForRun reads the policy for a fault run (supervision active), reading
// the product tree only when the run has not read it yet.
func unitForRun(ctx context.Context, actx *tr.ActionContext, act tr.Action) (unitPolicy, error) {
	var node runner
	if actx.Vars[unitPolicyVar] == "" || opParamVars(actx, "builds") != "" {
		n, err := actions.GetNode(actx, act.Node)
		if err != nil {
			return unitPolicy{}, err
		}
		node = n
	}
	return loadUnitPolicy(ctx, actx, node, opEnv{work: opParam(act, actx, "work")})
}

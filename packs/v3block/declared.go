package v3block

// The block product's declared actions (product/actions.json), run by the
// generic executor (package declared). This file supplies only what the
// executor asks a product for: the node, the subject (the runner's record
// of one volume, opVolume) and the outcome table. The actions that stay Go
// handlers are listed in actions.json under "exceptions", each with why.

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/declared"
)

//go:embed product/actions.json
var actionsJSON []byte

// The scripts the description names by path ({"script": ...}), each with
// its own tests (scripts/test_*.py).
//
//go:embed scripts/*.py
var scriptFS embed.FS

// declaredScripts is every script file by its repository path.
func declaredScripts() map[string]string {
	out := map[string]string{}
	ents, _ := scriptFS.ReadDir("scripts")
	for _, e := range ents {
		if b, err := scriptFS.ReadFile("scripts/" + e.Name()); err == nil {
			out["packs/v3block/scripts/"+e.Name()] = string(b)
		}
	}
	return out
}

// opNode finds the node a step names; a test replaces it with a fake.
var opNode = func(actx *tr.ActionContext, name string) (runner, error) {
	n, err := actions.GetNode(actx, name)
	if err != nil {
		return nil, err
	}
	return n, nil
}

// volumeSubject is one volume's record as a declared action's subject.
type volumeSubject struct {
	actx  *tr.ActionContext
	v     *opVolume
	alive *bool // the holder liveness check, read once
}

func (s *volumeSubject) Field(ctx context.Context, node declared.Runner, f string) (string, error) {
	v := s.v
	switch f {
	case "name":
		return v.Name, nil
	case "nqn":
		return v.NQN, nil
	case "layout_id":
		return v.LayoutID, nil
	case "layout8":
		// The first 8 characters of the layout id: the volume's directory
		// is <name>-<layout8> (core/frontend/chunkstore/layout/volume.go:55-61).
		return v.LayoutID[:min(8, len(v.LayoutID))], nil
	case "status_addr":
		if v.Cur < 0 || v.Cur >= len(v.Hosts) {
			return "", fmt.Errorf("volume %q: no current host %d", v.Name, v.Cur)
		}
		return v.Hosts[v.Cur].Status, nil
	case "server", "data_addr", "ctrl_addr", "nvme_addr", "netns", "master":
		if v.Cur < 0 || v.Cur >= len(v.Hosts) {
			return "", fmt.Errorf("volume %q: no current host %d", v.Name, v.Cur)
		}
		h := v.Hosts[v.Cur]
		// netns: the current host's network namespace, empty in the root one;
		// master: the master address its holder dials when it is not
		// config.master (T8's host 0: the relay), else empty
		return map[string]string{"server": h.Server, "data_addr": h.Data, "ctrl_addr": h.Ctrl, "nvme_addr": h.NVMe, "netns": h.Netns, "master": h.Master}[f], nil
	case "next_cur", "next_server", "next_data_addr", "next_ctrl_addr":
		// The planned move's target: the volume's other host.
		to := 1 - v.Cur
		if to < 0 || to >= len(v.Hosts) {
			return "", fmt.Errorf("volume %q: no move target from host %d", v.Name, v.Cur)
		}
		h := v.Hosts[to]
		return map[string]string{"next_cur": strconv.Itoa(to), "next_server": h.Server, "next_data_addr": h.Data, "next_ctrl_addr": h.Ctrl}[f], nil
	case "host":
		// host0 / host1 in a run with the T8 topology, else empty (hostLabel)
		return hostLabel(s.actx, v), nil
	case "epoch":
		return strconv.FormatUint(v.Epoch, 10), nil
	case "build", "exit_file":
		return v.Extra[f], nil
	case "pid":
		return v.PID, nil
	case "pid_start":
		return v.PIDStart, nil
	case "holder_alive":
		if s.alive == nil {
			a := alive(ctx, node, v.PID, v.PIDStart)
			s.alive = &a
		}
		return strconv.FormatBool(*s.alive), nil
	case "written":
		// Every lba a write was attempted on, in numeric order.
		var out []uint64
		for k := range v.Written {
			n, _ := strconv.ParseUint(k, 10, 64)
			out = append(out, n)
		}
		sort.Slice(out, func(a, b int) bool { return out[a] < out[b] })
		parts := make([]string, len(out))
		for i, n := range out {
			parts[i] = strconv.FormatUint(n, 10)
		}
		return strings.Join(parts, " "), nil
	}
	return "", fmt.Errorf("volume field %q", f)
}

func (s *volumeSubject) Set(f, val string) error {
	switch f {
	case "layout_id":
		s.v.LayoutID = val
	case "written":
		// A write attempted on lba val (set before its invoke).
		if s.v.Written == nil {
			s.v.Written = map[string]bool{}
		}
		s.v.Written[val] = true
	case "cur":
		// The host an attach names (0 the first, 1 the move target); empty
		// keeps the current one.
		if val == "" {
			return nil
		}
		i, err := strconv.Atoi(val)
		if err != nil || i < 0 || i >= len(s.v.Hosts) {
			return fmt.Errorf("host %q", val)
		}
		s.v.Cur = i
	case "pid":
		s.v.PID = val
	case "pid_start":
		s.v.PIDStart = val
	case "launch_argv", "exit_file", "build":
		// The running holder's command line and exit-status file (the unit
		// relaunches from them), and the build it runs (product.sha of the
		// build directory its executable's hash matched).
		if s.v.Extra == nil {
			s.v.Extra = map[string]string{}
		}
		s.v.Extra[f] = val
	case "epoch":
		n, err := strconv.ParseUint(val, 10, 64)
		if err != nil {
			return fmt.Errorf("epoch %q", val)
		}
		s.v.Epoch = n
	case "intent":
		// The answer of a holder-lifecycle operation (faults.go): unsettled
		// is stamped with its completion, from which the recovery deadline
		// counts.
		if val != intentHeld && val != intentNotHeld && val != intentUnsettled {
			return fmt.Errorf("intent %q", val)
		}
		setIntent(s.v, val)
		if val == intentUnsettled {
			s.v.Extra["unsettled_at"] = strconv.FormatInt(nowFn().UnixNano(), 10)
		}
	default:
		return fmt.Errorf("volume field %q is not settable", f)
	}
	return nil
}

// processSubject is one process the runner may fault (faults.go
// resolveProc) as a declared action's process param: the blockmaster from
// the ledger, or a volume's holder (whose other fields are the volume's).
type processSubject struct {
	actx *tr.ActionContext
	p    *faultProc
	vol  *volumeSubject // nil for the blockmaster
}

func (s *processSubject) Field(ctx context.Context, node declared.Runner, f string) (string, error) {
	switch f {
	case "pid":
		return s.p.PID, nil
	case "pid_start":
		return s.p.Start, nil
	case "killed_pid":
		return s.p.KilledPID, nil
	case "killed_argv":
		if len(s.p.Argv) == 0 {
			return "", nil
		}
		b, _ := json.Marshal(s.p.Argv)
		return string(b), nil
	case "volume":
		if s.vol == nil {
			return "", nil
		}
		return s.vol.v.Name, nil
	}
	if s.vol == nil {
		return "", fmt.Errorf("process %s has no field %q", s.p.Name, f)
	}
	return s.vol.Field(ctx, node, f)
}

func (s *processSubject) Set(f, val string) error {
	switch f {
	case "pid", "pid_start":
		if f == "pid" {
			s.p.PID = val
		} else {
			s.p.Start = val
		}
		if s.vol != nil {
			return s.vol.Set(f, val)
		}
		return nil
	case "killed_pid":
		s.p.KilledPID = val
		if val != "" && s.vol != nil {
			// A kill reaching the volume: the recovery deadline counts from it.
			if s.vol.v.Extra == nil {
				s.vol.v.Extra = map[string]string{}
			}
			s.vol.v.Extra["killed_at"] = strconv.FormatInt(nowFn().UnixNano(), 10)
		}
		return nil
	case "build":
		s.p.Build = val
		if s.vol != nil {
			return s.vol.Set(f, val)
		}
		return nil
	case "killed_argv":
		s.p.Argv = nil
		if val != "" {
			if err := json.Unmarshal([]byte(val), &s.p.Argv); err != nil {
				return err
			}
		}
		return nil
	}
	if s.vol == nil {
		return fmt.Errorf("process %s: field %q is not settable", s.p.Name, f)
	}
	return s.vol.Set(f, val)
}

func (s *processSubject) Save() { s.p.save(s.actx) }

func (s *volumeSubject) Save() { saveVolume(s.actx, s.v) }

// blockActions is the executor of product/actions.json. A description that
// does not load stops the pack, as a bad outcome table does.
var blockActions = func() *declared.Executor {
	f, err := declared.ParseWith(actionsJSON, declaredScripts())
	if err != nil {
		panic(err)
	}
	return &declared.Executor{
		File: f,
		Node: func(actx *tr.ActionContext, name string) (declared.Runner, error) { return opNode(actx, name) },
		Subject: func(actx *tr.ActionContext, name string) (declared.Subject, error) {
			v, err := loadVolume(actx, name)
			if err != nil {
				return nil, err
			}
			return &volumeSubject{actx: actx, v: v}, nil
		},
		Lookup:      outcomes.lookupFunc(),
		BeforeStart: daemonStoreFormat,
		OpDeadline: func(d time.Duration) time.Duration {
			if exceptionDeadlineOverride > 0 {
				return exceptionDeadlineOverride
			}
			return d
		},
	}
}()

func init() {
	blockActions.DeviceReconnectWindow = faultDeviceReconnectWindow
	// The placement rows (product/checks.json placement): how the driver
	// places a rerun's unknown, the same rows C6 reads.
	p, err := declared.ParsePlacements(checksJSON)
	if err != nil {
		panic(err)
	}
	blockActions.Placements = p
	// The run values: the guest connect the run selected (its label and its
	// kernel options), from the description's guest section (set here: the
	// guest configuration is read from the executor's description).
	blockActions.Values = func(actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		c, err := selectConnect(opParam(act, actx, guest.Connect.SelectVar))
		if err != nil {
			return nil, err
		}
		return map[string]string{"guest_connect": c.Label, "guest_connect_options": c.Options,
			"guest_connect_name": c.Name, "guest_connect_evidence": strconv.FormatBool(c.Evidence)}, nil
	}
	// The computed configuration: the chunk path's filer listing.
	blockActions.Compute = func(cfg map[string]string) (map[string]string, map[string]string) {
		l, why := chunkListing(cfg["filer"], cfg["chunk_path"])
		if why != "" {
			return nil, map[string]string{"chunk_listing": why}
		}
		return map[string]string{"chunk_listing": l}, nil
	}
	// A process param: the runner's record of the process (faults.go). A
	// name it does not know is a refusal the history records.
	blockActions.ProcessKilled = func(ctx context.Context, subject declared.Subject) {
		if s, ok := subject.(*processSubject); ok {
			s.p.markMasterKill(ctx)
		}
	}
	blockActions.Process = func(ctx context.Context, actx *tr.ActionContext, act tr.Action, node declared.Runner, name string) (declared.Subject, string) {
		p, why := resolveProc(ctx, actx, node, opEnv{work: opParam(act, actx, "work")}, name)
		if why != "" {
			return nil, why
		}
		s := &processSubject{actx: actx, p: p}
		if p.vol != nil {
			s.vol = &volumeSubject{actx: actx, v: p.vol}
		}
		return s, ""
	}

}

func reconnectBoundWrite(action string, params map[string]string) bool {
	return action == "v3_op_write" && params[declared.ExpectRowParam] == "fault.inop_write"
}

// The forced in-operation write or snapshot (fault.inop_write) runs while
// its target holder is killed: the guest's kernel controller loses its
// target and fails the I/O only when it gives up. That is derived from the
// connect the kernel SHOWED at the volume's attach (the readback's effective
// values, never the declared profile alone):
//
//	removal  = D + N x (reconnect_delay + A) + R, N = ceil(ctrl_loss_tmo / reconnect_delay)
//	failfast = D + fast_io_fail_tmo + (reconnect_delay + A) + R, when fast_io_fail_tmo is on
//
// and the window is the smaller. D, A and R are the killed-target kind's
// overheads (faultKilledTarget*). A connect without a finite positive
// ctrl_loss_tmo and reconnect_delay, or a volume without a readback, is not
// derived: the step is refused, never given a guessed bound. Ordinary
// device I/O and short coverage probes keep their own bounds. Multipath is
// out of scope (the head requeues I/O across paths).
func faultDeviceReconnectWindow(actx *tr.ActionContext, act tr.Action) (time.Duration, map[string]any, error) {
	if !reconnectBoundWrite(act.Action, act.Params) {
		return 0, nil, nil
	}
	volume := opParam(act, actx, "volume")
	eff, ok := effectiveConnect(actx.History, volume)
	if !ok {
		return 0, nil, fmt.Errorf("fault.inop_write: volume %q has no guest connect readback in this run: its reconnect window is not derived", volume)
	}
	return killedTargetWindow(eff)
}

// effectiveConnect is the readback's effective values (a test's seam).
var effectiveConnect = declared.EffectiveConnect

// The killed-target kind's overheads, from soak 4d's killed write 136972
// (V:/share timeline: kill 28 ms after the invoke, error recovery at once,
// 90 failed reconnects at 2 s, the controller removed 186.9 s after the
// invoke):
//   - D, detection: a killed target refuses the connection at once (~0).
//   - A, one reconnect attempt past reconnect_delay: 186.9 s / 90 - 2 s
//     = 77 ms at most (the kernel trace: 21-77 ms per attempt).
//   - R, the runner seeing the failed I/O and its leaf ending: unmeasured
//     for the I/O-error exit (4d's runner killed the leaf first); the kill
//     path's drain (the leaf emptied 5.77 s after cgroup.kill) stands in,
//     until a step's reconnect_window record measures it.
//
// The form gives N = 90 for 180/2 (the kernel's fabrics.c computes
// max_reconnects = DIV_ROUND_UP(ctrl_loss_tmo, reconnect_delay)); the 4d
// kernel log's own count of failed attempts is to be confirmed against it.
// The failfast branch's one-attempt slack is unmeasured (no fast_faults
// record of a kill to a failed I/O yet).
const faultKilledTargetDetect = 1 * time.Second

const faultKilledTargetAttempt = 100 * time.Millisecond

const faultKilledTargetSeen = 6 * time.Second

func killedTargetWindow(eff map[string]int) (time.Duration, map[string]any, error) {
	const maxSeconds = 1<<31 - 1
	tmo, okT := eff["ctrl_loss_tmo"]
	delay, okD := eff["reconnect_delay"]
	if !okT || tmo <= 0 || tmo > maxSeconds {
		return 0, nil, fmt.Errorf("fault.inop_write: the kernel shows no finite positive ctrl_loss_tmo (%v): the reconnect window is not derived", eff)
	}
	if !okD || delay <= 0 || delay > maxSeconds {
		return 0, nil, fmt.Errorf("fault.inop_write: the kernel shows no finite positive reconnect_delay (%v): the reconnect window is not derived", eff)
	}
	sec := func(n int) time.Duration { return time.Duration(n) * time.Second }
	n := (tmo + delay - 1) / delay
	window := faultKilledTargetDetect + time.Duration(n)*(sec(delay)+faultKilledTargetAttempt) + faultKilledTargetSeen
	terms := map[string]any{"kind": "killed_target", "branch": "removal", "ctrl_loss_tmo_s": tmo, "reconnect_delay_s": delay, "n": n,
		"d_ns": faultKilledTargetDetect.Nanoseconds(), "a_ns": faultKilledTargetAttempt.Nanoseconds(), "r_ns": faultKilledTargetSeen.Nanoseconds()}
	if ff, on := eff["fast_io_fail_tmo"]; on && ff >= 0 && ff <= maxSeconds {
		terms["fast_io_fail_tmo_s"] = ff
		if f := faultKilledTargetDetect + sec(ff) + sec(delay) + faultKilledTargetAttempt + faultKilledTargetSeen; f < window {
			window, terms["branch"] = f, "failfast"
		}
	}
	return window, terms, nil
}

// boundedNode bounds every command of a Go handler: a command runs at most
// until its context ends (bound when the context has none), and the runner
// stops waiting then (declared.Call). No command of an exception can hold
// the run.
type boundedNode struct {
	inner runner
	bound time.Duration
}

func (b boundedNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	return b.call(ctx, b.inner.Run, cmd)
}

func (b boundedNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return b.call(ctx, b.inner.RunRoot, cmd)
}

func (b boundedNode) call(ctx context.Context, run func(context.Context, string) (string, string, int, error), cmd string) (string, string, int, error) {
	if _, has := ctx.Deadline(); !has {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, b.bound)
		defer cancel()
	}
	return declared.Call(ctx, run, cmd)
}

// runnerDeadline is the runner deadline of the Go handler name
// (actions.json exceptions). A handler the description gives no deadline
// does not run. (The frozen copies of replaced handlers take their declared
// action's longest variant deadline.)
func runnerDeadline(name string, params map[string]string) (time.Duration, error) {
	if d, ok := blockActions.File.ExceptionDeadline(name, params); ok {
		if exceptionDeadlineOverride > 0 {
			return exceptionDeadlineOverride, nil
		}
		return d, nil
	}
	for _, a := range blockActions.File.Actions {
		if a.Action == name {
			if d, ok := a.RunnerDeadline(params); ok {
				if exceptionDeadlineOverride > 0 {
					return exceptionDeadlineOverride, nil
				}
				return d, nil
			}
			var d time.Duration
			for _, v := range a.Variants {
				d = max(d, v.Deadline(params))
			}
			for _, st := range a.Steps {
				// a stable read's bracketed steps may run up to its attempts (StepRuns)
				d += st.Deadline(params) * time.Duration(a.StepRuns(st.Name))
			}
			return d, nil
		}
	}
	return 0, fmt.Errorf("%s: product/actions.json declares no runner deadline for it", name)
}

// guestConfig is the description's guest configuration: runner settings for
// the kernel NVMe/TCP host the runner connects, not product facts.
type guestConfig struct {
	About   string `json:"about"`
	Connect struct {
		About     string   `json:"about"`
		Options   []string `json:"options"`
		SelectVar string   `json:"select_var"`
		Default   struct {
			Name       string          `json:"name"`
			Evidence   bool            `json:"evidence"`
			Deployment string          `json:"deployment"`
			Options    json.RawMessage `json:"options"`
			Cite       string          `json:"cite"`
			Why        string          `json:"why"`
		} `json:"default"`
		Variants []struct {
			Name     string          `json:"name"`
			Options  json.RawMessage `json:"options"`
			Evidence bool            `json:"evidence"`
			Source   string          `json:"source"`
			Why      string          `json:"why"`
		} `json:"variants"`
	} `json:"connect"`
	// variants are the declared variants' options, read and checked at load;
	// defaultSet the default's.
	variants   map[string]map[string]int
	defaultSet map[string]int
}

// guestConnect is the connect a run uses: the extra fabrics options
// (",key=value..." in the declared order; "" for a plain connect), the
// declared values, whether its results are release evidence, and the label
// the history records.
type guestConnect struct {
	Name, Options, Label string
	Declared             map[string]int
	Evidence             bool
}

var guest = func() guestConfig {
	var g guestConfig
	if err := strictJSON(blockActions.File.Guest, &g); err != nil {
		panic("v3block: product/actions.json guest: " + err.Error())
	}
	if g.Connect.SelectVar == "" || g.Connect.Default.Name == "" || !g.Connect.Default.Evidence {
		panic("v3block: product/actions.json guest: connect.select_var and an evidence default connect are required")
	}
	def, err := variantOptions(g.Connect.Options, g.Connect.Default.Options)
	if err != nil || len(g.Connect.Default.Options) == 0 {
		panic(fmt.Sprintf("v3block: guest connect default: options %v", err))
	}
	g.defaultSet = def
	g.variants = map[string]map[string]int{}
	for _, v := range g.Connect.Variants {
		opts, err := variantOptions(g.Connect.Options, v.Options)
		switch {
		case err != nil:
			panic("v3block: guest connect variant " + v.Name + ": " + err.Error())
		case v.Name == "" || v.Name == g.Connect.Default.Name || g.variants[v.Name] != nil:
			panic("v3block: guest connect variant " + v.Name + ": a variant needs its own name")
		case v.Evidence || v.Source == "":
			panic("v3block: guest connect variant " + v.Name + ": a variant is never evidence and names its source")
		}
		g.variants[v.Name] = opts
	}
	return g
}()

// exceptionDeadlineOverride replaces every operation-level runner deadline:
// a Go handler's and a declared step kind's (tests).
var exceptionDeadlineOverride time.Duration

// selectConnect resolves the run's connect by name: "" or the default's
// name is the documented connect (release evidence); a declared variant's
// name gives its options, labelled as a variant. Any other name is refused.
func selectConnect(name string) (guestConnect, error) {
	c := guest.Connect
	set, evidence := guest.defaultSet, true
	if name == "" {
		name = c.Default.Name
	}
	if name != c.Default.Name {
		var ok bool
		if set, ok = guest.variants[name]; !ok {
			return guestConnect{}, fmt.Errorf("%s %q is not a declared guest connect", c.SelectVar, name)
		}
		evidence = false
	}
	var opts, parts []string
	for _, o := range c.Options {
		if n, ok := set[o]; ok {
			opts = append(opts, fmt.Sprintf(",%s=%d", o, n))
			parts = append(parts, fmt.Sprintf("%s=%d", o, n))
		}
	}
	values := strings.Join(parts, ",")
	if values == "" {
		values = "plain"
	}
	label := "guest connect variant: " + values
	if evidence {
		label = c.Default.Name + " connect (" + c.Default.Deployment + ", evidence): " + values
	}
	return guestConnect{Name: name, Options: strings.Join(opts, ""), Label: label, Declared: set, Evidence: evidence}, nil
}

// variantOptions reads a variant's options object into the kernel's option
// names: a name may be written with - or _; a name not among options, a
// value that is not an integer, or a name given twice (in either spelling)
// is refused.
func variantOptions(options []string, raw json.RawMessage) (map[string]int, error) {
	known := map[string]bool{}
	for _, o := range options {
		known[o] = true
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("options is not an object")
	}
	set := map[string]int{}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		k := strings.ReplaceAll(t.(string), "-", "_")
		var v any
		if err := d.Decode(&v); err != nil {
			return nil, err
		}
		num, isNum := v.(json.Number)
		n, err := strconv.Atoi(string(num))
		switch {
		case !known[k]:
			return nil, fmt.Errorf("unknown connect option %q (known: %s)", t, strings.Join(options, ", "))
		case !isNum || err != nil:
			return nil, fmt.Errorf("connect option %q: %v is not an integer", t, v)
		}
		if _, dup := set[k]; dup {
			return nil, fmt.Errorf("connect option %q given twice", k)
		}
		set[k] = n
	}
	return set, nil
}

func strictJSON(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// chunkListing is the chunk path in the filer's HTTP listing: the filer's
// HTTP port is its gRPC port minus 10000 (SeaweedFS's convention), and the
// chunk path loses its trailing slashes. A filer with no port above 10000
// has no listing.
func chunkListing(filer, chunkPath string) (string, string) {
	host, port, ok := strings.Cut(filer, ":")
	p, err := strconv.Atoi(port)
	if !ok || err != nil || p <= 10000 {
		return "", "filer has no SeaweedFS gRPC port"
	}
	return fmt.Sprintf("http://%s:%d%s", host, p-10000, strings.TrimRight(chunkPath, "/")), ""
}

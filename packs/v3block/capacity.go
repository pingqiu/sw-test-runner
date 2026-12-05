package v3block

// The soak's capacity budgets. Every bounded resource a long run consumes
// is declared in its scenario with a budget: its projected rate times the
// run's duration (plus a fixed part), times 1.5. Two typed reads keep the
// run inside them:
//
//   - v3_capacity_preflight, before the generator starts, reads the real
//     capacities and refuses the run (an error, so nothing after it runs)
//     when any is below its budget, or cannot be read, naming the
//     resource, its budget and the capacity it read. One observe record
//     capacity_preflight lists every resource: budget, capacity, unit, ok
//     and why, and refused;
//   - the resource sampler's store sample (sample_resources.go, kind store)
//     each sweep, from which v3_gen_run stops "store capacity"
//     (gen.go: storeCapacity) once the store is out of writable volumes or
//     its filesystem below the run's floor, and "store capacity unknown"
//     after store_unread_stop samples in a row not read.
//
// The capacities, each read on the run's host by a command whose answer is
// parsed here (a failed or unparsed read is "not read", never a number):
//
//   - disk: the free bytes of each filesystem the run writes (df -P -B1 of
//     the store's directory, the work directory and, given results_dir,
//     the results': the history and the collected logs), against the
//     budgets of everything on it together, a filesystem known by its
//     st_dev (stat -c %d: df's first column is no identity, and bind
//     mounts of one filesystem share their st_dev);
//   - store bytes: the weed master's free volume slots (/dir/status
//     Topology.Free) times the volume size limit the scenario gave it;
//   - weed volumes: the master's free volume slots (Topology.Free);
//   - holder fds: the open-file limit the runner's processes inherit (the
//     shell's ulimit -Sn), which every holder it launches gets;
//   - weed fds: the weed volume server's own soft limit (/proc/<pid>/limits,
//     the pid from the run's ownership ledger, name weed-volume);
//   - names: the spares the run plan declared.
//
// Params: weed_master (host:port), weed_size_limit_mb, store_dir, work (the
// work directory; its ownership ledger is work/owned), results_dir
// (optional), spares, and the budgets budget_store_gib, budget_local_gib,
// budget_results_gib (with results_dir), budget_weed_volumes,
// budget_fds_holder, budget_fds_weed, budget_names.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// capReadSeconds bounds each capacity read.
const capReadSeconds = 10

// dfFree reads path's filesystem and its free bytes (df -P -B1).
func dfFree(ctx context.Context, node runner, path string) (string, int64, string) {
	out, stderr, code, err := node.Run(ctx, "df -P -B1 "+shellQuote(path))
	if err != nil || code != 0 {
		return "", 0, fmt.Sprintf("df %s: exit %d %v %s", path, code, err, firstLine(stderr))
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(lines) < 2 || len(f) < 6 {
		return "", 0, fmt.Sprintf("df %s: unparsed answer %q", path, firstLine(out))
	}
	free, perr := strconv.ParseInt(f[3], 10, 64)
	if perr != nil || free < 0 {
		return "", 0, fmt.Sprintf("df %s: free bytes %q", path, f[3])
	}
	return f[0], free, ""
}

// storeStatus is the weed master's view of its store (/dir/status).
type storeStatus struct {
	Max, Free, Writable int
}

// readStore reads the weed master's /dir/status: its volume slots (Max),
// the free ones (Free) and the writable volumes of every layout.
func readStore(ctx context.Context, node runner, master string) (storeStatus, string) {
	out, stderr, code, err := node.Run(ctx, fmt.Sprintf("curl -s -m %d http://%s/dir/status", capReadSeconds, master))
	if err != nil || code != 0 {
		return storeStatus{}, fmt.Sprintf("the weed master's /dir/status at %s: exit %d %v %s", master, code, err, firstLine(stderr))
	}
	var doc struct {
		Topology *struct {
			Max, Free *int
			Layouts   []struct {
				Writables []int `json:"writables"`
			}
		}
	}
	if json.Unmarshal([]byte(out), &doc) != nil || doc.Topology == nil || doc.Topology.Max == nil || doc.Topology.Free == nil {
		return storeStatus{}, fmt.Sprintf("the weed master's /dir/status at %s: no Topology Max and Free in %q", master, firstLine(out))
	}
	st := storeStatus{Max: *doc.Topology.Max, Free: *doc.Topology.Free}
	for _, l := range doc.Topology.Layouts {
		st.Writable += len(l.Writables)
	}
	return st, ""
}

// stDev reads path's filesystem's device id (stat -c %d: st_dev), the
// filesystem's identity: df's first column is not one (every tmpfs reads
// tmpfs), and bind mounts of one filesystem share their st_dev.
func stDev(ctx context.Context, node runner, path string) (string, string) {
	out, stderr, code, err := node.Run(ctx, "stat -c %d "+shellQuote(path))
	if err != nil || code != 0 {
		return "", fmt.Sprintf("stat %s: exit %d %v %s", path, code, err, firstLine(stderr))
	}
	d := strings.TrimSpace(out)
	if _, perr := strconv.ParseUint(d, 10, 64); perr != nil {
		return "", fmt.Sprintf("stat %s: device %q", path, d)
	}
	return d, ""
}

// shellFDLimit is the soft open-file limit of the runner's processes.
func shellFDLimit(ctx context.Context, node runner) (int64, string) {
	out, stderr, code, err := node.Run(ctx, "ulimit -Sn")
	if err != nil || code != 0 {
		return 0, fmt.Sprintf("ulimit -Sn: exit %d %v %s", code, err, firstLine(stderr))
	}
	return parseLimit(strings.TrimSpace(out))
}

func parseLimit(v string) (int64, string) {
	if v == "unlimited" {
		return math.MaxInt64, ""
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Sprintf("limit %q", v)
	}
	return n, ""
}

// ledgerPID is the pid the run's ownership ledger last recorded for name.
func ledgerPID(ctx context.Context, node runner, ledger, name string) (string, string) {
	out, stderr, code, err := node.Run(ctx, "cat "+shellQuote(ledger))
	if err != nil || code != 0 {
		return "", fmt.Sprintf("the ownership ledger %s: exit %d %v %s", ledger, code, err, firstLine(stderr))
	}
	pid := ""
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 3 && f[2] == name {
			pid = f[0]
		}
	}
	if _, err := strconv.Atoi(pid); err != nil {
		return "", fmt.Sprintf("the ownership ledger %s names no %s", ledger, name)
	}
	return pid, ""
}

// procFDLimit is the soft open-file limit of process pid (/proc/pid/limits).
func procFDLimit(ctx context.Context, node runner, pid string) (int64, string) {
	out, stderr, code, err := node.Run(ctx, "cat /proc/"+pid+"/limits")
	if err != nil || code != 0 {
		return 0, fmt.Sprintf("/proc/%s/limits: exit %d %v %s", pid, code, err, firstLine(stderr))
	}
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "Max open files"); ok {
			if f := strings.Fields(rest); len(f) >= 1 {
				return parseLimit(f[0])
			}
		}
	}
	return 0, fmt.Sprintf("/proc/%s/limits: no Max open files", pid)
}

// capCheck is one resource of the preflight: its budget and the capacity
// read (why: not read), in unit.
type capCheck struct {
	resource, unit   string
	budget, capacity float64
	why              string // the capacity not read, and why
	detail           string // how the capacity was read
}

func (c capCheck) ok() bool { return c.why == "" && c.capacity >= c.budget }

func (c capCheck) record() map[string]any {
	r := map[string]any{"resource": c.resource, "unit": c.unit, "budget": c.budget, "ok": c.ok()}
	if c.why != "" {
		r["capacity"], r["why"] = nil, c.why
	} else {
		r["capacity"] = c.capacity
	}
	if c.detail != "" {
		r["detail"] = c.detail
	}
	return r
}

func (c capCheck) refusal() string {
	if c.why != "" {
		return fmt.Sprintf("%s: budget %s %s, capacity not read (%s)", c.resource, num(c.budget), c.unit, c.why)
	}
	return fmt.Sprintf("%s: budget %s %s (the projection x 1.5) above the capacity %s %s (%s)", c.resource, num(c.budget), c.unit, num(c.capacity), c.unit, c.detail)
}

func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func v3CapacityPreflight(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, err := opNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("v3_capacity_preflight: %w", err)
	}
	get := func(k string) string { return strings.TrimSpace(opParam(act, actx, k)) }
	budget := func(k string) (float64, error) {
		v, err := strconv.ParseFloat(get(k), 64)
		if err != nil || v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
			return 0, fmt.Errorf("v3_capacity_preflight: %s %q is not a budget", k, get(k))
		}
		return v, nil
	}
	b := map[string]float64{}
	for _, k := range []string{"budget_store_gib", "budget_local_gib", "budget_weed_volumes", "budget_fds_holder", "budget_fds_weed", "budget_names", "weed_size_limit_mb"} {
		if b[k], err = budget(k); err != nil {
			return nil, err
		}
	}
	if get("results_dir") != "" {
		if b["budget_results_gib"], err = budget("budget_results_gib"); err != nil {
			return nil, err
		}
	}
	master, storeDir, work := get("weed_master"), get("store_dir"), get("work")
	if master == "" || storeDir == "" || work == "" {
		return nil, fmt.Errorf("v3_capacity_preflight: weed_master, store_dir and work are required")
	}
	rctx, cancel := context.WithTimeout(ctx, 6*capReadSeconds*time.Second)
	defer cancel()
	var checks []capCheck
	// The disks: each filesystem the run writes (the store's directory,
	// the work directory, the results'), its free bytes against the budgets
	// of everything on it together.
	type part struct {
		what, path string
		budget     float64
	}
	parts := []part{{"the store", storeDir, b["budget_store_gib"]}, {"the work directory", work, b["budget_local_gib"]}}
	if rd := get("results_dir"); rd != "" {
		parts = append(parts, part{"the results", rd, b["budget_results_gib"]})
	}
	type disk struct {
		budget float64
		free   int64
		name   string
		on     []string
	}
	disks, order := map[string]*disk{}, []string{}
	for _, p := range parts {
		fs, free, why := dfFree(rctx, node, p.path)
		dev := ""
		if why == "" {
			dev, why = stDev(rctx, node, p.path)
		}
		if why != "" {
			checks = append(checks, capCheck{resource: "disk (" + p.what + ")", unit: "GiB", budget: p.budget, why: why})
			continue
		}
		d := disks[dev]
		if d == nil {
			d = &disk{free: free, name: fs + ", st_dev " + dev}
			disks[dev] = d
			order = append(order, dev)
		}
		d.budget += p.budget
		d.on = append(d.on, fmt.Sprintf("%s %s GiB", p.what, num(p.budget)))
	}
	for _, dev := range order {
		d := disks[dev]
		checks = append(checks, capCheck{resource: "disk (" + d.name + ")", unit: "GiB", budget: d.budget, capacity: float64(d.free) / (1 << 30),
			detail: "free on " + d.name + ", holding " + strings.Join(d.on, ", ")})
	}
	// The weed store: its volume slots and their size, and the free ones.
	st, why := readStore(rctx, node, master)
	if why != "" {
		checks = append(checks, capCheck{resource: "store bytes", unit: "GiB", budget: b["budget_store_gib"], why: why},
			capCheck{resource: "weed volumes", unit: "volumes", budget: b["budget_weed_volumes"], why: why})
	} else {
		checks = append(checks,
			capCheck{resource: "store bytes", unit: "GiB", budget: b["budget_store_gib"], capacity: float64(st.Free) * b["weed_size_limit_mb"] / 1024,
				detail: fmt.Sprintf("%d free volume slots x %s MB", st.Free, num(b["weed_size_limit_mb"]))},
			capCheck{resource: "weed volumes", unit: "volumes", budget: b["budget_weed_volumes"], capacity: float64(st.Free),
				detail: fmt.Sprintf("%d of %d volume slots free", st.Free, st.Max)})
	}
	// The FDs: the runner's processes' limit, and the weed volume server's.
	hl, why := shellFDLimit(rctx, node)
	checks = append(checks, capCheck{resource: "holder fds", unit: "fds", budget: b["budget_fds_holder"], capacity: float64(hl), why: why, detail: "the runner's soft open-file limit"})
	wl := 0.0
	pid, why := ledgerPID(rctx, node, strings.TrimSuffix(work, "/")+"/owned", "weed-volume")
	if why == "" {
		var l int64
		l, why = procFDLimit(rctx, node, pid)
		wl = float64(l)
	}
	checks = append(checks, capCheck{resource: "weed fds", unit: "fds", budget: b["budget_fds_weed"], capacity: wl, why: why, detail: "the weed volume server's soft open-file limit (pid " + pid + ")"})
	// The names: the spares the run plan declared.
	checks = append(checks, capCheck{resource: "names", unit: "spares", budget: b["budget_names"], capacity: float64(len(strings.Fields(get("spares")))),
		detail: "the run plan's spare_volumes"})

	var recs []any
	var refusals []string
	for _, c := range checks {
		recs = append(recs, c.record())
		if !c.ok() {
			refusals = append(refusals, c.refusal())
		}
	}
	if actx.History != nil {
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "capacity_preflight",
			Result: map[string]any{"resources": recs, "refused": len(refusals) > 0}}); err != nil {
			return nil, fmt.Errorf("v3_capacity_preflight: %w", err)
		}
	}
	for _, c := range checks {
		actx.Log("  v3_capacity_preflight: %s", c.refusalOrOK())
	}
	if len(refusals) > 0 {
		return nil, fmt.Errorf("v3_capacity_preflight: refused: %s", strings.Join(refusals, "; "))
	}
	return map[string]string{"value": "ok"}, nil
}

func (c capCheck) refusalOrOK() string {
	if c.ok() {
		return fmt.Sprintf("%s: budget %s %s, capacity %s %s (%s): ok", c.resource, num(c.budget), c.unit, num(c.capacity), c.unit, c.detail)
	}
	return c.refusal()
}

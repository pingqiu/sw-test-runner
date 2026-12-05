package v3block

// The soak's capacity budgets: every bounded resource the run consumes is
// declared with its projection (rate x duration) times 1.5; a typed
// preflight reads the real capacities before the generator starts and
// refuses the run when any is below its budget; the sampler records the
// store's capacity each sweep; and the generator stops, "store capacity",
// when a capacity sample shows the store out of writable volumes or below
// its floor.

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// capNode answers the capacity reads: df -P -B1 of a path (its filesystem
// and free bytes), the weed master's /dir/status, the shell's open-file
// limit, a process's /proc limits, the ownership ledger, du of the store.
type capNode struct {
	mu        sync.Mutex
	cmds      []string
	free      map[string][2]string // path -> {filesystem, free bytes}
	dev       map[string]string    // path -> st_dev (stat -c %d); none: its df filesystem's name
	dirStatus string               // the master's /dir/status ("": unreachable)
	ulimit    string
	limits    string // /proc/<pid>/limits of the weed volume server
	ledger    string
	used      string
}

func (n *capNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	n.mu.Lock()
	n.cmds = append(n.cmds, cmd)
	n.mu.Unlock()
	switch {
	case strings.HasPrefix(cmd, "stat -c %d "):
		for p, v := range n.free {
			if strings.HasSuffix(cmd, " "+shellQuote(p)) {
				if d, ok := n.dev[p]; ok {
					return d + "\n", "", 0, nil
				}
				return strconv.Itoa(len(v[0])*1000+int(v[0][len(v[0])-1])) + "\n", "", 0, nil
			}
		}
		return "", "stat: cannot statx", 1, nil
	case strings.HasPrefix(cmd, "df -P -B1 "):
		for p, v := range n.free {
			if strings.HasSuffix(cmd, " "+shellQuote(p)) {
				return fmt.Sprintf("Filesystem 1-blocks Used Available Capacity Mounted on\n%s 300000000000 1 %s 1%% /\n", v[0], v[1]), "", 0, nil
			}
		}
		return "", "df: no such file", 1, nil
	case strings.Contains(cmd, "/dir/status"):
		if n.dirStatus == "" {
			return "", "curl: (7) Failed to connect", 7, nil
		}
		return n.dirStatus, "", 0, nil
	case strings.Contains(cmd, "ulimit -Sn"):
		return n.ulimit + "\n", "", 0, nil
	case strings.HasPrefix(cmd, "cat /proc/") && strings.HasSuffix(cmd, "/limits"):
		return n.limits, "", 0, nil
	case strings.HasPrefix(cmd, "cat ") && strings.HasSuffix(cmd, "owned"):
		return n.ledger, "", 0, nil
	case strings.HasPrefix(cmd, "du -sb "):
		return n.used + "\t/w/weed/v\n", "", 0, nil
	}
	return "", "unexpected command: " + cmd, 2, nil
}

func (n *capNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

const gib = 1 << 30

func dirStatus(max, free int, writables ...int) string {
	w := []string{}
	for _, x := range writables {
		w = append(w, strconv.Itoa(x))
	}
	return fmt.Sprintf(`{"Topology":{"Max":%d,"Free":%d,"DataCenters":[],"Layouts":[{"replication":"000","ttl":"","writables":[%s],"collection":""}]},"Version":"30GB 3.80"}`,
		max, free, strings.Join(w, ","))
}

// capHost is a host with room for the budgets of capAct: the work
// directory and the store on a data disk with 478 GiB free, the results on
// / with 223 GiB free, a master with 300 volume slots, 299 free, an
// open-file limit of 65536 for the runner and the weed volume server.
func capHost() *capNode {
	return &capNode{
		free: map[string][2]string{"/w/weed/v": {"/dev/sdb1", strconv.FormatInt(478*gib, 10)}, "/w": {"/dev/sdb1", strconv.FormatInt(478*gib, 10)},
			"/r": {"/dev/root", strconv.FormatInt(223*gib, 10)}},
		dirStatus: dirStatus(300, 299, 1),
		ulimit:    "65536",
		limits:    "Limit                     Soft Limit           Hard Limit           Units     \nMax open files            65536                65536                files     \n",
		ledger:    "100 5 weed-master\n200 6 weed-volume\n300 7 weed-filer\n",
		used:      "1048576",
	}
}

// capAct is a preflight with the soak's budget shape: the store 266.4 GiB
// in 1024 MB volumes (267 of them), the work directory 31.5 GiB, the FDs
// of a holder 192 and of the weed volume server 1284, 117 names.
func capAct() tr.Action {
	return tr.Action{Action: "v3_capacity_preflight", Node: "host", Params: map[string]string{
		"weed_master": "127.0.0.1:21000", "weed_size_limit_mb": "1024", "store_dir": "/w/weed/v", "work": "/w",
		"results_dir": "/r", "budget_results_gib": "18",
		"budget_store_gib": "266.4", "budget_weed_volumes": "267", "budget_local_gib": "27.9",
		"budget_fds_holder": "192", "budget_fds_weed": "1284", "budget_names": "117", "spares": strings.Join(spareNames(117), " ")}}
}

func runPreflight(t *testing.T, node *capNode, act tr.Action) ([]tr.HistoryRecord, error) {
	t.Helper()
	r := tr.NewRegistry()
	RegisterPack(r)
	h, err := r.Get("v3_capacity_preflight")
	if err != nil {
		t.Fatalf("no typed capacity preflight: %v", err)
	}
	defer func(n func(*tr.ActionContext, string) (runner, error)) { opNode = n }(opNode)
	opNode = func(*tr.ActionContext, string) (runner, error) { return node, nil }
	actx, p := genRunCtx(t)
	_, err = h.Execute(context.Background(), actx, act)
	_ = actx.History.Close()
	return records(t, p), err
}

// The refusal control: each capacity below its budget refuses the run
// before the generator starts, naming the resource, its budget (the
// projection with its 1.5 margin) and the capacity read; a capacity that
// cannot be read refuses it too; a host with room passes, and the
// preflight records every resource with its budget and capacity.
func TestCapacityPreflightRefusesACapacityBelowItsBudget(t *testing.T) {
	recs, err := runPreflight(t, capHost(), capAct())
	if err != nil {
		t.Fatalf("a host with room: %v", err)
	}
	bind := capHost()
	bind.free["/w"] = [2]string{"/dev/sdb1-bind", strconv.FormatInt(478*gib, 10)}
	bind.dev = map[string]string{"/w/weed/v": "2065", "/w": "2065", "/r": "2049"}
	if _, err := runPreflight(t, bind, capAct()); err != nil {
		t.Fatalf("a bind mount of the store's filesystem (one st_dev): %v", err)
	}
	var rec tr.HistoryRecord
	for _, r := range recs {
		if r.Verb == "capacity_preflight" {
			rec = r
		}
	}
	rs, _ := rec.Result["resources"].([]any)
	if len(rs) < 6 {
		t.Fatalf("the preflight record lists %d resources: %v", len(rs), rec.Result)
	}
	for _, c := range []struct {
		name, resource string
		edit           func(n *capNode, a tr.Action)
	}{
		{"the work directory's disk", "disk", func(n *capNode, _ tr.Action) {
			n.free["/w/weed/v"], n.free["/w"] = [2]string{"/dev/sdb1", strconv.FormatInt(223*gib, 10)}, [2]string{"/dev/sdb1", strconv.FormatInt(223*gib, 10)}
		}},
		{"the results' disk", "disk", func(n *capNode, _ tr.Action) { n.free["/r"] = [2]string{"/dev/root", strconv.FormatInt(10*gib, 10)} }},
		// Review round 1 (required): df's first column names tmpfs and
		// overlay mounts alike; two filesystems of one name are two (st_dev),
		// and the smaller, read second, refuses on its own.
		{"two filesystems of one name", "disk", func(n *capNode, _ tr.Action) {
			n.free["/w/weed/v"] = [2]string{"tmpfs", strconv.FormatInt(478*gib, 10)}
			n.free["/w"] = [2]string{"tmpfs", strconv.FormatInt(10*gib, 10)}
			n.dev = map[string]string{"/w/weed/v": "41", "/w": "42"}
		}},
		// Review round 1 (note 1): the store's room is its free slots x
		// the size limit, not every slot.
		{"store bytes from the free slots", "store bytes", func(n *capNode, _ tr.Action) { n.dirStatus = dirStatus(300, 200, 1) }},
		{"one disk for all", "disk", func(n *capNode, _ tr.Action) {
			for p := range n.free {
				n.free[p] = [2]string{"/dev/root", strconv.FormatInt(300*gib, 10)}
			}
		}},
		{"store bytes", "store bytes", func(n *capNode, _ tr.Action) { n.dirStatus = dirStatus(64, 63, 1) }},
		{"weed volumes", "weed volumes", func(n *capNode, _ tr.Action) { n.dirStatus = dirStatus(300, 200, 1) }},
		{"holder fds", "holder fds", func(n *capNode, _ tr.Action) { n.ulimit = "128" }},
		{"weed fds", "weed fds", func(n *capNode, _ tr.Action) {
			n.limits = "Max open files            1024                 1048576              files     \n"
		}},
		{"names", "names", func(_ *capNode, a tr.Action) { a.Params["spares"] = strings.Join(spareNames(100), " ") }},
		{"master unreachable", "weed volumes", func(n *capNode, _ tr.Action) { n.dirStatus = "" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, a := capHost(), capAct()
			c.edit(n, a)
			recs, err := runPreflight(t, n, a)
			if err == nil {
				t.Fatalf("accepted")
			}
			if !strings.Contains(err.Error(), c.resource) || !strings.Contains(err.Error(), "budget") || !strings.Contains(err.Error(), "capacity") {
				t.Fatalf("the refusal does not name the resource, its budget and its capacity: %v", err)
			}
			refused := false
			for _, r := range recs {
				refused = refused || (r.Verb == "capacity_preflight" && r.Result["refused"] == true)
			}
			if !refused {
				t.Fatalf("no capacity_preflight record saying refused")
			}
		})
	}
}

// The sampler records the store's capacity each sweep (kind store): the
// weed master's volume slots (Max, Free) and writable volumes, the store's
// bytes used and its filesystem's free bytes.
func TestSampleResourcesRecordsTheStoreCapacity(t *testing.T) {
	node := sampleHost()
	node.storeStatus = dirStatus(300, 250, 3, 4)
	node.storeUsed = "53687091200"
	node.storeFree = strconv.FormatInt(150*gib, 10)
	_, recs, err := sampleRun(t, node, map[string]string{"volumes": "v01 v02", "weed_master": "127.0.0.1:21000", "store_dir": "/w/weed/v"}, nil,
		func(h *tr.History, tick int) { endBoth(h) })
	if err != nil {
		t.Fatal(err)
	}
	st := samples(recs, "store")
	if len(st) != 1 {
		t.Fatalf("store samples %v", st)
	}
	want := map[string]any{"max_volumes": float64(300), "free_volumes": float64(250), "writable_volumes": float64(2), "used_bytes": float64(53687091200),
		"disk_free_bytes": float64(150 * gib), "state": "active"}
	for k, v := range want {
		if st[0][k] != v {
			t.Errorf("store sample %s = %v, want %v", k, st[0][k], v)
		}
	}
}

// v3_gen_run stops, "store capacity", once a capacity sample shows the
// store out of writable volumes (no writable volume and no free slot), or
// its filesystem below the floor: no new operation after it, the run ends
// ok, the coverage naming the sample's numbers. Not "unhealthy".
func TestGenRunStopsAtTheStoreCapacity(t *testing.T) {
	for _, c := range []struct {
		name   string
		sample map[string]any
	}{
		{"out of writable volumes", map[string]any{"kind": "store", "state": "active", "max_volumes": 64, "free_volumes": 0, "writable_volumes": 0,
			"used_bytes": 17179869184, "disk_free_bytes": 200 * gib}},
		{"disk below its floor", map[string]any{"kind": "store", "state": "active", "max_volumes": 300, "free_volumes": 100, "writable_volumes": 3,
			"used_bytes": 17179869184, "disk_free_bytes": 5 * gib}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeProduct{}
			f.install(t)
			actx, p := genRunCtx(t)
			act := genAct("400")
			act.Params["store_floor_disk_gib"] = "10"
			calls := 0
			inner := genHandlers["v3_op_write"]
			genHandlers["v3_op_write"] = func(ctx context.Context, a *tr.ActionContext, x tr.Action) (map[string]string, error) {
				calls++
				if calls == 20 {
					_ = a.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "c1", Verb: "resource_sample", Result: c.sample})
				}
				return inner(ctx, a, x)
			}
			if _, err := v3GenRun(context.Background(), actx, act); err != nil {
				t.Fatal(err)
			}
			_ = actx.History.Close()
			cov := lastCoverage(t, records(t, p)).Result
			if cov["ended"] != "store capacity" {
				t.Fatalf("ended %v after %v drawn, want store capacity", cov["ended"], cov["drawn"])
			}
			if !strings.Contains(fmt.Sprint(cov["notes"]), "store capacity") {
				t.Fatalf("the coverage names no store capacity sample: %v", cov["notes"])
			}
		})
	}
}

// storeSampleRun runs v3_gen_run with the store floor 10 GiB and
// store_unread_stop 3, a store sample written before each of the write
// operations named in at (by their count from 1), and answers its
// coverage.
func storeSampleRun(t *testing.T, at map[int]map[string]any) map[string]any {
	t.Helper()
	f := &fakeProduct{}
	f.install(t)
	actx, p := genRunCtx(t)
	act := genAct("400")
	act.Params["store_floor_disk_gib"] = "10"
	act.Params["store_unread_stop"] = "3"
	calls := 0
	inner := genHandlers["v3_op_write"]
	genHandlers["v3_op_write"] = func(ctx context.Context, a *tr.ActionContext, x tr.Action) (map[string]string, error) {
		calls++
		if smp, ok := at[calls]; ok {
			_ = a.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "c1", Verb: "resource_sample", Result: smp})
		}
		return inner(ctx, a, x)
	}
	if _, err := v3GenRun(context.Background(), actx, act); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	return lastCoverage(t, records(t, p)).Result
}

// unreadStore is a store sample whose master read failed: its volume
// counts null; disk free as given (nil: not read either).
func unreadStore(disk any) map[string]any {
	why := "the weed master's /dir/status: exit 7"
	r := map[string]any{"kind": "store", "state": "unread", "max_volumes": nil, "free_volumes": nil, "writable_volumes": nil, "used_bytes": 1,
		"disk_free_bytes": disk, "absent": map[string]any{"max_volumes": why, "free_volumes": why, "writable_volumes": why}}
	if disk == nil {
		r["absent"].(map[string]any)["disk_free_bytes"] = "df: exit 1"
	}
	return r
}

func activeStore() map[string]any {
	return map[string]any{"kind": "store", "state": "active", "max_volumes": 300, "free_volumes": 200, "writable_volumes": 3,
		"used_bytes": 1, "disk_free_bytes": 200 * gib}
}

// Review round 1 (note 2): a store the sampler can no longer read is not a
// store with room. store_unread_stop consecutive unread store samples end
// the run "store capacity unknown" (an active sample between resets the
// count); and the disk floor is judged from the sample's disk free (df of
// the store's directory) even when the weed master was not read.
func TestGenRunStopsWhenTheStoreCannotBeRead(t *testing.T) {
	t.Run("three unread in a row", func(t *testing.T) {
		cov := storeSampleRun(t, map[int]map[string]any{20: unreadStore(nil), 25: unreadStore(nil), 30: unreadStore(nil)})
		if cov["ended"] != "store capacity unknown" || !strings.Contains(fmt.Sprint(cov["notes"]), "store capacity unknown") {
			t.Fatalf("ended %v, notes %v; want store capacity unknown", cov["ended"], cov["notes"])
		}
	})
	t.Run("an active sample between", func(t *testing.T) {
		cov := storeSampleRun(t, map[int]map[string]any{20: unreadStore(nil), 25: unreadStore(nil), 27: activeStore(), 30: unreadStore(nil)})
		if cov["ended"] != "ops" {
			t.Fatalf("ended %v; want ops (two unread, an active, one unread)", cov["ended"])
		}
	})
	t.Run("the disk floor without the master", func(t *testing.T) {
		cov := storeSampleRun(t, map[int]map[string]any{20: unreadStore(5 * gib)})
		if cov["ended"] != "store capacity" || !strings.Contains(fmt.Sprint(cov["notes"]), "below the floor") {
			t.Fatalf("ended %v, notes %v; want store capacity, below the floor", cov["ended"], cov["notes"])
		}
	})
}

// soakBudget is one declared budget of soak-24h.yaml: the resource, its
// projected rate an hour and fixed part (each from its env, the yaml
// stating the source), the budget, and the capacity the scenario's own
// settings give it (0: read at the run only, by the preflight).
type soakBudget struct {
	resource       string
	rate, fixed    float64
	budget, config float64
}

// Every bounded resource the soak consumes is declared, each budget at
// least its projection (rate x the generator's planned duration, plus its
// fixed part) times 1.5, each capacity the scenario sets itself (the weed
// store's volume slots and size, the spares) at least its budget, and the
// preflight, the sampler and the generator wired to them.
func TestSoak24hDeclaresItsCapacityBudgets(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	num := func(k string) float64 {
		v, err := strconv.ParseFloat(s.Env[k], 64)
		if err != nil {
			t.Errorf("env %s = %q: not a number", k, s.Env[k])
		}
		return v
	}
	hours := num("gen_seconds") / 3600
	maxVols, limitMB := num("weed_max_volumes"), num("weed_size_limit_mb")
	spares := num("gen_spares")
	// The rates tied to the run's speed (names, store bytes) are per
	// operation at the speed soak 2 measured (ops_per_hour).
	opsPerHour := num("ops_per_hour")
	storeGiBPerHour := num("store_mib_per_op") * opsPerHour / 1024
	for _, b := range []soakBudget{
		{"names", num("rate_names_per_hour"), 0, num("budget_names"), spares},
		{"store bytes (GiB)", storeGiBPerHour, 0, num("budget_store_gib"), maxVols * limitMB / 1024},
		{"weed volumes", storeGiBPerHour * 1024 / limitMB, 0, num("budget_weed_volumes"), maxVols},
		{"work directory (GiB)", num("rate_local_gib_per_hour"), num("fixed_local_gib"), num("budget_local_gib"), 0},
		{"results (GiB)", num("rate_results_gib_per_hour"), 0, num("budget_results_gib"), 0},
		{"holder fds", 0, num("peak_fds_holder"), num("budget_fds_holder"), 0},
		{"weed fds", 0, num("peak_fds_weed"), num("budget_fds_weed"), 0},
	} {
		need := 1.5 * (b.rate*hours + b.fixed)
		t.Logf("%s: rate %g an hour x %g h + %g = %g, x1.5 = %g; budget %g; scenario capacity %g", b.resource, b.rate, hours, b.fixed, b.rate*hours+b.fixed, need, b.budget, b.config)
		if b.budget < need-1e-6 {
			t.Errorf("%s: budget %g below 1.5 x its projection (%g)", b.resource, b.budget, need)
		}
		if b.config != 0 && b.config < b.budget {
			t.Errorf("%s: the scenario's capacity %g below its budget %g", b.resource, b.config, b.budget)
		}
	}
	// The names' rate is the dry run's: five seeds of the soak's generator
	// lose at most rate x 24 h names by the operations the measured speed
	// makes of 24 h.
	c := soakGenRunConfig(t)
	worst := 0
	for seed := uint64(1); seed <= 5; seed++ {
		g, err := NewGenerator(GenConfig{Seed: seed, Ops: c.Ops, Pool: c.Pool, Blocks: 16, Negative: c.Negative, Weights: c.Weights, Spares: spareNames(int(spares))})
		if err != nil {
			t.Fatal(err)
		}
		for {
			o, ok := g.Next()
			if !ok || o.No > int(opsPerHour*hours) {
				break
			}
			g.Learn(o, answer(o))
			if o.Action == "v3_op_observe" {
				g.m.Observed(leaseRec(o.Volume, "expired"))
			}
		}
		worst = max(worst, len(g.m.gone))
	}
	t.Logf("names lost by %g operations (24 h at the measured speed): at most %d", opsPerHour*hours, worst)
	if float64(worst) > num("rate_names_per_hour")*hours+1e-6 {
		t.Errorf("rate_names_per_hour %g: the dry run loses %d names in %g h", num("rate_names_per_hour"), worst, hours)
	}
	if want := math.Ceil(num("budget_store_gib") * 1024 / limitMB); num("budget_weed_volumes") < want {
		t.Errorf("budget_weed_volumes %g below the store budget's volumes (%g)", num("budget_weed_volumes"), want)
	}
	by := map[string]tr.Action{}
	var store tr.Action
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			by[a.Action] = a
			if a.Action == "exec" && strings.Contains(a.Params["cmd"], "weed-volume") {
				store = a
			}
		}
	}
	pf, ok := by["v3_capacity_preflight"]
	if !ok {
		t.Fatal("no v3_capacity_preflight step")
	}
	for _, k := range []string{"budget_store_gib", "budget_weed_volumes", "budget_local_gib", "budget_results_gib", "budget_fds_holder", "budget_fds_weed", "budget_names"} {
		if pf.Params[k] != "{{ "+k+" }}" {
			t.Errorf("v3_capacity_preflight %s = %q", k, pf.Params[k])
		}
	}
	if !strings.Contains(store.Params["cmd"], "-max=$WMAX") || !strings.Contains(store.Params["cmd"], "-volumeSizeLimitMB=$WLIMIT") ||
		store.Params["env.WMAX"] != "{{ weed_max_volumes }}" || store.Params["env.WLIMIT"] != "{{ weed_size_limit_mb }}" {
		t.Errorf("the weed store is not sized from weed_max_volumes and weed_size_limit_mb: %v", store.Params)
	}
	if pf.Params["results_dir"] != "{{ bundle_dir }}" || pf.Params["work"] != "{{ work }}" {
		t.Errorf("the preflight does not read the work directory's and the results' filesystems: %v", pf.Params)
	}
	if smp := by["v3_sample_resources"]; smp.Params["weed_master"] == "" || smp.Params["store_dir"] == "" {
		t.Errorf("the sampler records no store capacity: %v", smp.Params)
	}
	if gen := by["v3_gen_run"]; gen.Params["store_floor_disk_gib"] != "{{ store_floor_disk_gib }}" || gen.Params["store_unread_stop"] != "{{ store_unread_stop }}" {
		t.Errorf("v3_gen_run has no store floor: %v", gen.Params["store_floor_disk_gib"])
	}
	// The preflight runs before the generator's phase.
	order := []string{}
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action == "v3_capacity_preflight" || a.Action == "v3_gen_run" {
				order = append(order, a.Action)
			}
		}
	}
	if len(order) != 2 || order[0] != "v3_capacity_preflight" {
		t.Errorf("the preflight does not run before the generator: %v", order)
	}
}

package v3block

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

const fixtureScenario = "../../scenarios/v3block/fixture-snapshots.yaml"

// The flags of the product's v1.0.1 release (tag commit 107f86ef), read at
// the tag from their definitions: blockvolume's (cmd/blockvolume/main.go
// flag registrations, the hidden volume-lock-dir-test-only at :169 and
// :276, chunk-filer and chunk-path from core/frontend/chunkstore/
// swfs_flags.go:10-11), blockmaster's (cmd/blockmaster/main.go, the same
// chunkstore flags at :143), and the sw-block subcommands this scenario
// runs (cmd/sw-block/chunk.go chunkCut and chunkSnapshot, chunk_b.go
// newBCommand :119-125 and bindVolume for show, workspace_show.go:21-22).
var (
	v101Blockvolume = strings.Fields(`allow-external-iscsi-bind allow-external-nvme-bind allow-external-status-bind
		chunk-capture-interval chunk-control-endpoint chunk-detach-precopy chunk-hydration-queue-depth chunk-hydration-workers
		chunk-maintenance-gc chunk-maintenance-interval chunk-snapshot-schedule chunk-upload-concurrency chunk-filer chunk-path
		cpu-profile-dir ctrl-addr data-addr degraded-probe-cooldown-base degraded-probe-cooldown-cap degraded-probe-interval
		durable-blocks durable-blocksize durable-impl durable-root durable-wal-multiblock-records durable-wal-recovery-test-disable-flusher
		heartbeat-interval host-limit-cow-bytes host-limit-dir host-limit-fallback-volumes host-limit-fill-slots host-limit-idle-slots
		host-limit-max-hold host-limit-normal-slots host-limit-payload-bytes host-limit-upload-bytes-sec host-limit-urgent-slots
		iscsi-chap-secret iscsi-chap-username iscsi-dataout-timeout iscsi-iqn iscsi-listen iscsi-lun iscsi-portal-addr layout-id
		log-level master master-ca master-tls-cert master-tls-key memory-limit-mib nvme-listen nvme-max-h2c-data-length nvme-ns
		nvme-subsysnqn nvme-transport recover-timeout recovery-mode replica-id replication-ack runtime-rebuild-endpoint server-id
		status-addr status-recovery t0-print-ready t1-readiness ublk-device ublk-queue-depth ublk-queues version volume-id
		volume-lock-dir-test-only wal-retention-lsns workspace-lease`)
	v101Blockmaster = strings.Fields(`listen authority-store lifecycle-store cluster-spec expected-slots-per-volume workspace-rpc
		chunk-filer chunk-path`)
	v101SwBlock = map[string][]string{
		"ops chunk cut":      {"volume", "status-addr", "min-lsn", "timeout"},
		"ops chunk snapshot": {"volume", "status-addr", "name", "request-id", "consistency", "expires-at-ns", "expires", "class", "pin", "label", "timeout"},
		"ops chunk show":     {"volume", "chunk-filer", "chunk-path", "timeout", "master"},
		"ops workspace show": {"master", "volume"},
	}
)

// fixtureFields are the condition fields of the declared commands as this
// scenario sets them: its env (lock_dirs_test_only true, the holder's
// optional flags empty), no TLS, a volume with no netns and the run's master.
func fixtureFields(env map[string]string) map[string]string {
	return map[string]string{"config.tls_dir": "", "config.lock_dirs_test_only": env["lock_dirs_test_only"], "volume.master": "",
		"volume.netns": "", "holder_memory_limit_mib": env["holder_memory_limit_mib"], "holder_cpu_profile_dir": env["holder_cpu_profile_dir"]}
}

// flagsOf is every --flag word of a declared command, its conditional groups
// taken only where their condition holds under fields; an unknown field
// fails the test (a new condition must be decided here).
func flagsOf(t *testing.T, ws []any, fields map[string]string) []string {
	t.Helper()
	var out []string
	for _, w := range ws {
		switch w := w.(type) {
		case string:
			if strings.HasPrefix(w, "--") {
				out = append(out, strings.TrimPrefix(w, "--"))
			}
		case map[string]any:
			cond, ok := w["when"].(map[string]any)
			if !ok {
				continue // a script, json or raw word: no flag
			}
			f, _ := cond["field"].(string)
			v, known := fields[f]
			if !known {
				t.Fatalf("a condition on %q the audit does not decide", f)
			}
			hold := false
			if eq, ok := cond["equals"].(string); ok {
				hold = v == eq
			}
			if ne, ok := cond["not_equals"].(string); ok {
				hold = v != ne
			}
			if hold {
				words, _ := w["words"].([]any)
				out = append(out, flagsOf(t, words, fields)...)
			}
		}
	}
	return out
}

// The KEPT fixture through the engine with stand-in handlers: it loads and
// validates, makes seven snapshots after the first cut (each after a
// one-block write at its own lba and a cut, each followed by an
// observation), deletes nothing, profiles nothing, judges C0 only, runs the
// release's prebuilt binaries, and passes the holder, the master and
// sw-block only flags v1.0.1 defines. Red: a flag outside v1.0.1 (seeded
// below) is caught.
func TestFixtureSnapshotsUsesOnlyV101Flags(t *testing.T) {
	s, err := tr.ParseFile(fixtureScenario)
	if err != nil {
		t.Fatal(err)
	}
	reg := tr.NewRegistry()
	RegisterPack(reg)
	s.Env["product_src"], s.Env["runner_src"], s.Env["weed"], s.Env["prebuilt_bin"] = "/src", "/runner", "/bin/weed", "/pre"
	if p := tr.ValidateVars(s, reg); len(p) != 0 {
		t.Fatalf("validate: %v", p)
	}
	s.Env["pattern"] = "perchunk"
	s.Env["bundle_dir"], s.Env["artifacts_dir"], s.Env["run_id"] = "/bundle", "/bundle/artifacts", "run-1"
	var mu sync.Mutex
	type step struct {
		action string
		params map[string]string
	}
	var steps []step
	handler := func(_ context.Context, actx *tr.ActionContext, a tr.Action) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		p := map[string]string{}
		for k, v := range a.Params {
			p[k] = v
		}
		steps = append(steps, step{a.Action, p})
		return map[string]string{"value": "ok"}, nil
	}
	r := tr.NewRegistry()
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if !r.Has(a.Action) {
				r.RegisterFunc(a.Action, tr.TierCore, handler)
			}
		}
	}
	actx := &tr.ActionContext{Scenario: s, Vars: map[string]string{"work": "/w", "master_port": "1", "weed_filer_grpc_port": "2", "nqn_prefix": "nqn.x-", "holder_base_port": "3",
		"weed_master_port": "4", "weed_master_grpc_port": "5", "weed_volume_port": "6", "weed_volume_grpc_port": "7", "weed_filer_port": "8",
		"slots": "21 31", "listeners": "-/127.0.0.1/1", "netns_name": "fx-x"}, Log: func(string, ...interface{}) {}}
	if res := tr.NewEngine(r, nil).Run(context.Background(), s, actx); res.Status != tr.StatusPass {
		t.Fatalf("status %s error %q", res.Status, res.Error)
	}

	// The operations: create, attach, fill, first cut, then 7 x (write, cut, snapshot).
	var ops []string
	lbas := map[string]bool{}
	for i, st := range steps {
		if !strings.HasPrefix(st.action, "v3_op_") || st.action == "v3_op_spec" || st.action == "v3_op_observe" {
			continue
		}
		ops = append(ops, st.action+" "+st.params["name"])
		if st.action == "v3_op_write" {
			lbas[st.params["lbas"]] = true
		}
		if i+1 >= len(steps) || steps[i+1].action != "v3_op_observe" || steps[i+1].params["volume"] != "v1" {
			t.Errorf("%s (step %d) is not followed by an observation of v1", st.action, i)
		}
	}
	want := []string{"v3_op_create ", "v3_op_attach ", "v3_op_fill ", "v3_op_cut "}
	for k := 1; k <= 7; k++ {
		want = append(want, "v3_op_write ", "v3_op_cut ", fmt.Sprintf("v3_op_snapshot s%d", k))
	}
	if strings.Join(ops, "\n") != strings.Join(want, "\n") {
		t.Fatalf("operations:\n%s\nwant:\n%s", strings.Join(ops, "\n"), strings.Join(want, "\n"))
	}
	if len(lbas) != 7 {
		t.Errorf("the writes' lbas %v: want seven distinct", lbas)
	}
	var build, check string
	for _, st := range steps {
		if strings.Contains(st.action, "delete") || strings.Contains(st.action, "profile") || st.action == "v3_op_release" || st.action == "v3_op_stop" {
			t.Errorf("%s ran: the fixture deletes, stops and profiles nothing", st.action)
		}
		if st.action == "exec" && strings.Contains(st.params["cmd"], `bash "$BINS"`) {
			build = st.params["env.PRE"]
		}
		if st.action == "exec" && strings.Contains(st.params["cmd"], `"$CHECK"`) {
			check = st.params["cmd"]
		}
		if st.action == "exec" && (strings.Contains(st.params["cmd"], "rm ") || strings.Contains(st.params["cmd"], "rmdir")) {
			t.Errorf("a step removes files: %s", st.params["cmd"])
		}
	}
	if build != "/pre" || s.Env["checkers"] != "C0" || !strings.Contains(check, `--checkers "C0"`) {
		t.Errorf("prebuilt %q, checkers %q, judge %q", build, s.Env["checkers"], check)
	}

	// The flag audit against v1.0.1.
	var d map[string]any
	if err := json.Unmarshal(actionsJSON, &d); err != nil {
		t.Fatal(err)
	}
	acts := map[string]map[string]any{}
	for _, a := range d["actions"].([]any) {
		m := a.(map[string]any)
		acts[m["action"].(string)] = m
	}
	fields := fixtureFields(s.Env)
	audit := func(what string, got []string, allowed []string) {
		if missing := missingFlags(got, allowed); len(missing) != 0 {
			t.Errorf("%s passes flags v1.0.1 lacks: %v", what, missing)
		}
	}
	attach := acts["v3_op_attach"]["process"].(map[string]any)["argv"].([]any)
	holder := flagsOf(t, attach, fields)
	audit("the holder (v3_op_attach)", holder, v101Blockvolume)
	for _, f := range []string{"memory-limit-mib", "cpu-profile-dir", "allow-external-nvme-bind", "master-tls-cert"} {
		for _, g := range holder {
			if g == f {
				t.Errorf("the holder passes --%s with the fixture's settings", f)
			}
		}
	}
	// sw-block, by subcommand.
	sub := func(cmd []any) (string, []string) {
		var words []string
		for _, w := range cmd {
			if s, ok := w.(string); ok && !strings.HasPrefix(s, "--") && !strings.Contains(s, "{{") {
				words = append(words, s)
			}
		}
		return strings.Join(words, " "), flagsOf(t, cmd, fields)
	}
	for _, name := range []string{"v3_op_cut", "v3_op_snapshot"} {
		for _, v := range acts[name]["variants"].([]any) {
			c, flags := sub(v.(map[string]any)["command"].([]any))
			allowed, known := v101SwBlock[c]
			if !known {
				t.Errorf("%s runs sw-block %q, not audited", name, c)
			}
			audit(name+" (sw-block "+c+")", flags, allowed)
		}
	}
	for _, st := range acts["v3_op_observe"]["steps"].([]any) {
		m := st.(map[string]any)
		c, flags := sub(m["command"].([]any))
		if !strings.HasPrefix(c, "ops ") {
			continue // a runner script (python3), no product command
		}
		allowed, known := v101SwBlock[c]
		if !known {
			t.Errorf("v3_op_observe step %v runs sw-block %q, not audited", m["name"], c)
		}
		audit("v3_op_observe (sw-block "+c+")", flags, allowed)
	}
	// blockmaster, as the scenario starts it.
	flag := regexp.MustCompile(`(?:^|\s)--([a-z0-9-]+)`)
	for _, st := range steps {
		if st.action == "exec" && strings.Contains(st.params["cmd"], "/bin/blockmaster") {
			cmd := st.params["cmd"][strings.Index(st.params["cmd"], "/bin/blockmaster"):]
			var got []string
			for _, m := range flag.FindAllStringSubmatch(cmd, -1) {
				got = append(got, m[1])
			}
			audit("blockmaster", got, v101Blockmaster)
		}
	}
	// Red: a flag v1.0.1 lacks, seeded on the holder's command line, is caught.
	seeded := flagsOf(t, append(append([]any{}, attach...), "--heap-profile-route"), fields)
	if got := missingFlags(seeded, v101Blockvolume); len(got) != 1 || got[0] != "heap-profile-route" {
		t.Errorf("the seeded flag outside v1.0.1: missing %v", got)
	}
}

// missingFlags is the flags of got that allowed does not define, sorted.
func missingFlags(got, allowed []string) []string {
	ok := map[string]bool{}
	for _, f := range allowed {
		ok[f] = true
	}
	var missing []string
	for _, f := range got {
		if !ok[f] {
			missing = append(missing, f)
		}
	}
	sort.Strings(missing)
	return missing
}

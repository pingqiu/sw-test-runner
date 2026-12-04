package actions

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/infra"
)

// countingProbe answers every command with out at once, counting it and
// keeping the last command.
type countingProbe struct {
	out   string
	last  string
	count func()
}

func (f *countingProbe) Run(ctx context.Context, cmd string) (string, string, int, error) {
	f.count()
	f.last = cmd
	return f.out, "", 0, nil
}

// countingServer answers every request with body at once, counting it;
// seams closes it at the teardown, after the joins.
func countingServer(seams *testSeams, body string, count func()) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body))
	}))
	seams.restore(s.Close)
	return s
}

// withinDefaults are the stated defaults of the migrated wait handlers
// (their param docs): an omitted within is this; wait_role and wait_lsn
// have none (they wait under the step's context alone).
var withinDefaults = map[string]time.Duration{
	"wait_cluster_ready": 30 * time.Second, "wait_block_servers": 60 * time.Second, "wait_block_primary": 60 * time.Second,
	"wait_volume_healthy": 60 * time.Second, "kubectl_wait_condition": 2 * time.Minute, "kubectl_rollout_status": 5 * time.Minute,
	"measure_recovery": 120 * time.Second, "poll_shipper_state": 60 * time.Second, "measure_rebuild": 300 * time.Second,
	"wait_role": 0, "wait_lsn": 0,
}

// callWithin calls a migrated handler with the given within (omitted when
// raw is "-"), its probes answering success at once; it reports the
// handler's answer and how many probes ran.
func callWithin(t *testing.T, ctx context.Context, name, raw string) (map[string]string, error, int) {
	t.Helper()
	var mu sync.Mutex
	probes := 0
	count := func() {
		mu.Lock()
		probes++
		mu.Unlock()
	}
	quiet := func(string, ...interface{}) {}
	healthy := `{"name":"v1","volume_server":"new:1","replica_factor":1}`
	p := map[string]string{}
	if raw != "-" {
		p["within"] = raw
	}
	// This call's own teardown, run as it returns: release, join, then
	// restore (the probes answer at once and the handler joins them; the
	// order is the same as everywhere).
	seams := &testSeams{t: t}
	defer seams.teardown()
	f := &countingProbe{count: count}
	old := probeNode
	probeNode = func(*tr.ActionContext, string) (probeRunner, error) { return f, nil }
	seams.restore(func() { probeNode = old })
	api := func(body string) *tr.ActionContext {
		s := countingServer(seams, body, count)
		return &tr.ActionContext{Vars: map[string]string{"master_url": s.URL}, Log: quiet}
	}
	k8s := &tr.ActionContext{Vars: map[string]string{"__kubectl_n": "kubectl"}, Log: quiet}
	act := func(extra map[string]string) tr.Action {
		for k, v := range extra {
			p[k] = v
		}
		return tr.Action{Action: name, Params: p, Node: "n", Target: "t1"}
	}
	var out map[string]string
	var err error
	switch name {
	case "wait_cluster_ready":
		f.out = `{"IsLeader":true}`
		out, err = waitClusterReady(ctx, &tr.ActionContext{Vars: map[string]string{}, Log: quiet}, act(map[string]string{"master_url": "http://m"}))
	case "wait_block_servers":
		out, err = waitBlockServers(ctx, api(`[{"address":"a:1","block_capable":true}]`), act(map[string]string{"count": "1"}))
	case "wait_block_primary":
		out, err = waitBlockPrimary(ctx, api(healthy), act(map[string]string{"name": "v1", "not": "old:1"}))
	case "wait_volume_healthy":
		out, err = waitVolumeHealthy(ctx, api(healthy), act(map[string]string{"name": "v1", "poll_interval": "20ms"}))
	case "measure_recovery":
		out, err = measureRecovery(ctx, api(healthy), act(map[string]string{"name": "v1", "poll_interval": "20ms"}))
	case "measure_rebuild":
		out, err = measureRebuild(ctx, api(healthy), act(map[string]string{"name": "v1", "poll_interval": "20ms"}))
	case "kubectl_wait_condition":
		f.out = "True"
		out, err = kubectlWaitCondition(ctx, k8s, act(map[string]string{"resource": "pod/p", "condition": "Ready=True"}))
	case "kubectl_rollout_status":
		f.out = "rolled out"
		out, err = kubectlRolloutStatus(ctx, k8s, act(map[string]string{"resource": "deploy/d"}))
	case "poll_shipper_state":
		f.out = `[{"path":"/v/v1.blk","shippers":[{"state":"in_sync"}]}]`
		out, err = pollShipperState(ctx, &tr.ActionContext{Vars: map[string]string{}, Log: quiet},
			act(map[string]string{"host": "h", "port": "1", "expected_state": "in_sync", "poll_interval": "20ms"}))
	case "wait_role", "wait_lsn":
		a := &tr.ActionContext{Vars: map[string]string{}, Targets: map[string]tr.TargetRunner{"t1": &infra.HATarget{}}, Log: quiet}
		oldR, oldL := haWaitRole, haWaitLSN
		haWaitRole = func(*infra.HATarget, context.Context, string) error { count(); return nil }
		haWaitLSN = func(*infra.HATarget, context.Context, uint64) error { count(); return nil }
		seams.restore(func() { haWaitRole, haWaitLSN = oldR, oldL })
		if name == "wait_role" {
			out, err = waitRole(ctx, a, act(map[string]string{"role": "primary"}))
		} else {
			out, err = waitLSN(ctx, a, act(map[string]string{"min_lsn": "5"}))
		}
	default:
		t.Fatalf("no case for %s", name)
	}
	mu.Lock()
	defer mu.Unlock()
	return out, err, probes
}

// A malformed, zero or negative within is refused at the step, before any
// probe runs, naming within: never a silent default, never unbounded.
func TestWithinRefusedWhenNotAPositiveDuration(t *testing.T) {
	for name := range withinDefaults {
		for _, raw := range []string{"300mss", "0s", "-1s", "soon"} {
			t.Run(name+"/"+raw, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				began := time.Now()
				out, err, probes := callWithin(t, ctx, name, raw)
				if err == nil || !strings.Contains(err.Error(), "within") || !strings.Contains(err.Error(), "a positive duration") {
					t.Fatalf("within %q: answer %v, error %v: refused as not a positive duration, naming within", raw, out, err)
				}
				if probes != 0 || time.Since(began) > time.Second {
					t.Fatalf("within %q: %d probe(s) ran, %s: refused at the step, before any probe", raw, probes, time.Since(began))
				}
			})
		}
	}
}

// An omitted within is the handler's stated default (none for wait_role
// and wait_lsn), and a given one is used as given; either way a valid wait
// whose probe answers success succeeds, its probe run.
func TestWithinOmittedIsTheStatedDefault(t *testing.T) {
	old := withinSet
	newSeams(t).restore(func() { withinSet = old })
	for name, def := range withinDefaults {
		for _, raw := range []string{"-", "2500ms"} {
			want := def
			if raw != "-" {
				want = 2500 * time.Millisecond
			}
			got := time.Duration(-1)
			withinSet = func(action string, d time.Duration) {
				if action == name {
					got = d
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			_, err, probes := callWithin(t, ctx, name, raw)
			cancel()
			if got != want {
				t.Errorf("%s within %q: the handler's within %v (err %v), want %v", name, raw, got, err, want)
			}
			// A valid wait whose probe answers success at once succeeds,
			// its probe run, with the default window and an explicit one.
			if err != nil || probes < 1 {
				t.Errorf("%s within %q: error %v after %d probe(s): a valid wait succeeds by its probe", name, raw, err, probes)
			}
		}
	}
}

// kubectl_rollout_status forwards its within to kubectl's --timeout as
// given, the default 5m when omitted, and never 0s (refused above).
func TestRolloutStatusForwardsWithin(t *testing.T) {
	for raw, want := range map[string]string{"-": "--timeout=5m0s", "90s": "--timeout=1m30s"} {
		f := &countingProbe{out: "rolled out", count: func() {}}
		old := probeNode
		probeNode = func(*tr.ActionContext, string) (probeRunner, error) { return f, nil }
		p := map[string]string{"resource": "deploy/d"}
		if raw != "-" {
			p["within"] = raw
		}
		_, err := kubectlRolloutStatus(context.Background(), &tr.ActionContext{Vars: map[string]string{"__kubectl_n": "kubectl"}, Log: func(string, ...interface{}) {}},
			tr.Action{Action: "kubectl_rollout_status", Node: "n", Params: p})
		probeNode = old
		if err != nil || !strings.Contains(f.last, want) {
			t.Errorf("within %q: command %q (err %v): want %s", raw, f.last, err, want)
		}
	}
}

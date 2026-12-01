package v3block

// v3_op_heap_profile: a GET of the holder's lab heap profile route on its
// status listener. Red controls: the product's refusals (404 route absent,
// 403 loopback refusal) are refused, never ok; a 200 whose body is short or
// not a complete gzip stream is unknown, never ok; and an ok saves the
// profile and records its path and size.

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// heapNode answers the holder's identity reads (start, then after) and the
// fetch's one line "<curl exit> <http status> <gzip -t exit> <size>".
type heapNode struct {
	starts []string // successive answers of the identity read
	fetch  string
	calls  []string
	reads  int
}

func (n *heapNode) Run(_ context.Context, cmd string) (string, string, int, error) {
	n.calls = append(n.calls, cmd)
	switch {
	case strings.Contains(cmd, "/debug/pprof/heap"):
		return n.fetch, "", 0, nil
	case strings.Contains(cmd, "/proc/4242"):
		a := n.starts[min(n.reads, len(n.starts)-1)]
		n.reads++
		return a, "", 0, nil
	}
	return "", "no rule", 127, nil
}

func (n *heapNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, "ROOT "+cmd)
}

func heapRun(t *testing.T, node *heapNode, params map[string]string) (map[string]string, error, []tr.HistoryRecord) {
	t.Helper()
	return heapRunVols(t, node, params, nil)
}

// heapRunVols is heapRun with the volumes changed first (mut, when set).
func heapRunVols(t *testing.T, node *heapNode, params map[string]string, mut func([]*opVolume)) (map[string]string, error, []tr.HistoryRecord) {
	t.Helper()
	old := opNode
	opNode = func(*tr.ActionContext, string) (runner, error) { return node, nil }
	defer func() { opNode = old }()
	actx := &tr.ActionContext{Vars: eqBaseVars(), Log: func(string, ...interface{}) {}}
	vs := eqVolumes()
	vs[0].PID, vs[0].PIDStart = "4242", "100"
	if mut != nil {
		mut(vs)
	}
	for _, v := range vs {
		saveVolume(actx, v)
	}
	p := filepath.Join(t.TempDir(), "history.jsonl")
	hist, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx.History = hist
	ps := map[string]string{"volume": "v1"}
	for k, v := range params {
		ps[k] = v
	}
	ret, rerr := v3OpHeapProfile(context.Background(), actx, tr.Action{Action: "v3_op_heap_profile", Params: ps})
	if err := hist.Close(); err != nil {
		t.Fatal(err)
	}
	return ret, rerr, records(t, p)
}

func TestHeapProfileOK(t *testing.T) {
	node := &heapNode{starts: []string{"start 100\n"}, fetch: "0 200 0 52311\n"}
	ret, err, recs := heapRun(t, node, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs := completes(recs)
	if ret["value"] != tr.OutcomeOK || len(cs) != 1 {
		t.Fatalf("%v %v", ret, recs)
	}
	inv := invokes(recs)[0]
	if inv.Verb != "heap_profile" || inv.Op != "Env.HeapProfile" || inv.Volume != "v1" || inv.Args["status_addr"] != "127.0.0.1:20012" {
		t.Errorf("invoke %+v", inv)
	}
	res := cs[0].Result
	path, _ := res["path"].(string)
	if !strings.HasPrefix(path, "/w/log/heap-profile/heap-v1-4242-") || !strings.HasSuffix(path, ".pprof") ||
		res["size_bytes"] != float64(52311) || res["pid"] != "4242" || res["pid_start"] != "100" || res["http_status"] != float64(200) {
		t.Errorf("result %v", res)
	}
	var fetch string
	for _, c := range node.calls {
		if strings.Contains(c, "/debug/pprof/heap") {
			fetch = c
		}
	}
	// The holder's own status listener, gc=1 by default; the body kept under
	// a temporary name, renamed to the profile only when complete.
	for _, w := range []string{"http://127.0.0.1:20012/debug/pprof/heap?gc=1", "gzip -t", "mv -f", path} {
		if !strings.Contains(fetch, w) {
			t.Errorf("fetch lacks %q: %s", w, fetch)
		}
	}
	if strings.Contains(fetch, "rm ") {
		t.Errorf("fetch deletes: %s", fetch)
	}
	if node.reads != 2 {
		t.Errorf("identity read %d times, want before and after", node.reads)
	}
}

func TestHeapProfileOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, fetch, want, detail string
		starts                    []string
		params                    map[string]string
		fetched                   bool
	}{
		// Red: the product's refusals.
		{"404: no route (a release build, or a product before it)", "0 404 1 19\n", "refused", "404", []string{"start 100\n"}, nil, true},
		{"403: the loopback refusal", "0 403 1 35\n", "refused", "403", []string{"start 100\n"}, nil, true},
		// Red: a 200 whose body is not a complete profile.
		{"200, not gzip", "0 200 1 120\n", "unknown", "gzip", []string{"start 100\n"}, nil, true},
		{"200, empty body", "0 200 1 0\n", "unknown", "gzip", []string{"start 100\n"}, nil, true},
		{"200, short gzip", "0 200 1 4096\n", "unknown", "gzip", []string{"start 100\n"}, nil, true},
		{"timeout", "28 000 1 0\n", "unknown", "curl exit 28", []string{"start 100\n"}, nil, true},
		{"connection refused", "7 000 1 0\n", "unknown", "curl exit 7", []string{"start 100\n"}, nil, true},
		{"another status", "0 500 1 30\n", "unknown", "500", []string{"start 100\n"}, nil, true},
		{"an unreadable answer", "garbage\n", "unknown", "answer", []string{"start 100\n"}, nil, true},
		{"the holder is gone: nothing asked", "", "refused", "not running", []string{"absent\n"}, nil, false},
		{"another holder after the GET", "0 200 0 500\n", "unknown", "changed", []string{"start 100\n", "start 300\n"}, nil, true},
		{"gc off", "0 200 0 500\n", "ok", "", []string{"start 100\n"}, map[string]string{"gc": "false"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := &heapNode{starts: tc.starts, fetch: tc.fetch}
			ret, err, recs := heapRun(t, node, tc.params)
			if err != nil {
				t.Fatal(err)
			}
			cs := completes(recs)
			if ret["value"] != tc.want || len(cs) != 1 || cs[0].Outcome != tc.want {
				t.Fatalf("outcome %v, want %s: %v", ret, tc.want, recs)
			}
			d, _ := cs[0].Result["detail"].(string)
			if !strings.Contains(d, tc.detail) {
				t.Errorf("detail %q lacks %q", d, tc.detail)
			}
			if tc.want != tr.OutcomeOK && cs[0].Result["path"] != nil {
				t.Errorf("a %s answer records a profile path: %v", tc.want, cs[0].Result)
			}
			fetched := false
			for _, c := range node.calls {
				if strings.Contains(c, "/debug/pprof/heap") {
					fetched = true
					if gc := tc.params["gc"] == "false"; gc == strings.Contains(c, "?gc=1") {
						t.Errorf("gc %v: %s", !gc, c)
					}
				}
			}
			if fetched != tc.fetched {
				t.Errorf("fetched %v, want %v", fetched, tc.fetched)
			}
		})
	}
	// No identity recorded: refused, nothing asked.
	node := &heapNode{starts: []string{"start 100\n"}}
	old := opNode
	opNode = func(*tr.ActionContext, string) (runner, error) { return node, nil }
	defer func() { opNode = old }()
	actx := &tr.ActionContext{Vars: eqBaseVars(), Log: func(string, ...interface{}) {}}
	for _, v := range eqVolumes() {
		saveVolume(actx, v)
	}
	p := filepath.Join(t.TempDir(), "h.jsonl")
	hist, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx.History = hist
	ret, err := v3OpHeapProfile(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1"}})
	_ = hist.Close()
	if err != nil || ret["value"] != tr.OutcomeRefused || len(node.calls) != 0 {
		t.Errorf("no identity: %v %v, calls %v", ret, err, node.calls)
	}
	// A gc that is not true or false: the runner's error, nothing recorded.
	_, err, recs := heapRun(t, &heapNode{starts: []string{"start 100\n"}}, map[string]string{"gc": "maybe"})
	if err == nil || len(invokes(recs)) != 0 {
		t.Errorf("gc maybe: %v %v", err, recs)
	}
}

// The GET runs where the holder's status listener is: inside its host's
// network namespace when it has one (T8's host 0: the listener is on the
// namespace's loopback), as every holder-side read there does
// (declared.NetnsCommand); the identity reads stay in the root namespace
// (/proc is the machine's). Without a namespace the command is the plain
// one. Red control: a namespace name ip netns would not take is refused,
// nothing fetched, never run in the root namespace instead.
func TestHeapProfileNetns(t *testing.T) {
	fetchOf := func(n *heapNode) string {
		for _, c := range n.calls {
			if strings.Contains(c, "/debug/pprof/heap") {
				return c
			}
		}
		return ""
	}
	good := func() *heapNode { return &heapNode{starts: []string{"start 100\n"}, fetch: "0 200 0 500\n"} }

	plain := good()
	ret, err, recs := heapRun(t, plain, nil)
	if err != nil || ret["value"] != tr.OutcomeOK {
		t.Fatalf("root namespace: %v %v", ret, err)
	}
	if pf := fetchOf(plain); strings.Contains(pf, "ip netns") || !strings.HasPrefix(pf, "mkdir -p ") {
		t.Errorf("root namespace: the fetch is not the plain command: %s", pf)
	}
	if _, ok := invokes(recs)[0].Args["netns"]; ok {
		t.Errorf("root namespace: the invoke records a namespace: %v", invokes(recs)[0].Args)
	}

	in := good()
	ret, err, recs = heapRunVols(t, in, nil, func(vs []*opVolume) { vs[0].Hosts[0].Netns = "v0-ns0" })
	if err != nil || ret["value"] != tr.OutcomeOK {
		t.Fatalf("namespace: %v %v %v", ret, err, recs)
	}
	if f := fetchOf(in); !strings.HasPrefix(f, "ip netns exec v0-ns0 sh -c ") {
		t.Errorf("namespace: the fetch does not enter v0-ns0: %s", f)
	}
	for _, c := range in.calls {
		if strings.Contains(c, "/proc/4242") && strings.Contains(c, "ip netns") {
			t.Errorf("an identity read entered the namespace: %s", c)
		}
	}
	if a := invokes(recs)[0].Args; a["netns"] != "v0-ns0" {
		t.Errorf("invoke does not record the namespace: %v", a)
	}

	bad := good()
	ret, err, recs = heapRunVols(t, bad, nil, func(vs []*opVolume) { vs[0].Hosts[0].Netns = "bad ns;x" })
	if err != nil || ret["value"] != tr.OutcomeRefused || fetchOf(bad) != "" {
		t.Errorf("a malformed namespace: %v %v, fetch %q", ret, err, fetchOf(bad))
	}
	if cs := completes(recs); len(cs) != 1 || !strings.Contains(fmt.Sprint(cs[0].Result["detail"]), "namespace") {
		t.Errorf("a malformed namespace: %v", recs)
	}
}

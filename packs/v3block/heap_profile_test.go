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
	"regexp"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// heapNode answers the holder's identity reads (every /proc/4242 read, in
// turn: the root check before, the owner reads' before and after, the root
// check after), the status listener's owner listing (ss, in turn; none
// given: the holder, pid 4242, owns port 20012; "ERR": the listing fails),
// another pid's identity (procs; none given: start 50), the fetch's one
// line "<curl exit> <http status> <gzip -t exit> <size>", and the rename.
type heapNode struct {
	starts []string // successive answers of pid 4242's identity read
	ss     []string
	procs  map[string]string
	fetch  string
	calls  []string
	reads  int
	lists  int
	moved  int
}

// ssOwner is an ss line of the status port 20012 held by pids.
func ssOwner(pids ...string) string {
	var u []string
	for i, p := range pids {
		u = append(u, fmt.Sprintf(`("blockvolume",pid=%s,fd=%d)`, p, 9+i))
	}
	return "LISTEN 0 4096 127.0.0.1:20012 0.0.0.0:* users:(" + strings.Join(u, ",") + ")\n"
}

var heapProcRe = regexp.MustCompile(`/proc/([0-9]+)`)

func (n *heapNode) Run(_ context.Context, cmd string) (string, string, int, error) {
	n.calls = append(n.calls, cmd)
	switch {
	case strings.Contains(cmd, "/debug/pprof/heap"):
		return n.fetch, "", 0, nil
	case strings.Contains(cmd, "mv -f -- "):
		n.moved++
		return "", "", 0, nil
	case strings.Contains(cmd, "ss -Hltnp"):
		a := ssOwner("4242")
		if len(n.ss) > 0 {
			a = n.ss[min(n.lists, len(n.ss)-1)]
		}
		n.lists++
		if a == "ERR" {
			return "", "ss: cannot open netlink socket", 1, nil
		}
		return a, "", 0, nil
	case heapProcRe.MatchString(cmd):
		pid := heapProcRe.FindStringSubmatch(cmd)[1]
		if pid != "4242" {
			if a, ok := n.procs[pid]; ok {
				return a, "", 0, nil
			}
			return "start 50\n", "", 0, nil
		}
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
	// The holder's own status listener, straight (no proxy), gc=1 by
	// default; the body kept under a temporary name, renamed to the profile
	// only after the owner and the holder are checked again.
	for _, w := range []string{"http://127.0.0.1:20012/debug/pprof/heap?gc=1", "--noproxy '*'", "gzip -t", path + ".body"} {
		if !strings.Contains(fetch, w) {
			t.Errorf("fetch lacks %q: %s", w, fetch)
		}
	}
	if strings.Contains(fetch, "rm ") || strings.Contains(fetch, "mv ") {
		t.Errorf("fetch deletes or renames: %s", fetch)
	}
	if node.moved != 1 || !strings.HasSuffix(node.calls[len(node.calls)-1], " "+path) || !strings.HasPrefix(node.calls[len(node.calls)-1], "mv -f -- ") {
		t.Errorf("not renamed last into %s: %v", path, node.calls)
	}
	// The process checks (root) and the listener owner bracketing the GET.
	if node.reads != 4 || node.lists != 2 {
		t.Errorf("identity read %d times (want 4: two checks, two owner reads), owner listed %d times (want 2)", node.reads, node.lists)
	}
	if res["owner_before"] == nil || res["owner_after"] == nil || res[servingLookReasonField] != nil {
		t.Errorf("owners not recorded, or a reason on an ok: %v", res)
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
		{"another holder after the GET", "0 200 0 500\n", "unknown", "changed", []string{"start 100\n", "start 100\n", "start 100\n", "start 300\n"}, nil, true},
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
	// The process checks stay in the root namespace; the owner reads (the
	// listing and the owner's identity) are the namespace's.
	rootReads, nsReads, nsLists := 0, 0, 0
	for _, c := range in.calls {
		switch {
		case strings.Contains(c, "/proc/4242") && strings.Contains(c, "ip netns exec v0-ns0"):
			nsReads++
		case strings.Contains(c, "/proc/4242"):
			rootReads++
		case strings.Contains(c, "ss -Hltnp"):
			if !strings.Contains(c, "ip netns exec v0-ns0") {
				t.Errorf("an owner listing outside the namespace: %s", c)
			}
			nsLists++
		}
	}
	if rootReads != 2 || nsReads != 2 || nsLists != 2 {
		t.Errorf("identity reads root %d (want 2), namespace %d (want 2); owner listings %d (want 2)", rootReads, nsReads, nsLists)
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

// The answer is attributed to the holder only when the status listener's
// named owner (listenerOwner, in the holder's namespace) is the recorded
// holder both before and after the GET; the recorded holder stays alive in
// every case here, so only the owner checks can tell. Anything else is
// unknown with a typed look_reason, never ok and never a product refusal,
// and the body is never renamed into place. Red controls: a stable foreign
// listener (its 403, its 200 gzip), a handoff after the GET (a 404, a 200
// gzip), an unreadable or vanished owner, more than one owner. Green: the
// genuine owner on both sides.
func TestHeapProfileListenerOwner(t *testing.T) {
	holder, foreign := ssOwner("4242"), ssOwner("7777")
	alive := []string{"start 100\n"}
	for _, tc := range []struct {
		name, fetch string
		ss          []string
		want        string
		reason      string
		fetched     bool
	}{
		{"genuine owner on both sides", "0 200 0 500\n", []string{holder}, "ok", "", true},
		{"genuine owner, its 404", "0 404 1 19\n", []string{holder}, "refused", "", true},
		{"a stable foreign listener (its 200 gzip)", "0 200 0 500\n", []string{foreign}, "unknown", reasonOwnerForeign, false},
		{"a stable foreign listener (its 403)", "0 403 1 35\n", []string{foreign}, "unknown", reasonOwnerForeign, false},
		{"a handoff after the GET (a 404)", "0 404 1 19\n", []string{holder, foreign}, "unknown", reasonOwnerChanged, true},
		{"a handoff after the GET (a 200 gzip)", "0 200 0 500\n", []string{holder, foreign}, "unknown", reasonOwnerChanged, true},
		{"the owner unreadable before", "0 200 0 500\n", []string{"ERR"}, "unknown", reasonOwnerReadFailed, false},
		{"the owner unreadable after", "0 200 0 500\n", []string{holder, "ERR"}, "unknown", reasonOwnerReadFailed, true},
		{"nothing listens after", "0 403 1 35\n", []string{holder, ""}, "unknown", reasonOwnerNone, true},
		{"two owners", "0 200 0 500\n", []string{ssOwner("4242", "7777")}, "unknown", reasonOwnerMultiple, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := &heapNode{starts: alive, ss: tc.ss, fetch: tc.fetch}
			ret, err, recs := heapRun(t, node, nil)
			if err != nil {
				t.Fatal(err)
			}
			cs := completes(recs)
			if ret["value"] != tc.want || len(cs) != 1 {
				t.Fatalf("outcome %v, want %s: %v", ret, tc.want, recs)
			}
			res := cs[0].Result
			if got, _ := res[servingLookReasonField].(string); got != tc.reason {
				t.Errorf("look_reason %q, want %q: %v", got, tc.reason, res)
			}
			fetched := false
			for _, c := range node.calls {
				fetched = fetched || strings.Contains(c, "/debug/pprof/heap")
			}
			if fetched != tc.fetched {
				t.Errorf("fetched %v, want %v", fetched, tc.fetched)
			}
			if tc.want != tr.OutcomeOK && (node.moved != 0 || res["path"] != nil) {
				t.Errorf("a %s answer renamed or recorded a profile: moved %d, %v", tc.want, node.moved, res)
			}
			if res["owner_before"] == nil {
				t.Errorf("owner before not recorded: %v", res)
			}
		})
	}
}

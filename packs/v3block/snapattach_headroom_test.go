package v3block

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// routeNode answers each command by the first route whose key it contains;
// a command no route names succeeds with no output.
type routeNode struct {
	cmds   []string
	routes []route
}

type route struct {
	key   string
	reply func(cmd string) (string, int)
}

func (n *routeNode) Run(_ context.Context, cmd string) (string, string, int, error) {
	n.cmds = append(n.cmds, cmd)
	for _, r := range n.routes {
		if strings.Contains(cmd, r.key) {
			out, code := r.reply(cmd)
			return out, "", code, nil
		}
	}
	return "", "", 0, nil
}

func (n *routeNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

func headroomRun(n *routeNode) *sdRun {
	v := &vsVolume{Name: "v1"}
	v.Hosts[0].Status = "localhost:19501"
	return &sdRun{ctx: context.Background(), node: n, v: v,
		s:  &vsSet{Bin: "/w/bin", Master: "localhost:19400", Filer: "localhost:29388", ChunkPath: "/sd-chunks"},
		st: &sdState{Att: map[string]string{}}}
}

// listed is a list answer naming n snapshots, as curl prints it with its tail.
func listed(names ...string) func(string) (string, int) {
	return func(string) (string, int) {
		var b struct {
			Snapshots []map[string]any `json:"snapshots"`
		}
		for _, n := range names {
			b.Snapshots = append(b.Snapshots, map[string]any{"name": n, "volumeID": "v1", "state": "active"})
		}
		out, _ := json.Marshal(b)
		return string(out) + "\n200 0.010", 0
	}
}

// A HEAD holds at most ten named snapshots (the product's layout.MaxSnapshots),
// S0 among them. A P8 cell keeps every name it takes until it ends, so the
// cell is refused before its first snapshot when the names already in HEAD
// and its count would pass the cap, never on its tenth.
func TestSnapattachP8RoomAtTheHeadCap(t *testing.T) {
	for _, c := range []struct {
		have  []string
		count int
		ok    bool
	}{
		{[]string{"s0"}, 9, true},
		{[]string{"s0"}, 10, false},
		{[]string{"s0", "left-over"}, 9, false},
		{[]string{"s0", "left-over"}, 8, true},
	} {
		n := &routeNode{routes: []route{{"/chunk/snapshots?", listed(c.have...)}}}
		err := headroomRun(n).p8Room(c.count)
		if (err == nil) != c.ok {
			t.Errorf("HEAD holds %d, cell of %d: err %v, want ok=%v", len(c.have), c.count, err, c.ok)
		}
		if err != nil && !strings.Contains(err.Error(), "10") {
			t.Errorf("the refusal does not name the cap: %v", err)
		}
	}
}

// A cell's names are deleted when it ends, oldest first, each one's
// attachment dropped from the expected census; the first refused delete
// stops the release and fails it.
func TestSnapattachReleaseNamesOldestFirst(t *testing.T) {
	var order []string
	del := func(refuse string) func(string) (string, int) {
		return func(cmd string) (string, int) {
			m := regexp.MustCompile(`"name":"([^"]+)"`).FindStringSubmatch(cmd)
			if m == nil {
				return "\n400 0.001", 0
			}
			order = append(order, m[1])
			if m[1] == refuse {
				return `{"code":"layout_refused"}` + "\n409 0.001", 0
			}
			return `{"volumeID":"v1","name":"` + m[1] + `","state":"deleted"}` + "\n200 0.001", 0
		}
	}
	n := &routeNode{routes: []route{{"/chunk/snapshot/delete", del("")}}}
	r := headroomRun(n)
	r.st.Att = map[string]string{"p8-a-01": "x1", "p8-a-02": "x2", "p8-a-03": "x3", "s0": "x0"}
	if err := r.releaseNames([]string{"p8-a-01", "p8-a-02", "p8-a-03"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "p8-a-01,p8-a-02,p8-a-03" {
		t.Errorf("deleted %v, want oldest first", order)
	}
	if len(r.st.Att) != 1 || r.st.Att["s0"] != "x0" {
		t.Errorf("expected census after the release: %v", r.st.Att)
	}

	order = nil
	n = &routeNode{routes: []route{{"/chunk/snapshot/delete", del("p8-a-02")}}}
	r = headroomRun(n)
	r.st.Att = map[string]string{"p8-a-01": "x1", "p8-a-02": "x2", "p8-a-03": "x3"}
	if err := r.releaseNames([]string{"p8-a-01", "p8-a-02", "p8-a-03"}); err == nil {
		t.Error("a refused delete released")
	}
	if strings.Join(order, ",") != "p8-a-01,p8-a-02" {
		t.Errorf("deleted %v, want a stop at the refusal", order)
	}
}

// A delete opens a cleaning session, and HEAD refuses a snapshot while one is
// open (409 layout_busy). Before a measured snapshot the harness waits,
// bounded and outside the measurement, for HEAD to be idle, reading it with
// the product's own ops chunk show on the run's store.
func TestSnapattachHeadIdleWaitsOutACleaning(t *testing.T) {
	show := func(kinds ...string) func(string) (string, int) {
		i := 0
		return func(string) (string, int) {
			k := kinds[len(kinds)-1]
			if i < len(kinds) {
				k = kinds[i]
			}
			i++
			return fmt.Sprintf(`{"volume":{},"head":{"Gen":7,"activity":{"kind":%q,"session":"s1"}}}`, k), 0
		}
	}
	n := &routeNode{routes: []route{{" ops chunk show ", show("clean", "clean", "idle")}}}
	if _, err := headroomRun(n).headIdle(5 * time.Second); err != nil {
		t.Fatalf("idle on the third read: %v", err)
	}
	var reads int
	for _, c := range n.cmds {
		if strings.Contains(c, " ops chunk show ") {
			reads++
			for _, want := range []string{"--volume " + shellQuote("v1"), "--master " + shellQuote("localhost:19400"),
				"--chunk-filer " + shellQuote("localhost:29388"), "--chunk-path " + shellQuote("/sd-chunks")} {
				if !strings.Contains(c, want) {
					t.Errorf("show lacks %q: %s", want, c)
				}
			}
		}
	}
	if reads != 3 {
		t.Errorf("%d reads, want 3", reads)
	}
	n = &routeNode{routes: []route{{" ops chunk show ", show("clean")}}}
	if _, err := headroomRun(n).headIdle(time.Second); err == nil || !strings.Contains(err.Error(), "clean") {
		t.Errorf("a cleaning that never ends: %v", err)
	}
	n = &routeNode{routes: []route{{" ops chunk show ", func(string) (string, int) { return `{"code":"unavailable"}`, 1 }}}}
	if _, err := headroomRun(n).headIdle(time.Second); err == nil {
		t.Error("an unreadable HEAD counted as idle")
	}
}

// The restore target is deleted in the run's own store: volume-delete is
// given the run's --chunk-path (its default is another directory).
func TestSnapattachReleaseTargetUsesTheRunsStore(t *testing.T) {
	n := &routeNode{routes: []route{{" ops chunk volume-delete ", func(string) (string, int) { return `{"volume":"vr1-0a","state":"deleted"}`, 0 }},
		{" ops chunk release ", func(string) (string, int) { return `{"state":"released"}`, 0 }}}}
	r := headroomRun(n)
	if err := r.releaseTarget(&vsVolume{Name: "vr1", NQN: "nqn.test:vr1"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range n.cmds {
		if strings.Contains(c, " ops chunk volume-delete ") && !strings.Contains(c, "--chunk-path "+shellQuote("/sd-chunks")) {
			t.Errorf("volume-delete outside the run's store: %s", c)
		}
	}
}

// The committed scenario fits the product's limits: every P8 cell's count
// plus S0 within a HEAD's ten names, and the store's volume server admits
// the largest attachment the scenario asks for (weed's default upload limit
// is 256 MiB, so it is set explicitly).
func TestSnapshotAttachmentScenarioFitsTheProduct(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/snapshot-attachment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"p8_count", "p8_mem_count"} {
		if n, err := strconv.Atoi(s.Env[k]); err != nil || n+1 > sdHeadSnapshots {
			t.Errorf("%s = %q: with S0, more than the %d names a HEAD holds", k, s.Env[k], sdHeadSnapshots)
		}
	}
	largest := int64(0)
	for _, k := range []string{"mem_bytes", "p8_mem_bytes"} {
		n, err := strconv.ParseInt(s.Env[k], 10, 64)
		if err != nil {
			t.Fatalf("%s = %q", k, s.Env[k])
		}
		largest = max(largest, n)
	}
	var launch string
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if strings.Contains(a.Params["cmd"], `"$WEED" volume `) {
				launch = a.Params["cmd"]
			}
		}
	}
	m := regexp.MustCompile(`"\$WEED" volume [^\n]*-fileSizeLimitMB=(\{\{ *(\w+) *\}\}|\d+)`).FindStringSubmatch(launch)
	if m == nil {
		t.Fatal("weed volume runs with its default upload limit (256 MiB)")
	}
	v := m[1]
	if m[2] != "" {
		v = s.Env[m[2]]
	}
	mb, err := strconv.ParseInt(v, 10, 64)
	if err != nil || mb<<20 <= largest {
		t.Errorf("-fileSizeLimitMB=%s does not admit a %d-byte attachment", v, largest)
	}
}

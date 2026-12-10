package v3block

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// sampleNode is the host of v3_sample_resources's tests: the ownership
// ledger, each holder's identity read (proc_peak.py) by its ledger name,
// its /status memory (holder_metrics.py) and /status/durable by its status
// address, the store files' stat, and the filer's listings.
type sampleNode struct {
	mu     sync.Mutex
	cmds   []string
	ledger string
	procs  map[string]string // holder name -> proc_peak.py's "proc" object (JSON)
	// procsAfter, when it names a holder, is proc_peak.py's answer from its
	// second read in one sample on (the identity read again after the
	// endpoint reads).
	procsAfter map[string]string
	procCalls  map[string]int
	// stall makes every command but the ledger's read block until its
	// context ends; cancelled counts the commands the sampler cancelled.
	stall     bool
	cancelled int
	// listingHold makes the filer listings block until their context ends;
	// listingLate makes them answer, successfully, only after that long,
	// whatever their context (a cancellation-insensitive late answer).
	listingHold bool
	listingLate time.Duration
	// ledgerFail makes the ownership ledger's read fail.
	ledgerFail bool
	// authority answers the listing of the blockmaster's authority store
	// files ("size|blocks|unit" lines); empty: the listing fails.
	authority string
	metrics   map[string]string // status addr -> holder_metrics.py's answer (JSON)
	durable   map[string]string // status addr -> /status/durable (JSON)
	stats     string            // stat's answer for the store files
	// fsBlock is stat -f's answer for the store's filesystem block size (\"\": the read fails).
	fsBlock string
	dirs    map[string]string // volume name -> listDirs answer (JSON)
	files   map[string]string // store dir -> listFiles answer (JSON)
	// The store's capacity reads: the weed master's /dir/status, du -sb of
	// the store's directory, and its filesystem's free bytes (df -P -B1).
	storeStatus, storeUsed, storeFree string
	// meminfo is the host's /proc/meminfo ("": the read fails).
	meminfo string
	// units: a unit name -> systemctl show's ActiveState and SubState lines.
	units map[string]string
}

func (n *sampleNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	n.mu.Lock()
	n.cmds = append(n.cmds, cmd)
	n.mu.Unlock()
	if listing := strings.Contains(cmd, "namePattern") || strings.Contains(cmd, "0o20000000000"); listing && n.listingHold {
		<-ctx.Done()
		return "", "", -1, ctx.Err()
	} else if listing && n.listingLate > 0 {
		time.Sleep(n.listingLate)
	}
	if n.stall && !strings.HasPrefix(cmd, "cat ") {
		<-ctx.Done()
		n.mu.Lock()
		n.cancelled++
		n.mu.Unlock()
		return "", "", -1, ctx.Err()
	}
	arg := func(set map[string]string) (string, bool) {
		for k, v := range set {
			if strings.Contains(cmd, " "+k+" ") || strings.HasSuffix(cmd, " "+k) || strings.Contains(cmd, "/"+k+"?") || strings.Contains(cmd, "//"+k+"/") {
				return v, true
			}
		}
		return "", false
	}
	switch {
	case strings.Contains(cmd, "systemctl show -p ActiveState -p SubState"):
		for u, v := range n.units {
			if strings.Contains(cmd, u) {
				return v, "", 0, nil
			}
		}
		return "", "Unit not loaded", 1, nil
	case strings.HasPrefix(cmd, "find "):
		if n.authority == "" {
			return "", "find: '/w/master/authority': No such file or directory", 1, nil
		}
		return n.authority, "", 0, nil
	case strings.Contains(cmd, "/dir/status"):
		if n.storeStatus == "" {
			return "", "curl: (7) Failed to connect", 7, nil
		}
		return n.storeStatus, "", 0, nil
	case strings.HasPrefix(cmd, "du -sb "):
		return n.storeUsed + "\t/w/weed/v\n", "", 0, nil
	case strings.HasPrefix(cmd, "df -P -B1 "):
		return "Filesystem 1-blocks Used Available Capacity Mounted on\n/dev/root 300000000000 1 " + n.storeFree + " 1% /\n", "", 0, nil
	case cmd == "cat /proc/meminfo":
		if n.meminfo == "" {
			return "", "cat: /proc/meminfo: No such file or directory", 1, nil
		}
		return n.meminfo, "", 0, nil
	case strings.HasPrefix(cmd, "cat "):
		if n.ledgerFail {
			return "", "cat: /w/owned: Permission denied", 1, nil
		}
		return n.ledger, "", 0, nil
	case strings.Contains(cmd, "VmHWM"):
		if v, ok := arg(n.procs); ok {
			for name := range n.procs {
				if strings.Contains(cmd, " "+name+" ") {
					n.mu.Lock()
					if n.procCalls == nil {
						n.procCalls = map[string]int{}
					}
					n.procCalls[name]++
					k := n.procCalls[name]
					n.mu.Unlock()
					if after, ok := n.procsAfter[name]; ok && k%2 == 0 {
						v = after
					}
				}
			}
			return `{"proc": ` + v + `}`, "", 0, nil
		}
		return `{"proc": {"pid": null, "why": "not in the ownership ledger"}}`, "", 0, nil
	case strings.Contains(cmd, "FormatLevel"):
		if v, ok := arg(n.metrics); ok {
			return v, "", 0, nil
		}
		return "", "connection refused", 1, nil
	case strings.Contains(cmd, "/status/durable"):
		if v, ok := arg(n.durable); ok {
			return v, "", 0, nil
		}
		return "", "", 7, nil
	case strings.HasPrefix(cmd, "stat -f "):
		if n.fsBlock == "" {
			return "", "stat: cannot read file system information", 1, nil
		}
		return n.fsBlock, "", 0, nil
	case strings.HasPrefix(cmd, "stat "):
		return n.stats, "", 0, nil
	case strings.Contains(cmd, "namePattern"):
		for k, v := range n.dirs {
			if strings.HasSuffix(cmd, " "+k+"-") {
				return v, "", 0, nil
			}
		}
		return "[]", "", 0, nil
	case strings.Contains(cmd, "0o20000000000"):
		for k, v := range n.files {
			if strings.HasSuffix(cmd, "/"+k) {
				return v, "", 0, nil
			}
		}
		return "[]", "", 0, nil
	}
	return "", "unexpected command", 2, nil
}

func (n *sampleNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

// sampleHost is a node with v01's holder a-v01 running (pid 4242) and its
// earlier b-v01 not running, v02 created by no one.
func sampleHost() *sampleNode {
	return &sampleNode{
		ledger: "100 5 weed-master\n4000 600 blockvolume-b-v01\n4242 777 blockvolume-a-v01\n",
		procs: map[string]string{
			"blockvolume-a-v01": `{"pid": 4242, "start": "777", "VmRSSBytes": 30000000, "FDCount": 41, "Threads": 12, "Unread": {}, "why": "", "state": "owned"}`,
			"blockvolume-b-v01": `{"pid": null, "start": null, "FDCount": null, "Threads": null, "Unread": {}, "why": "pid 4000 is not running", "state": "absent"}`,
		},
		metrics: map[string]string{"127.0.0.1:20012": `{"Memory": {"RSSBytes": 29000000, "HeapInuseBytes": 9000000, "HeapSysBytes": 16000000}, "ChunkStats": null, "FormatLevel": 1, "Unread": {}}`},
		durable: map[string]string{"127.0.0.1:20012": `{"Volumes": [{"VolumeID": "v01", "Path": "/w/vol/a-v01/v01.bin", "FrontierKnown": true, "HeadLSN": 900, "RetainedLSN": 860}]}`},
		stats:   "/w/vol/a-v01/v01.bin|536870912|20480|512\n/w/vol/a-v01/v01.bin.chunkmap|4096|8|512\n",
		fsBlock: "4096\n",
		dirs:    map[string]string{"v01": `["v01-0123abcd"]`},
		files:   map[string]string{"v01-0123abcd": `["HEAD", "chunks/0", "chunks/1", "snapshots/cp1"]`},
	}
}

func sampleRun(t *testing.T, node *sampleNode, params map[string]string, pre func(h *tr.History), during func(h *tr.History, tick int)) (map[string]string, []tr.HistoryRecord, error) {
	t.Helper()
	defer func(n func(*tr.ActionContext, string) (runner, error)) { opNode = n }(opNode)
	opNode = func(*tr.ActionContext, string) (runner, error) { return node, nil }
	ticks := make(chan time.Time, 1)
	if params["_queued"] != "" {
		// A tick already queued when the first sweep ends (a sweep longer than its interval).
		ticks <- time.Now()
	}
	defer func(f func(time.Duration) (<-chan time.Time, func())) { sampleTicks = f }(sampleTicks)
	var asked time.Duration
	sampleTicks = func(d time.Duration) (<-chan time.Time, func()) { asked = d; return ticks, func() {} }
	defer func(f func(int)) { sampleTicked = f }(sampleTicked)
	p := filepath.Join(t.TempDir(), "h.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	if pre != nil {
		pre(h)
	}
	// After each sample: the test's own records, then the next tick (while
	// the step still waits for one). With no during, no tick comes: the
	// step waits for its duration.
	sampleTicked = func(tick int) {
		if during == nil {
			return
		}
		during(h, tick)
		go func() {
			select {
			case ticks <- time.Now():
			case <-time.After(3 * time.Second):
			}
		}()
	}
	spec := []string{"v01", "v02"}
	if params["_spec"] != "" {
		spec = strings.Fields(params["_spec"]) // the cluster spec's volumes, in order
	}
	vs, _ := specVolumes(spec, 20000, "nqn.2026-11.io.seaweedfs:op-")
	actx := &tr.ActionContext{History: h, Vars: map[string]string{"work": "/w", "filer": "127.0.0.1:29588", "chunk_path": "/m1",
		specOrderVar: strings.Join(spec, " ")}, Log: func(string, ...interface{}) {}}
	for _, v := range vs {
		saveVolume(actx, v)
	}
	full := map[string]string{"interval_seconds": "60", "duration_seconds": "3600", "until": "gen_coverage session_end"}
	for k, v := range params {
		if strings.HasPrefix(k, "_") {
			continue
		}
		if v == "-" {
			delete(full, k)
		} else {
			full[k] = v
		}
	}
	out, err := v3SampleResources(context.Background(), actx, tr.Action{Action: "v3_sample_resources", Node: "host", Params: full})
	h.Close()
	if asked != 0 && params["interval_seconds"] == "" && asked != time.Minute {
		t.Errorf("the clock's period %v, want 60 s", asked)
	}
	return out, records(t, p), err
}

func samples(recs []tr.HistoryRecord, kind string) []map[string]any {
	var out []map[string]any
	for _, r := range recs {
		if r.Verb == "resource_sample" && r.Result["kind"] == kind {
			out = append(out, r.Result)
		}
	}
	return out
}

// One sample per holder of the run's ownership ledger (its last record:
// the identity proc_peak.py checks) and one per volume: the holder's memory
// from its status, its FD count and OS threads from /proc of the recorded
// pid, its WAL's retained count (HeadLSN + 1 - RetainedLSN, only when the
// frontier is known) and its store file's apparent and allocated bytes; the
// volume's object count under its store directory. A holder that is not
// running is recorded with every value null and why; never a zero.
func TestSampleResourcesRecordsEachHolderAndVolume(t *testing.T) {
	node := sampleHost()
	_, recs, err := sampleRun(t, node, nil, nil, func(h *tr.History, tick int) {
		if tick == 1 {
			h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "gen_coverage"})
			h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "session_end", Volume: "sv"})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	hs := samples(recs, "holder")
	if len(hs) != 2 {
		t.Fatalf("holder samples %v", hs)
	}
	var a, b map[string]any
	for _, s := range hs {
		switch s["holder"] {
		case "blockvolume-a-v01":
			a = s
		case "blockvolume-b-v01":
			b = s
		}
	}
	want := map[string]any{"volume": "v01", "pid": float64(4242), "start": "777", "rss_bytes": float64(29000000), "heap_inuse_bytes": float64(9000000),
		"heap_sys_bytes": float64(16000000), "fds": float64(41), "threads": float64(12), "wal_retained_lsns": float64(41),
		"store_path": "/w/vol/a-v01/v01.bin", "store_apparent_bytes": float64(536870912), "store_allocated_bytes": float64(20480 * 512)}
	for k, v := range want {
		if a[k] != v {
			t.Errorf("a-v01 %s = %v, want %v", k, a[k], v)
		}
	}
	if sc, _ := a["sidecars"].(map[string]any); fmt.Sprint(sc["chunkmap"]) != "map[allocated_bytes:4096 apparent_bytes:4096]" || sc["chunkpresence"] != nil {
		t.Errorf("sidecars %v", a["sidecars"])
	}
	for _, k := range []string{"pid", "rss_bytes", "heap_inuse_bytes", "fds", "threads", "wal_retained_lsns", "store_allocated_bytes"} {
		if v, ok := b[k]; !ok || v != nil {
			t.Errorf("b-v01 (not running) %s = %v (present %v), want null", k, v, ok)
		}
	}
	if why, _ := b["absent"].(map[string]any); why["pid"] == nil || !strings.Contains(fmt.Sprint(why["pid"]), "not running") {
		t.Errorf("b-v01 absent %v", b["absent"])
	}
	vols := samples(recs, "volume")
	var v1, v2 map[string]any
	for _, s := range vols {
		switch s["volume"] {
		case "v01":
			v1 = s
		case "v02":
			v2 = s
		}
	}
	if v1["objects"] != float64(4) || v1["store_dir"] != "v01-0123abcd" {
		t.Errorf("v01 %v", v1)
	}
	if v, ok := v2["objects"]; !ok || v != nil {
		t.Errorf("v02 (no store directory) objects %v, want null", v2)
	}
	for _, c := range node.cmds {
		if strings.Contains(c, "pgrep") || strings.Contains(c, "pidof") {
			t.Fatalf("a process found by name: %s", c)
		}
	}
	if !strings.Contains(strings.Join(node.cmds, "\n"), "/w/owned blockvolume-a-v01 127.0.0.1:20012 read") {
		t.Fatal("the holder's identity is not the ledger's, checked at its status address")
	}
}

// A value the holder did not send is null with why, never zero: no Memory
// in its status, a frontier not known, a store file stat cannot read.
func TestSampleResourcesAbsentIsNullNotZero(t *testing.T) {
	node := sampleHost()
	node.metrics["127.0.0.1:20012"] = `{"Memory": null, "ChunkStats": null, "FormatLevel": null, "Unread": {"Memory": "/status: timed out"}}`
	node.durable["127.0.0.1:20012"] = `{"Volumes": [{"VolumeID": "v01", "Path": "/w/vol/a-v01/v01.bin", "FrontierKnown": false, "HeadLSN": 0, "RetainedLSN": 0}]}`
	node.stats = ""
	node.procs["blockvolume-a-v01"] = `{"pid": 4242, "start": "777", "FDCount": null, "Threads": 12, "Unread": {"FDCount": "fd: permission denied"}, "why": "", "state": "owned"}`
	_, recs, err := sampleRun(t, node, map[string]string{"duration_seconds": "1", "until": "-"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var a map[string]any
	for _, s := range samples(recs, "holder") {
		if s["holder"] == "blockvolume-a-v01" {
			a = s
		}
	}
	absent, _ := a["absent"].(map[string]any)
	for _, k := range []string{"rss_bytes", "heap_inuse_bytes", "heap_sys_bytes", "wal_retained_lsns", "store_apparent_bytes", "store_allocated_bytes", "fds"} {
		if v, ok := a[k]; !ok || v != nil || absent[k] == nil {
			t.Errorf("%s = %v (present %v, why %v), want null with why", k, v, ok, absent[k])
		}
	}
	if a["threads"] != float64(12) {
		t.Errorf("threads %v", a["threads"])
	}
}

// The WAL's retained window is [RetainedLSN, HeadLSN]: its count is
// HeadLSN + 1 - RetainedLSN. The product encodes an empty window as
// RetainedLSN = HeadLSN + 1 (seaweed-block faf420c1 core/storage/
// walstore.go:255-258 and :333-338: opened at a checkpoint, walHead = the
// checkpoint, walTail = the checkpoint + 1; :597-603: a write moves walHead,
// and walTail only when it is 0). Soak 4d: every one of its 256 "HeadLSN
// below RetainedLSN" answers was exactly that. An empty window samples 0;
// a RetainedLSN beyond HeadLSN + 1 is inconsistent: null with why.
func TestSampleResourcesEmptyWALWindowIsZero(t *testing.T) {
	for _, c := range []struct {
		head, retained int
		want           any
	}{{900, 860, float64(41)}, {900, 900, float64(1)}, {900, 901, float64(0)}, {900, 905, nil}} {
		node := sampleHost()
		node.durable["127.0.0.1:20012"] = fmt.Sprintf(`{"Volumes": [{"VolumeID": "v01", "Path": "/w/vol/a-v01/v01.bin", "FrontierKnown": true, "HeadLSN": %d, "RetainedLSN": %d}]}`, c.head, c.retained)
		_, recs, err := sampleRun(t, node, map[string]string{"duration_seconds": "1", "until": "-"}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		var a map[string]any
		for _, s := range samples(recs, "holder") {
			if s["holder"] == "blockvolume-a-v01" {
				a = s
			}
		}
		absent, _ := a["absent"].(map[string]any)
		if v, ok := a["wal_retained_lsns"]; !ok || v != c.want || (c.want == nil) != (absent["wal_retained_lsns"] != nil) {
			t.Errorf("H %d S %d: wal_retained_lsns %v (present %v, why %v), want %v", c.head, c.retained, v, ok, absent["wal_retained_lsns"], c.want)
		}
	}
}

// The step samples at once and then every interval_seconds; it ends when
// every verb of until has been recorded after it started (the other
// actions of its parallel phase are done), else at duration_seconds. One
// observe record resource_sampling_end says how many samples and why it
// stopped.
func TestSampleResourcesEndsAtUntilOrDuration(t *testing.T) {
	node := sampleHost()
	_, recs, err := sampleRun(t, node, nil, nil, func(h *tr.History, tick int) {
		switch tick {
		case 1:
			h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "gen_coverage"})
		case 3:
			h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "session_end", Volume: "sv"})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	end := sessionLast(t, recs, "resource_sampling_end")
	if end["samples"] != float64(3) || end["stopped_by"] != "until" || len(samples(recs, "volume")) != 6 {
		t.Fatalf("end %v, %d volume samples", end, len(samples(recs, "volume")))
	}
	// A record of an until verb from BEFORE the step does not end it.
	start := time.Now()
	_, recs, err = sampleRun(t, node, map[string]string{"duration_seconds": "1"}, func(h *tr.History) {
		h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "gen_coverage"})
		h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "session_end", Volume: "sv"})
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if end := sessionLast(t, recs, "resource_sampling_end"); end["stopped_by"] != "duration" || time.Since(start) < time.Second {
		t.Fatalf("end %v after %v", end, time.Since(start))
	}
	for what, p := range map[string]map[string]string{"no duration": {"duration_seconds": "-"}, "interval 0": {"interval_seconds": "0"}} {
		if _, _, err := sampleRun(t, sampleHost(), p, nil, nil); err == nil {
			t.Errorf("%s: not refused", what)
		}
	}
}

// The script's answer is one JSON object; a field type the step does not
// expect is refused as an unreadable answer (absent), not read as zero.
func TestSampleResourcesUnreadableAnswerIsAbsent(t *testing.T) {
	node := sampleHost()
	node.durable["127.0.0.1:20012"] = `not json`
	_, recs, err := sampleRun(t, node, map[string]string{"duration_seconds": "1", "until": "-"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range samples(recs, "holder") {
		if s["holder"] != "blockvolume-a-v01" {
			continue
		}
		absent, _ := s["absent"].(map[string]any)
		if v, ok := s["wal_retained_lsns"]; !ok || v != nil || absent["wal_retained_lsns"] == nil {
			b, _ := json.Marshal(s)
			t.Fatalf("sample %s", b)
		}
	}
}

// The identity is read again after the holder's endpoint reads: a holder
// replaced in between (another pid or start time) leaves the memory, the
// WAL and the store values of that sample null with why (crossed), never
// credited to the identity read first.
func TestSampleResourcesIdentityRecheckedAfterTheReads(t *testing.T) {
	node := sampleHost()
	node.procsAfter = map[string]string{"blockvolume-a-v01": `{"pid": 5151, "start": "901", "FDCount": 9, "Threads": 3, "Unread": {}, "why": "", "state": "owned"}`}
	_, recs, err := sampleRun(t, node, map[string]string{"duration_seconds": "1", "until": "-"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var a map[string]any
	for _, s := range samples(recs, "holder") {
		if s["holder"] == "blockvolume-a-v01" {
			a = s
		}
	}
	absent, _ := a["absent"].(map[string]any)
	for _, k := range []string{"rss_bytes", "heap_inuse_bytes", "wal_retained_lsns", "store_allocated_bytes", "store_apparent_bytes"} {
		if v, ok := a[k]; !ok || v != nil || !strings.Contains(fmt.Sprint(absent[k]), "replaced between") {
			t.Errorf("%s = %v (why %v), want null: the holder was replaced between the reads", k, v, absent[k])
		}
	}
	if a["pid"] != float64(4242) || a["crossed"] != true {
		t.Errorf("pid %v crossed %v", a["pid"], a["crossed"])
	}
	// The same identity on both reads: the values stand.
	_, recs, err = sampleRun(t, sampleHost(), map[string]string{"duration_seconds": "1", "until": "-"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range samples(recs, "holder") {
		if s["holder"] == "blockvolume-a-v01" && (s["rss_bytes"] != float64(29000000) || s["crossed"] != false) {
			t.Errorf("an unchanged identity: %v", s)
		}
	}
}

// Each sample says what the sampler saw (state) and which values it could
// not read (unread): a holder active (its identity holds), stopped (its
// owned process positively not there) or unread (its identity not read);
// a volume active (its store directory listed), absent (none) or unread.
// A value null for a positive reason (the WAL's frontier not known, a
// replacement between the reads) is not unread.
func TestSampleResourcesStatesAndUnreadValues(t *testing.T) {
	node := sampleHost()
	node.metrics["127.0.0.1:20012"] = `{"Memory": null, "ChunkStats": null, "FormatLevel": null, "Unread": {"Memory": "/status: timed out"}}`
	node.durable["127.0.0.1:20012"] = `{"Volumes": [{"VolumeID": "v01", "Path": "/w/vol/a-v01/v01.bin", "FrontierKnown": false, "HeadLSN": 0, "RetainedLSN": 0}]}`
	node.dirs["v02"] = "not json"
	_, recs, err := sampleRun(t, node, map[string]string{"duration_seconds": "1", "until": "-"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]map[string]any{}
	for _, s := range samples(recs, "holder") {
		by[fmt.Sprint(s["holder"])] = s
	}
	for _, s := range samples(recs, "volume") {
		by[fmt.Sprint(s["volume"])] = s
	}
	a, b := by["blockvolume-a-v01"], by["blockvolume-b-v01"]
	if a["state"] != "active" || b["state"] != "stopped" {
		t.Fatalf("states a %v b %v", a["state"], b["state"])
	}
	if got := fmt.Sprint(a["unread"]); got != "[heap_inuse_bytes heap_sys_bytes rss_bytes]" {
		t.Errorf("a unread %s, want the memory only (the frontier not known is no read failure)", got)
	}
	if by["v01"]["state"] != "active" || by["v02"]["state"] != "unread" {
		t.Errorf("volumes v01 %v v02 %v", by["v01"]["state"], by["v02"]["state"])
	}
	// A volume with no store directory is absent; a holder whose identity
	// could not be read is unread.
	node = sampleHost()
	node.procs["blockvolume-a-v01"] = `{"pid": null, "start": null, "Unread": {}, "why": "ledger: permission denied", "state": "unread"}`
	_, recs, err = sampleRun(t, node, map[string]string{"duration_seconds": "1", "until": "-"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range samples(recs, "holder") {
		if s["holder"] == "blockvolume-a-v01" && s["state"] != "unread" {
			t.Errorf("identity unread: state %v", s["state"])
		}
	}
	for _, s := range samples(recs, "volume") {
		if s["volume"] == "v02" && s["state"] != "absent" {
			t.Errorf("no store directory: state %v", s["state"])
		}
	}
}

// The step's duration bounds every read: a sweep has a work budget (its
// interval), checked between sources; a source not reached within it is
// recorded unread with why, never read late, and a read still running at
// the budget is cancelled and credits nothing. A stalled host cannot hold
// the step past its duration.
func TestSampleResourcesSweepBudget(t *testing.T) {
	node := sampleHost()
	node.stall = true
	start := time.Now()
	_, recs, err := sampleRun(t, node, map[string]string{"interval_seconds": "1", "duration_seconds": "2", "until": "-"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el > 4*time.Second {
		t.Fatalf("the step ran %v past its 2 s duration", el)
	}
	end := sessionLast(t, recs, "resource_sampling_end")
	if end["sweeps_overran"] == nil || end["sweeps_overran"].(float64) < 1 || end["sweep_max_ns"] == nil {
		t.Errorf("end %v: an overrun sweep and the sweeps' cost recorded", end)
	}
	budget := 0
	for _, kind := range []string{"holder", "volume"} {
		for _, s := range samples(recs, kind) {
			if s["state"] != "unread" {
				t.Errorf("%s sample %v: a stalled read credited", kind, s)
			}
			if strings.Contains(fmt.Sprint(s["absent"]), "budget") {
				budget++
			}
		}
	}
	if budget == 0 {
		t.Error("no source recorded as not read within the sweep's budget")
	}
	if node.cancelled == 0 {
		t.Error("no stalled command was cancelled at the budget")
	}
}

// A tick that queued while a sweep ran over its interval does not start the
// next sweep at once: it is skipped (counted), and the next sweep waits for
// its own tick.
func TestSampleResourcesNoBackToBackSweeps(t *testing.T) {
	_, recs, err := sampleRun(t, sampleHost(), map[string]string{"duration_seconds": "1", "until": "-", "_queued": "1"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if end := sessionLast(t, recs, "resource_sampling_end"); end["samples"] != float64(1) || end["skipped_ticks"] != float64(1) {
		t.Fatalf("end %v: one sweep, the queued tick skipped", end)
	}
}

// The end detection keeps a cursor: each record after the step's start is
// decoded once, a last line not yet complete is left for the next poll,
// and the verbs seen are kept.
func TestSampleWatchReadsEachRecordOnce(t *testing.T) {
	p := filepath.Join(t.TempDir(), "h.jsonl")
	line := func(verb string) string { return `{"seq":1,"kind":"observe","verb":"` + verb + `","mono_ns":1}` + "\n" }
	if err := os.WriteFile(p, []byte(line("a")+line("gen_coverage")+line("b")+`{"seq":4,"kind":"obs`), 0o644); err != nil {
		t.Fatal(err)
	}
	w := newSampleWatch(0, []string{"gen_coverage", "session_end"})
	if w.poll(p) || w.read != 3 {
		t.Fatalf("first poll: read %d (want 3, the partial line left)", w.read)
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`erve","verb":"session_end","mono_ns":1}` + "\n" + line("c"))
	f.Close()
	// The partial line, now complete, is read once; the poll stops at the
	// last verb it needs (the record after it is not read).
	if !w.poll(p) || w.read != 4 {
		t.Fatalf("second poll: read %d (want 4: each record once, none after the last verb needed), both verbs seen", w.read)
	}
	if !w.poll(p) || w.read != 4 {
		t.Fatalf("a poll after the end: read %d", w.read)
	}
}

// Over a growing history the step decodes each record after its start
// once, not the whole prefix at each tick; resource_sampling_end records
// how many it read.
func TestSampleResourcesEndDetectionReadsEachRecordOnce(t *testing.T) {
	_, recs, err := sampleRun(t, sampleHost(), nil, nil, func(h *tr.History, tick int) {
		for i := 0; i < 20; i++ {
			h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "gen_step"})
		}
		if tick == 6 {
			h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "gen_coverage"})
			h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "session_end", Volume: "sv"})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	end := sessionLast(t, recs, "resource_sampling_end")
	read, _ := end["end_detection_records_read"].(float64)
	// Every record but the end and resource_sampling_end itself was written after the start.
	if read == 0 || int(read) > len(recs)-2 {
		t.Fatalf("end detection read %v records of %d: each once", end["end_detection_records_read"], len(recs)-2)
	}
}

// The store filesystem's block size (statfs of the store file's
// filesystem) is recorded as store_block_bytes, the store cap's one-block
// slack; a read that fails leaves it null, its why recorded and the value
// unread.
func TestSampleResourcesRecordsTheStoreBlockSize(t *testing.T) {
	node := sampleHost()
	_, recs, err := sampleRun(t, node, map[string]string{"duration_seconds": "1", "until": "-"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	holderA := func(recs []tr.HistoryRecord) map[string]any {
		for _, s := range samples(recs, "holder") {
			if s["holder"] == "blockvolume-a-v01" {
				return s
			}
		}
		return nil
	}
	if a := holderA(recs); a["store_block_bytes"] != float64(4096) {
		t.Fatalf("store_block_bytes %v", a["store_block_bytes"])
	}
	if !strings.Contains(strings.Join(node.cmds, "\n"), "stat -f -c %S -- /w/vol/a-v01/v01.bin") {
		t.Fatal("the block size is not read from the store file's filesystem")
	}
	node = sampleHost()
	node.fsBlock = ""
	_, recs, err = sampleRun(t, node, map[string]string{"duration_seconds": "1", "until": "-"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := holderA(recs)
	absent, _ := a["absent"].(map[string]any)
	if v, ok := a["store_block_bytes"]; !ok || v != nil || absent["store_block_bytes"] == nil || !strings.Contains(fmt.Sprint(a["unread"]), "store_block_bytes") {
		t.Fatalf("an unread block size: %v (why %v, unread %v)", a["store_block_bytes"], absent["store_block_bytes"], a["unread"])
	}
}

// The volume listings run under the sweep's budget like every other read:
// a held listing is cancelled at the budget, and a listing that answers
// after it (whatever its context) is not credited: the volume is unread,
// never active or absent on a late answer.
func TestSampleResourcesVolumeListingsAreBounded(t *testing.T) {
	for what, node := range map[string]*sampleNode{"held": {listingHold: true}, "late success": {listingLate: 1500 * time.Millisecond}} {
		h := sampleHost()
		h.listingHold, h.listingLate = node.listingHold, node.listingLate
		start := time.Now()
		_, recs, err := sampleRun(t, h, map[string]string{"interval_seconds": "1", "duration_seconds": "2", "until": "-"}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if el := time.Since(start); el > 4*time.Second {
			t.Errorf("%s: the step ran %v past its 2 s duration", what, el)
		}
		vols := samples(recs, "volume")
		if len(vols) == 0 {
			t.Fatalf("%s: no volume sample", what)
		}
		for _, v := range vols {
			if v["state"] != "unread" || v["objects"] != nil {
				t.Errorf("%s: volume %v state %v objects %v: a listing past the budget credited", what, v["volume"], v["state"], v["objects"])
			}
		}
	}
}

// sampleRG runs the sampler for ticks sweeps over node (each tick's
// changes made by perTick before its sweep), ends it as a finished soak
// does (the generator's and the session's end records, a planned stop),
// places its real records five minutes apart on the history's clock (the
// sampler's own records unchanged), and judges them with RG (the checker
// itself, through python). It returns RG's result.
func sampleRG(t *testing.T, node *sampleNode, ticks int, perTick func(node *sampleNode, tick int)) map[string]any {
	t.Helper()
	return sampleRGWith(t, node, ticks, perTick, nil, func(h *tr.History) {
		h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_coverage"})
		h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "session_end", Volume: "sv", Result: map[string]any{"outcome": "ok", "stopped_by": "planned duration"}})
	})
}

// sampleRGWith is sampleRG with the history's records before the sampler
// starts (pre) and the activities' end records at the last tick (ends).
func sampleRGWith(t *testing.T, node *sampleNode, ticks int, perTick func(node *sampleNode, tick int), pre, ends func(h *tr.History)) map[string]any {
	t.Helper()
	py := ""
	for _, c := range []string{"python3", "python"} {
		if p, err := exec.LookPath(c); err == nil && exec.Command(p, "-c", "print(1)").Run() == nil {
			py = p
			break
		}
	}
	if py == "" {
		t.Skip("no python to run the checker")
	}
	_, recs, err := sampleRun(t, node, map[string]string{"duration_seconds": "3600"}, pre, func(h *tr.History, tick int) {
		if tick == ticks {
			ends(h)
			return
		}
		// The run's load: one generator operation on v01 a tick, constant
		// (RG judges a series only under load comparable to its early hours).
		if seq, err := h.Invoke(tr.HistoryRecord{Client: "gen", Op: "Volume.Write", Verb: "v3_op_write", Volume: "v01"}); err == nil {
			h.Complete(seq, tr.OutcomeOK, nil)
		}
		if perTick != nil {
			perTick(node, tick+1)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	var last int64
	for _, r := range recs {
		mono := last + 1
		if tick, ok := r.Result["tick"].(float64); ok && r.Verb == "resource_sample" {
			mono = max(mono, int64(tick)*int64(5*time.Minute))
		}
		r.MonoNs, last = mono, mono
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	dir := t.TempDir()
	hist, out := filepath.Join(dir, "history.jsonl"), filepath.Join(dir, "checks.json")
	if err := os.WriteFile(hist, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(py, "-I", "../../checkers/history_check.py", hist, "--json", out, "--product", "product", "--checkers", "RG", "--only")
	if o, err := cmd.CombinedOutput(); err != nil && len(o) == 0 {
		t.Fatalf("the checker: %v", err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v["RG"]
}

// sampleTwoHolders is sampleHost with b-v01 running too (pid 4000, its own
// status and store), both holders' store files in stat's answer.
func sampleTwoHolders() *sampleNode {
	n := sampleHost()
	n.procs["blockvolume-b-v01"] = `{"pid": 4000, "start": "600", "FDCount": 30, "Threads": 9, "Unread": {}, "why": "", "state": "owned"}`
	n.metrics["127.0.0.1:20016"] = `{"Memory": {"RSSBytes": 27000000, "HeapInuseBytes": 8000000, "HeapSysBytes": 15000000}, "ChunkStats": null, "FormatLevel": 1, "Unread": {}}`
	n.durable["127.0.0.1:20016"] = `{"Volumes": [{"VolumeID": "v01", "Path": "/w/vol/b-v01/v01.bin", "FrontierKnown": true, "HeadLSN": 500, "RetainedLSN": 480}]}`
	n.stats += "/w/vol/b-v01/v01.bin|536870912|20480|512\n"
	return n
}

// Through RG, from the sampler's own records: two healthy holders PASS; a
// holder whose identity recheck after its endpoint reads cannot be read
// (its reads unverified) owes those reads and is not covered (UNKNOWN); a
// holder positively replaced between its reads owes nothing for them.
func TestSampleResourcesRecheckThroughRG(t *testing.T) {
	if v := sampleRG(t, sampleTwoHolders(), 80, nil); v["verdict"] != "PASS" {
		t.Fatalf("two healthy holders: %v %v", v["verdict"], v["findings"])
	}
	n := sampleTwoHolders()
	n.procsAfter = map[string]string{"blockvolume-b-v01": `{"pid": null, "start": null, "Unread": {}, "why": "listener read exit 1", "state": "unread"}`}
	v := sampleRG(t, n, 80, nil)
	if v["verdict"] != "UNKNOWN" || !strings.Contains(fmt.Sprint(v["findings"]), "blockvolume-b-v01 pid 4000 start 600") {
		t.Fatalf("an unreadable recheck: %v %v", v["verdict"], v["findings"])
	}
	n = sampleTwoHolders()
	n.procsAfter = map[string]string{"blockvolume-b-v01": `{"pid": 4001, "start": "601", "FDCount": 30, "Threads": 9, "Unread": {}, "why": "", "state": "owned"}`}
	if v := sampleRG(t, n, 80, nil); v["verdict"] != "PASS" {
		t.Fatalf("a proven replacement every sample: %v %v", v["verdict"], v["findings"])
	}
}

// Through RG: a store file allocated beyond its size by 1 KiB, with the
// filesystem's block size unread, is no cap evidence: never PASS on an
// assumed 4096 (UNKNOWN). With the block size read (512) the same sizes
// FAIL the cap.
func TestSampleResourcesUnreadBlockSizeThroughRG(t *testing.T) {
	over := func(n *sampleNode) *sampleNode {
		n.stats = "/w/vol/a-v01/v01.bin|536870912|1048578|512\n" // allocated = apparent + 1024
		return n
	}
	n := over(sampleHost())
	n.fsBlock = ""
	if v := sampleRG(t, n, 80, nil); v["verdict"] != "UNKNOWN" {
		t.Fatalf("allocated > apparent, the block size unread: %v %v", v["verdict"], v["findings"])
	}
	n = over(sampleHost())
	n.fsBlock = "512\n"
	if v := sampleRG(t, n, 80, nil); v["verdict"] != "FAIL" {
		t.Fatalf("allocated > apparent + one 512-byte block: %v %v", v["verdict"], v["findings"])
	}
}

// Through RG: the holders the sampler enumerated stay owed when a later
// read of the ownership ledger fails. A healthy prefix followed by
// persistent ledger failures is not covered: UNKNOWN, never PASS on the
// prefix. A run whose ledger never reads leaves the enumeration itself
// unread: UNKNOWN.
func TestSampleResourcesFailedEnumerationThroughRG(t *testing.T) {
	v := sampleRG(t, sampleHost(), 100, func(n *sampleNode, tick int) { n.ledgerFail = tick > 75 })
	if v["verdict"] != "UNKNOWN" || !strings.Contains(fmt.Sprint(v["findings"]), "blockvolume-a-v01") {
		t.Fatalf("a healthy prefix, then the ledger unread: %v %v", v["verdict"], v["findings"])
	}
	n := sampleHost()
	n.ledgerFail = true
	if v := sampleRG(t, n, 80, nil); v["verdict"] != "UNKNOWN" || !strings.Contains(fmt.Sprint(v["findings"]), "ledger") {
		t.Fatalf("the ledger never read: %v %v", v["verdict"], v["findings"])
	}
}

// The sampler records its start (resource_sampling_start, with the verbs it
// waits for) before its first sample: RG's scope for the activities it
// waited for begins there.
func TestSampleResourcesRecordsItsStart(t *testing.T) {
	_, recs, err := sampleRun(t, sampleHost(), map[string]string{"duration_seconds": "1"}, func(h *tr.History) {
		h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "session_end", Volume: "sv"})
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	first := -1
	for i, r := range recs {
		if r.Verb == "resource_sample" {
			first = i
			break
		}
	}
	at := -1
	for i, r := range recs {
		if r.Verb == "resource_sampling_start" {
			at = i
			if u, _ := r.Result["until"].([]any); len(u) != 2 {
				t.Errorf("the start record's until: %v", r.Result["until"])
			}
			break
		}
	}
	if at < 1 || first < 0 || at > first {
		t.Fatalf("resource_sampling_start at %d, the first sample at %d: the start is recorded after the earlier records and before any sample", at, first)
	}
	// The end record carries the start's token: RG binds each end to its start by it.
	tok, _ := recs[at].Result["start_token"].(string)
	if end := sessionLast(t, recs, "resource_sampling_end"); tok == "" || end["start_token"] != tok {
		t.Fatalf("start token %q, the end's %v: the end names its own start", tok, end["start_token"])
	}
}

// Through the real sampler and RG: a session ended by its hard bound, then
// a later normal session_end, stays capped; a session that ended by its
// bound before the sampler started is not one it waited for.
func TestSampleResourcesAwaitedCapThroughRG(t *testing.T) {
	capped := func(v map[string]any) []any {
		c, _ := v["coverage"].(map[string]any)["capped"].([]any)
		return c
	}
	bound := func(h *tr.History) {
		h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "session_end", Volume: "sv", Result: map[string]any{"outcome": "unknown", "stopped_by": "the session bound"}})
	}
	normal := func(h *tr.History) {
		h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_coverage"})
		h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "session_end", Volume: "sv", Result: map[string]any{"outcome": "ok", "stopped_by": "planned duration"}})
	}
	v := sampleRGWith(t, sampleHost(), 4, nil, nil, func(h *tr.History) { bound(h); normal(h) })
	if c := capped(v); len(c) == 0 || !strings.Contains(fmt.Sprint(c), "session_end") {
		t.Errorf("capped then normal: capped %v: a hard-bound stop is kept whatever follows (RG %v)", c, v["verdict"])
	}
	if v["verdict"] == "PASS" {
		t.Errorf("capped then normal: RG PASS")
	}
	v = sampleRGWith(t, sampleHost(), 4, nil, bound, normal)
	if c := capped(v); len(c) != 0 {
		t.Errorf("an earlier activity, ended before the sampler started: capped %v", c)
	}
}

// An awaited end another writer appends right after the sampler's start
// record (before the sampler reads on) is after the start, in RG's scope,
// and the end detection sees it: the sampler stops by until, not by its
// duration.
func TestSampleResourcesEndAtTheStartBoundary(t *testing.T) {
	defer func(f func(*tr.History)) { sampleStarted = f }(sampleStarted)
	sampleStarted = func(h *tr.History) {
		h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_coverage"})
		h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "session_end", Volume: "sv", Result: map[string]any{"stopped_by": "planned duration"}})
	}
	_, recs, err := sampleRun(t, sampleHost(), map[string]string{"duration_seconds": "2"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if end := sessionLast(t, recs, "resource_sampling_end"); end["stopped_by"] != "until" {
		t.Fatalf("stopped by %v: the ends written at the start boundary were skipped", end["stopped_by"])
	}
}

// Each sweep also records the blockmaster (kind master): its identity the
// holders' way (the ledger's last record of its name, its start time and
// the listener of the master's port, through proc_peak.py; never its
// name alone), its RSS, and the bytes of its authority and lifecycle
// stores on disk (the sum over their files, apparent and allocated). A
// blockmaster not running is stopped, its values null with why; a store
// listing that fails leaves the store bytes null, unread.
func TestSampleResourcesRecordsTheBlockmaster(t *testing.T) {
	node := sampleHost()
	node.ledger += "5000 900 blockmaster\n"
	node.procs["blockmaster"] = `{"pid": 5000, "start": "900", "VmRSSBytes": 50000000, "FDCount": 20, "Threads": 9, "Unread": {}, "why": "", "state": "owned"}`
	node.authority = "1000|8|512\n2000|8|512\n"
	_, recs, err := sampleRun(t, node, map[string]string{"duration_seconds": "1", "until": "-", "master": "127.0.0.1:21003"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := samples(recs, "master")
	if len(m) != 1 {
		t.Fatalf("%d master sample(s), want one a sweep: %v", len(m), m)
	}
	want := map[string]any{"name": "blockmaster", "state": "active", "pid": float64(5000), "start": "900", "rss_bytes": float64(50000000),
		"authority_apparent_bytes": float64(3000), "authority_allocated_bytes": float64(8192), "authority_files": float64(2)}
	for k, v := range want {
		if m[0][k] != v {
			t.Errorf("master %s = %v, want %v (%v)", k, m[0][k], v, m[0])
		}
	}
	found := false
	for _, c := range node.cmds {
		if strings.Contains(c, "VmHWM") && strings.Contains(c, " blockmaster ") && strings.Contains(c, "127.0.0.1:21003") {
			found = true
		}
	}
	if !found {
		t.Errorf("the blockmaster's identity was not read through the ledger and its listener: %v", node.cmds)
	}
	// Not running, and the store listing failing.
	node.procs["blockmaster"] = `{"pid": null, "start": null, "FDCount": null, "Threads": null, "Unread": {}, "why": "pid 5000 is not running", "state": "absent"}`
	node.authority = ""
	_, recs, err = sampleRun(t, node, map[string]string{"duration_seconds": "1", "until": "-", "master": "127.0.0.1:21003"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m = samples(recs, "master")
	if len(m) != 1 || m[0]["state"] != "stopped" || m[0]["rss_bytes"] != nil || m[0]["authority_apparent_bytes"] != nil {
		t.Fatalf("a stopped blockmaster, its store unread: %v", m)
	}
	if a, _ := m[0]["absent"].(map[string]any); a["rss_bytes"] == nil || a["authority_apparent_bytes"] == nil {
		t.Fatalf("each null value names why: %v", m[0]["absent"])
	}
}

// Each sweep records the host's memory beside the holders (kind host:
// MemTotal and MemAvailable of /proc/meminfo, in bytes), the overload
// judge's HOST-MEM line. A failed or unreadable read is state unread with
// both values null and why, never a zero.
func TestSampleResourcesRecordsTheHostMemory(t *testing.T) {
	node := sampleHost()
	node.meminfo = "MemTotal:       16303372 kB\nMemFree:          912344 kB\nMemAvailable:    9876540 kB\nBuffers:          123456 kB\n"
	_, recs, err := sampleRun(t, node, map[string]string{"until": "x"}, nil, func(h *tr.History, tick int) {
		if tick == 2 {
			_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "c1", Verb: "x"})
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	hs := samples(recs, "host")
	if len(hs) != 2 {
		t.Fatalf("host samples %v, want one per sweep (2)", hs)
	}
	for i, h := range hs {
		if h["state"] != "active" || h["mem_total"] != float64(16303372*1024) || h["mem_available"] != float64(9876540*1024) || h["tick"] != float64(i+1) {
			t.Fatalf("host sample %d: %v", i, h)
		}
	}
	for name, text := range map[string]string{"read fails": "", "no MemAvailable": "MemTotal: 100 kB\n", "not kB": "MemTotal: 100 MB\nMemAvailable: 50 MB\n"} {
		node := sampleHost()
		node.meminfo = text
		_, recs, err := sampleRun(t, node, map[string]string{"until": "x"}, nil, func(h *tr.History, tick int) {
			_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "c1", Verb: "x"})
		})
		if err != nil {
			t.Fatal(err)
		}
		hs := samples(recs, "host")
		if len(hs) != 1 || hs[0]["state"] != "unread" || hs[0]["mem_available"] != nil {
			t.Fatalf("%s: %v", name, hs)
		}
		absent, _ := hs[0]["absent"].(map[string]any)
		if absent["mem_available"] == nil || absent["mem_available"] == "" {
			t.Fatalf("%s: no why for the value not read: %v", name, hs[0])
		}
		if name != "no MemAvailable" && hs[0]["mem_total"] != nil {
			t.Fatalf("%s: %v", name, hs[0])
		}
	}
}

// A unit holder read as stopped (its unit may be waiting out RestartSec)
// records its unit's snapshot: one systemctl show's ActiveState, SubState,
// NRestarts and InvocationID, the ledger's last pid of the holder and that
// pid's exit status (null: no exit record). An active holder, a run whose
// holders are not units, or an answer that cannot be read records none.
func TestSampleResourcesRecordsTheUnitSnapshotOfAStoppedUnitHolder(t *testing.T) {
	const unit = "swt-0123456789ab-blockvolume-b-v01.service"
	const show = "ActiveState=activating\nSubState=auto-restart\nNRestarts=0\nInvocationID=abc\nledger_pid=4000\n"
	units := map[string]string{"holder_unit": "/w/u.service", "owner": "0123456789abcdef"}
	for name, c := range map[string]struct {
		params map[string]string
		answer string
		want   string
	}{
		"in its restart gap": {units, show + "exit=75 1700000000000000000\n",
			"map[active_state:activating exit_status:75 invocation_id:abc ledger_pid:4000 n_restarts:0 name:" + unit + " sub_state:auto-restart]"},
		"no exit record": {units, show,
			"map[active_state:activating exit_status:<nil> invocation_id:abc ledger_pid:4000 n_restarts:0 name:" + unit + " sub_state:auto-restart]"},
		"a malformed exit record": {units, show + "exit=75\n", "<nil>"},
		"no unit answer":          {units, "", "<nil>"},
		"holders not units":       {map[string]string{}, show + "exit=75 1\n", "<nil>"},
	} {
		node := sampleHost()
		if c.answer != "" {
			node.units = map[string]string{unit: c.answer}
		}
		params := map[string]string{"duration_seconds": "1", "until": "-"}
		for k, v := range c.params {
			params[k] = v
		}
		_, recs, err := sampleRun(t, node, params, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		by := map[string]map[string]any{}
		for _, s := range samples(recs, "holder") {
			by[fmt.Sprint(s["holder"])] = s
		}
		if got := fmt.Sprint(by["blockvolume-b-v01"]["unit"]); got != c.want {
			t.Errorf("%s: stopped holder unit %s, want %s", name, got, c.want)
		}
		if _, has := by["blockvolume-a-v01"]["unit"]; has {
			t.Errorf("%s: the active holder records a unit", name)
		}
	}
}

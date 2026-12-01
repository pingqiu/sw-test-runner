package v3block

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// Every function that decides an outcome, one row per cell.

func TestVolumeSetParseV3ctl(t *testing.T) {
	id := strings.Repeat("ab", 16)
	for _, c := range []struct {
		name, out string
		code      int
		want      string
	}{
		{"ok", `{"outcome":"ok","volume":"v001","layout_id":"` + id + `","call_ns":5}`, 0, "ok"},
		{"refused", `{"outcome":"refused","volume":"v001","code":"AlreadyExists"}`, 1, "refused"},
		{"unknown", `{"outcome":"unknown","volume":"v001"}`, 3, "unknown"},
		{"ok answer, nonzero exit", `{"outcome":"ok","volume":"v001","layout_id":"` + id + `"}`, 1, "unknown"},
		{"refused answer, exit 0", `{"outcome":"refused","volume":"v001"}`, 0, "unknown"},
		{"ok without a layout id", `{"outcome":"ok","volume":"v001"}`, 0, "unknown"},
		{"another volume", `{"outcome":"ok","volume":"v002","layout_id":"` + id + `"}`, 0, "unknown"},
		{"no answer", ``, 0, "unknown"},
		{"no outcome", `{"volume":"v001"}`, 0, "unknown"},
	} {
		if _, got := setParseV3ctl(c.out, c.code, "v001"); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestVolumeSetChunkOutcome(t *testing.T) {
	for _, c := range []struct {
		name, out string
		code      int
		want      string
	}{
		{"ok", `{"name":"s1"}`, 0, "ok"},
		// Refused only where the product states nothing was applied.
		{"detach aborted, retryable, applied nothing", `{"code":"detach_aborted","message":"x","retryable":true}`, 1, "refused"},
		{"usage, before the request", `{"code":"bad_request","message":"x","retryable":false}`, 2, "refused"},
		{"a HEAD write that lost its condition changed nothing", `{"code":"head_conflict","message":"layout: HEAD generation moved","retryable":true}`, 1, "refused"},
		// The product's own unknown stays unknown whatever its flag says.
		{"outcome unknown, retryable", `{"code":"outcome_unknown","message":"x","retryable":true}`, 1, "unknown"},
		{"outcome unknown, not retryable", `{"code":"outcome_unknown","message":"x","retryable":false}`, 1, "unknown"},
		// No stated "not applied": unknown, a read of the state decides.
		{"non-retryable without a guarantee", `{"code":"layout_refused","message":"x","retryable":false}`, 1, "unknown"},
		{"retryable", `{"code":"remote_unavailable","message":"x","retryable":true}`, 1, "unknown"},
		{"no body", ``, 1, "unknown"},
		{"body without a code", `{"message":"x"}`, 1, "unknown"},
	} {
		if got, _ := setChunkOutcome(c.out, c.code); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestVolumeSetWsOutcome(t *testing.T) {
	want := map[int]string{0: "ok", 1: "refused", 2: "refused", 3: "unknown", 4: "unknown", 5: "refused", 9: "unknown", -1: "unknown"}
	for code, w := range want {
		if got := setWsOutcome(code); got != w {
			t.Errorf("exit %d: %s, want %s", code, got, w)
		}
	}
}

func TestVolumeSetParseDetach(t *testing.T) {
	good := `{"volumeID":"v001","headGen":7,"headEpoch":2,"cutLSN":3,"lastWrittenLSN":3}`
	if g, err := setParseDetach(good, "sealed HEAD generation: 7\n", "v001", 2); err != nil || g != 7 {
		t.Fatalf("good detach: %d %v", g, err)
	}
	for name, c := range map[string][2]string{
		"stderr names another generation": {good, "sealed HEAD generation: 8"},
		"stderr has more":                 {good, "sealed HEAD generation: 7\nwarning"},
		"another volume":                  {strings.Replace(good, "v001", "v002", 1), "sealed HEAD generation: 7"},
		"another epoch":                   {strings.Replace(good, `"headEpoch":2`, `"headEpoch":3`, 1), "sealed HEAD generation: 7"},
		"no generation":                   {strings.Replace(good, `"headGen":7`, `"headGen":0`, 1), "sealed HEAD generation: 0"},
		"not JSON":                        {"sealed", "sealed HEAD generation: 7"},
	} {
		if _, err := setParseDetach(c[0], c[1], "v001", 2); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestShowsAck(t *testing.T) {
	out := "volume v001\nrecorded ACK: r1@2 HEAD generation 7\nlease: none\n"
	if !showsAck(out, 2, 7) {
		t.Fatal("the recorded ACK was not seen")
	}
	for _, c := range [][2]uint64{{2, 8}, {3, 7}} {
		if showsAck(out, c[0], c[1]) {
			t.Errorf("ACK r1@%d gen %d accepted from %q", c[0], c[1], out)
		}
	}
	if showsAck("recorded ACK: none\n", 2, 7) || showsAck("x recorded ACK: r1@2 HEAD generation 7", 2, 7) {
		t.Error("an ACK line that is not the line was accepted")
	}
}

func TestParseMoved(t *testing.T) {
	line := "clean move issued: volume v001 request v001-move-1: r1@2 -> r1@3 on b-v001 (sealed HEAD gen 7, remote LSN 4)\nnext: start volume v001 on b-v001\n"
	if e, err := parseMoved(line, "v001", "v001-move-1", 2, 7, 7, "b-v001"); err != nil || e != 3 {
		t.Fatalf("good move: %d %v", e, err)
	}
	// An operator write after the stop moved HEAD from 7 to 8: the move names
	// HEAD's generation at the move and is still a clean move.
	afterOpWrite := strings.Replace(line, "gen 7", "gen 8", 1)
	if e, err := parseMoved(afterOpWrite, "v001", "v001-move-1", 2, 7, 8, "b-v001"); err != nil || e != 3 {
		t.Fatalf("move after an operator write: %d %v", e, err)
	}
	for name, args := range map[string]struct {
		vol, req, target    string
		epoch, sealed, head uint64
	}{
		"another volume":             {"v002", "v001-move-1", "b-v001", 2, 7, 7},
		"another request":            {"v001", "x", "b-v001", 2, 7, 7},
		"another target":             {"v001", "v001-move-1", "a-v001", 2, 7, 7},
		"another epoch":              {"v001", "v001-move-1", "b-v001", 1, 7, 7},
		"below the sealed gen":       {"v001", "v001-move-1", "b-v001", 2, 8, 7},
		"not HEAD's gen at the move": {"v001", "v001-move-1", "b-v001", 2, 7, 8},
	} {
		if _, err := parseMoved(line, args.vol, args.req, args.epoch, args.sealed, args.head, args.target); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := parseMoved(strings.Replace(line, "r1@3", "r1@2", 1), "v001", "v001-move-1", 2, 7, 7, "b-v001"); err == nil {
		t.Error("a move to the same epoch was accepted")
	}
}

// Every shell-special character is quoted; plain words stay bare.
func TestVolumeSetShellQuote(t *testing.T) {
	for _, s := range []string{"v001|r1|0|", "a;b", "a&b", "a>b", "a<b", "(a)", "a*", "a?", "[a]", "~a", "#a", "a!b", "a b", "it's", "$x", "`x`", "a\nb"} {
		q := shellQuote(s)
		if !strings.HasPrefix(q, "'") {
			t.Errorf("%q left bare as %q", s, q)
		}
	}
	for _, s := range []string{"v001", "127.0.0.1:20013", "/root/x-y_z", "nqn.2026-11.io.seaweedfs:vs-v001", "a=b,c@d%e+f"} {
		if q := shellQuote(s); q != s {
			t.Errorf("%q quoted as %q", s, q)
		}
	}
	if q := shellQuote("it's"); q != `'it'\''s'` {
		t.Errorf("embedded quote: %q", q)
	}
}

// A write whose outcome is unknown leaves the block's earlier values or the
// attempted one, nothing else; an acknowledged write leaves only its value.
func TestUnknownWriteKeepsTheSet(t *testing.T) {
	a, b := setBlockSHA("v001|r1|0|"), setBlockSHA("v001|r2|0|")
	if got := unknownWrite(nil, a); len(got) != 2 || got[0] != zeroBlockSHA || got[1] != a {
		t.Fatalf("first write unknown: %v", got)
	}
	got := unknownWrite([]string{a}, b)
	if !setContains(got, a) || !setContains(got, b) || setContains(got, zeroBlockSHA) || len(got) != 2 {
		t.Fatalf("after an acknowledged write, an unknown one: %v", got)
	}
	if setContains(got, setBlockSHA("garbage")) {
		t.Fatal("another content is allowed")
	}
	if z := setBlockSHA(strings.Repeat("\x00", 8)); z != zeroBlockSHA {
		t.Fatalf("zeroBlockSHA %s, a zero block hashes to %s", zeroBlockSHA, z)
	}
}

func TestVolumeSetServing(t *testing.T) {
	ok := setVsStatus{VolumeID: "v001", Epoch: 2, Healthy: true, AuthorityRole: "primary", FrontendPrimaryReady: true}
	if !ok.serving("v001") {
		t.Fatal("a serving primary was not serving")
	}
	for name, st := range map[string]setVsStatus{
		"other volume": {VolumeID: "v002", Epoch: 2, Healthy: true, AuthorityRole: "primary", FrontendPrimaryReady: true},
		"unhealthy":    {VolumeID: "v001", Epoch: 2, AuthorityRole: "primary", FrontendPrimaryReady: true},
		"not primary":  {VolumeID: "v001", Epoch: 2, Healthy: true, AuthorityRole: "replica", FrontendPrimaryReady: true},
		"no frontend":  {VolumeID: "v001", Epoch: 2, Healthy: true, AuthorityRole: "primary"},
		"epoch zero":   {VolumeID: "v001", Healthy: true, AuthorityRole: "primary", FrontendPrimaryReady: true},
	} {
		if st.serving("v001") {
			t.Errorf("%s: serving", name)
		}
	}
}

func TestLatencyNearestRank(t *testing.T) {
	var d []time.Duration
	for i := 1; i <= 200; i++ {
		d = append(d, time.Duration(i)*time.Millisecond)
	}
	l := latency(d)
	if l["p50_ms"] != "100.0" || l["p99_ms"] != "198.0" || l["max_ms"] != "200.0" || l["n"] != "200" {
		t.Fatalf("latency of 1..200 ms: %v", l)
	}
	if l := latency(d[:10]); l["p99_ms"] != l["max_ms"] {
		t.Fatalf("with 10 samples p99 is the max: %v", l)
	}
	if l := latency(nil); l["n"] != "0" || l["p99_ms"] != "" {
		t.Fatalf("no samples: %v", l)
	}
}

// A volume that is not ok fails the action and is named; refused and
// unknown are never counted as ok.
func TestReportFailsOnAnyVolume(t *testing.T) {
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	act := tr.Action{SaveAs: "c", Params: map[string]string{}}
	outs := []outcome{{Volume: "v001", Result: "ok", Dur: time.Millisecond}, {Volume: "v002", Result: "unknown", Detail: "x"}, {Volume: "v003", Result: "refused", Detail: "y"}}
	res, err := report(actx, act, "op", outs)
	if err == nil || !strings.Contains(err.Error(), "v002 unknown") || !strings.Contains(err.Error(), "v003 refused") {
		t.Fatalf("error %v", err)
	}
	if res["value"] != "1" || res["failed"] != "2" || actx.Vars["c_n"] != "1" {
		t.Fatalf("result %v vars %v", res, actx.Vars)
	}
	if _, err := report(actx, act, "op", outs[:1]); err != nil {
		t.Fatalf("all ok: %v", err)
	}
}

// The spec places each volume on its first host and gives no size: the
// volume is created by the timed call, not by the spec import.
func TestClusterSpecHoldsPlacementsOnly(t *testing.T) {
	s := &vsSet{}
	for i := 1; i <= 2; i++ {
		name := []string{"", "v001", "v002"}[i]
		s.Volumes = append(s.Volumes, vsVolume{Name: name, Hosts: vsSpecHosts(20000, i, name)})
	}
	spec := vsClusterSpec(s)
	for _, want := range []string{"server_id: a-v001", "server_id: b-v001", "- id: v002", "      - server_id: a-v002"} {
		if !strings.Contains(spec, want) {
			t.Errorf("spec lacks %q:\n%s", want, spec)
		}
	}
	if strings.Contains(spec, "size_bytes") {
		t.Errorf("spec creates volumes:\n%s", spec)
	}
	if h := vsSpecHosts(20000, 2, "v002"); h[0].NVMe != "127.0.0.1:20023" || h[1].Status != "127.0.0.1:20026" {
		t.Errorf("ports %+v", h)
	}
}

func TestHostSamplerKeepsMaximaAndSampleCount(t *testing.T) {
	py, err := exec.LookPath("python")
	if err != nil {
		py, err = exec.LookPath("python3")
	}
	if err != nil {
		t.Skip("Python unavailable")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "samples.json")
	harness := `import builtins,io,os,sys,time
realopen=builtins.open; reallist=os.listdir; realexists=os.path.exists
step=0
cpurows=iter(["cpu 50 0 0 50 0", "cpu 140 0 0 60 0", "cpu 160 0 0 140 0"])
def fakeopen(path,*args,**kw):
    if path=="/proc/stat": return io.StringIO(next(cpurows))
    if path=="/proc/1/cmdline": return io.BytesIO(b"/owned/blockvolume\0")
    if path=="/proc/1/stat": return io.StringIO("1 (blockvolume) S "+" ".join(["0"]*18)+" 777 0")
    if path=="/proc/1/status": return io.StringIO("VmRSS: %d kB\n"%(2048 if step==1 else 1024))
    return realopen(path,*args,**kw)
def listing(path):
    if path=="/proc": raise AssertionError("the sampler listed /proc")
    if path=="/proc/1/fd": return list(range(10 if step==1 else 4))
    return reallist(path)
def sleep(n):
    global step
    assert 0<=n<=1
    step+=1
builtins.open=fakeopen; os.listdir=listing; time.sleep=sleep
time.monotonic=lambda: float(step)
os.path.exists=lambda p: step>=2 if p==sys.argv[3] else realexists(p)
`
	path := filepath.Join(dir, "sampler.py")
	if err := os.WriteFile(path, []byte(harness+hostSampler), 0600); err != nil {
		t.Fatal(err)
	}
	if b, err := samplerRun(t, py, path, out); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Samples  float64 `json:"samples"`
		RSS      float64 `json:"rss_mib"`
		FDs      float64 `json:"open_fds"`
		CPU      float64 `json:"cpu_busy_pct"`
		Gap      float64 `json:"max_gap_s"`
		Complete bool    `json:"complete"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Samples != 2 || got.RSS != 2 || got.FDs != 10 || got.CPU != 90 || got.Gap != 1 || !got.Complete {
		t.Fatalf("maxima/count: %s", b)
	}
	if _, err := os.Stat(out + ".done"); err != nil {
		t.Fatal("sampler did not settle", err)
	}
}

func TestHostPeakCoverageRefusesGapsAndIncompleteWindow(t *testing.T) {
	good := hostPeak{Samples: 10, Elapsed: 10, MaxGap: 1.02, Complete: true, RSS: 20, FDs: 30, CPU: 60}
	if !good.valid() {
		t.Fatal("normal fixed-tick sample refused")
	}
	for _, bad := range []hostPeak{
		{Samples: 10, Elapsed: 10, MaxGap: 2.001, Complete: true},
		{Samples: 2, Elapsed: 10, MaxGap: 1, Complete: true},
		{Samples: 10, Elapsed: 10, MaxGap: 1, Complete: false},
		{Samples: 0, Elapsed: 10, MaxGap: 1, Complete: true},
	} {
		if bad.valid() {
			t.Fatalf("partial peak accepted: %+v", bad)
		}
	}
}

func TestHostAbsenceSweepFindsUnrecordedResources(t *testing.T) {
	py, err := exec.LookPath("python")
	if err != nil {
		py, err = exec.LookPath("python3")
	}
	if err != nil {
		t.Skip("Python unavailable")
	}
	for _, c := range []struct {
		name, binary, nqn string
		clean             bool
	}{
		{"foreign", "/foreign/blockvolume", "nqn:foreign", true},
		{"unrecorded-pid", "/owned/blockvolume", "nqn:foreign", false},
		{"unrecorded-subsystem", "/foreign/blockvolume", "nqn:owned-new-volume", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			harness := fmt.Sprintf(`import io,os,builtins,glob
os.listdir=lambda p:["313"]
glob.glob=lambda p:["/fake/nqn"]
def fakeopen(p,*a,**kw):
    if p=="/fake/nqn": return io.StringIO(%q)
    return io.BytesIO(%q.encode()+b"\0")
builtins.open=fakeopen
`, c.nqn, c.binary)
			p := filepath.Join(t.TempDir(), "sweep.py")
			if err := os.WriteFile(p, []byte(harness+hostAbsenceSweep), 0600); err != nil {
				t.Fatal(err)
			}
			b, e := exec.Command(py, p, "/owned/blockvolume", "nqn:owned-").CombinedOutput()
			if (e == nil) != c.clean {
				t.Fatalf("clean=%v result=%v %s", c.clean, e, b)
			}
		})
	}
}

// A snapshot delete through the holder that answers head_conflict (its HEAD write lost to the volume's own writer;
// nothing was written) is sent again, each attempt recorded: a later ok is ok; head_conflict on every one of the
// 1 + headConflictRetries attempts is refused (FAIL), never unknown or ok; any other answer ends the retries.
func TestSnapshotDeleteRetriesHeadConflict(t *testing.T) {
	nl := string(rune(10))
	conflict := fakeAnswer{out: `{"code":"head_conflict","message":"layout: HEAD generation moved","retryable":true}` + nl + "409"}
	deleted := fakeAnswer{out: `{"volumeID":"v1","name":"s1","state":"deleted"}` + nl + "200"}
	unknown := fakeAnswer{out: `{"code":"outcome_unknown","message":"x","retryable":true}` + nl + "503"}
	vol := func() *vsVolume { return &vsVolume{Name: "v1", Hosts: [2]setVsHost{{Status: "127.0.0.1:1"}}} }
	calls := func(n *fakeNode) int {
		c := 0
		for _, x := range n.calls {
			if strings.Contains(x, "/chunk/snapshot/delete") {
				c++
			}
		}
		return c
	}
	s := &vsSet{}
	ctx := context.Background()

	n := (&fakeNode{}).on("/chunk/snapshot/delete", conflict, deleted)
	v := vol()
	o := s.deleteRetrying(ctx, n, v, "s1", time.Millisecond)
	if o.Result != "ok" || !v.Deleted["s1"] || calls(n) != 2 || !strings.Contains(o.Detail, "attempts: head_conflict, ok") {
		t.Fatalf("head_conflict then ok: %+v deleted=%v calls=%d", o, v.Deleted["s1"], calls(n))
	}

	n = (&fakeNode{}).on("/chunk/snapshot/delete", conflict)
	v = vol()
	o = s.deleteRetrying(ctx, n, v, "s1", time.Millisecond)
	if o.Result != "refused" || v.Deleted["s1"] || calls(n) != 6 || !strings.Contains(o.Detail, "head_conflict on all 6 attempts") {
		t.Fatalf("head_conflict x6: %+v deleted=%v calls=%d", o, v.Deleted["s1"], calls(n))
	}

	n = (&fakeNode{}).on("/chunk/snapshot/delete", conflict, unknown)
	v = vol()
	o = s.deleteRetrying(ctx, n, v, "s1", time.Millisecond)
	if o.Result != "unknown" || calls(n) != 2 || !strings.Contains(o.Detail, "attempts: head_conflict, outcome_unknown") {
		t.Fatalf("head_conflict then outcome_unknown: %+v calls=%d", o, calls(n))
	}

	n = (&fakeNode{}).on("/chunk/snapshot/delete", deleted)
	v = vol()
	if o = s.deleteRetrying(ctx, n, v, "s1", time.Millisecond); o.Result != "ok" || calls(n) != 1 || strings.Contains(o.Detail, "attempts:") {
		t.Fatalf("a first ok: %+v calls=%d", o, calls(n))
	}
}

// The sampler records each tick gap above 1.5 s with its wall time (so a gap can be placed in the run's phases), scans
// /proc for the holders only every 5th tick or when a cached one has gone, and records its priority or why not.
func TestHostSamplerRecordsGapsAndCachesPids(t *testing.T) {
	py, err := exec.LookPath("python")
	if err != nil {
		py, err = exec.LookPath("python3")
	}
	if err != nil {
		t.Skip("Python unavailable")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "samples.json")
	harness := `import atexit,builtins,io,os,sys,time
realopen=builtins.open; reallist=os.listdir; realexists=os.path.exists
step=0; scans=[0]
clock=[0.0,1.0,4.0,5.0,6.0,7.0,8.0]
def fakeopen(path,*args,**kw):
    if path=="/proc/stat": return io.StringIO("cpu %d 0 0 %d 0"%(100*(step+1),50*(step+1)))
    if path==sys.argv[4]:
        scans[0]+=1; return io.StringIO("1 777\n")
    if path=="/proc/1/cmdline": return io.BytesIO(b"/owned/blockvolume\0")
    if path=="/proc/1/stat":
        if step==3: raise OSError("vanished")
        return io.StringIO("1 (blockvolume) S "+" ".join(["0"]*18)+" 777 0")
    if path=="/proc/1/status":
        if step==3: raise OSError("vanished")
        return io.StringIO("VmRSS: 1024 kB\n")
    return realopen(path,*args,**kw)
def listing(path):
    if path=="/proc": raise AssertionError("the sampler listed /proc")
    if path=="/proc/1/fd": return [0,1,2]
    return reallist(path)
def sleep(n):
    global step
    step+=1
builtins.open=fakeopen; os.listdir=listing; time.sleep=sleep
time.monotonic=lambda: clock[step]
time.time=lambda: 1000.0+clock[step]
os.path.exists=lambda p: step>=5 if p==sys.argv[3] else realexists(p)
atexit.register(lambda: realopen(sys.argv[2]+".scans","w").write(str(scans[0])))
`
	path := filepath.Join(dir, "sampler.py")
	if err := os.WriteFile(path, []byte(harness+hostSampler), 0600); err != nil {
		t.Fatal(err)
	}
	if b, err := samplerRun(t, py, path, out); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got hostPeak
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Gaps) != 1 || got.Gaps[0][1] != 3 || got.Gaps[0][0] != 1004 || got.MaxGap != 3 {
		t.Fatalf("gaps: %s", b)
	}
	if got.Nice == nil && got.NiceError == "" {
		t.Fatalf("neither the priority nor why not was recorded: %s", b)
	}
	scans, err := os.ReadFile(out + ".scans")
	if err != nil || strings.TrimSpace(string(scans)) != "2" {
		t.Fatalf("/proc scans over 5 ticks: %q (want 2: the first tick, then the vanished holder) %v", scans, err)
	}
	if got.valid() {
		t.Fatal("a 3 s gap was accepted")
	}
}

// samplerRun runs a sampler harness with a deadline, so a sampler regression cannot consume the package timeout.
func samplerRun(t *testing.T, py, path, out string, env ...string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := os.Stat(out + ".holders"); os.IsNotExist(err) {
		if err := os.WriteFile(out+".holders", []byte("1 777\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := exec.CommandContext(ctx, py, path, "/owned/blockvolume", out, out+".stop", out+".holders")
	c.Env = append(os.Environ(), env...)
	return c.CombinedOutput()
}

// samplerHarness runs the sampler over a faked /proc and clock (harness code before the sampler) and returns its
// peak report.
func samplerHarness(t *testing.T, harness string, env ...string) hostPeak {
	t.Helper()
	py, err := exec.LookPath("python")
	if err != nil {
		py, err = exec.LookPath("python3")
	}
	if err != nil {
		t.Skip("Python unavailable")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "samples.json")
	path := filepath.Join(dir, "sampler.py")
	if err := os.WriteFile(path, []byte(harness+hostSampler), 0600); err != nil {
		t.Fatal(err)
	}
	if b, err := samplerRun(t, py, path, out, env...); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got hostPeak
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return got
}

// A cached holder whose pid now names another process (another start time and command) while its status and fd stay
// readable is never credited: its measurements are dropped, the tick rescans, and a tick that finds no holder is
// counted, not a silent zero.
func TestHostSamplerCreditsOnlyTheCachedHolder(t *testing.T) {
	got := samplerHarness(t, `import builtins,io,os,sys,time
realopen=builtins.open; reallist=os.listdir; realexists=os.path.exists
step=0
def fakeopen(path,*args,**kw):
    if path=="/proc/stat": return io.StringIO("cpu %d 0 0 %d 0"%(100*(step+1),50*(step+1)))
    replaced=step>=3
    if path=="/proc/1/cmdline": return io.BytesIO(b"/other/process\0" if replaced else b"/owned/blockvolume\0")
    if path=="/proc/1/stat": return io.StringIO("1 (x) S "+" ".join(["0"]*18)+(" 999 0" if replaced else " 777 0"))
    if path=="/proc/1/status": return io.StringIO("VmRSS: %d kB\n"%(9999999 if replaced else 1024))
    return realopen(path,*args,**kw)
def listing(path):
    if path=="/proc": raise AssertionError("the sampler listed /proc")
    if path=="/proc/1/fd": return list(range(900 if step>=3 else 3))
    return reallist(path)
def sleep(n):
    global step
    step+=1
builtins.open=fakeopen; os.listdir=listing; time.sleep=sleep
time.monotonic=lambda: float(step)
os.path.exists=lambda p: step>=5 if p==sys.argv[3] else realexists(p)
`)
	if got.RSS != 1 || got.FDs != 3 {
		t.Fatalf("a replaced pid's measurements were credited: rss %v MiB, fds %d", got.RSS, got.FDs)
	}
	if got.Rescans < 1 || got.EmptyTicks < 1 {
		t.Fatalf("the replacement was not rescanned or the empty ticks not counted: %+v", got)
	}
}

// The priority is set to nice -5 absolute, whatever the sampler inherited (10 or -5), and read back.
func TestHostSamplerSetsAnAbsolutePriority(t *testing.T) {
	harness := `import builtins,io,os,sys,time
realopen=builtins.open; realexists=os.path.exists
step=0
level=[int(os.environ["START_NICE"])]
def nice(inc):
    level[0]+=inc
    return level[0]
os.nice=nice
def fakeopen(path,*args,**kw):
    if path=="/proc/stat": return io.StringIO("cpu %d 0 0 %d 0"%(100*(step+1),50*(step+1)))
    return realopen(path,*args,**kw)
def listing(path):
    return []
def sleep(n):
    global step
    step+=1
builtins.open=fakeopen; os.listdir=listing; time.sleep=sleep
time.monotonic=lambda: float(step)
os.path.exists=lambda p: step>=2 if p==sys.argv[3] else realexists(p)
`
	for _, start := range []string{"10", "-5", "0"} {
		got := samplerHarness(t, harness, "START_NICE="+start)
		if got.Nice == nil || *got.Nice != -5 {
			t.Fatalf("inherited nice %s: recorded %v (%s), want -5", start, got.Nice, got.NiceError)
		}
	}
}

// A pid replaced between its command match and its start-time read is not admitted: the match is bracketed by two
// start-time reads that must name the same process, so a foreign process is never credited as a holder.
func TestHostSamplerBracketsTheHolderMatch(t *testing.T) {
	got := samplerHarness(t, `import builtins,io,os,sys,time
realopen=builtins.open; reallist=os.listdir; realexists=os.path.exists
step=0; reads=[0]
def holder():
    reads[0]+=1
    return reads[0]<=1
def fakeopen(path,*args,**kw):
    if path=="/proc/stat": return io.StringIO("cpu %d 0 0 %d 0"%(100*(step+1),50*(step+1)))
    if path=="/proc/1/cmdline": return io.BytesIO(b"/owned/blockvolume\0" if holder() else b"/other/process\0")
    if path=="/proc/1/stat": return io.StringIO("1 (x) S "+" ".join(["0"]*18)+(" 777 0" if holder() else " 999 0"))
    if path=="/proc/1/status": return io.StringIO("VmRSS: 9999999 kB\n")
    return realopen(path,*args,**kw)
def listing(path):
    if path=="/proc": raise AssertionError("the sampler listed /proc")
    if path=="/proc/1/fd": return list(range(900))
    return reallist(path)
def sleep(n):
    global step
    step+=1
builtins.open=fakeopen; os.listdir=listing; time.sleep=sleep
time.monotonic=lambda: float(step)
os.path.exists=lambda p: step>=3 if p==sys.argv[3] else realexists(p)
`)
	if got.RSS != 0 || got.FDs != 0 {
		t.Fatalf("a process replaced between its match and its start read was credited: rss %v MiB, fds %d", got.RSS, got.FDs)
	}
	if got.EmptyTicks < 1 {
		t.Fatalf("no holder admitted, but no empty tick counted: %+v", got)
	}
}

// A rescan whose fresh holder cannot be read either is an incomplete tick, counted, never a silent complete sample.
func TestHostSamplerCountsAnIncompleteResample(t *testing.T) {
	got := samplerHarness(t, `import builtins,io,os,sys,time
realopen=builtins.open; reallist=os.listdir; realexists=os.path.exists
step=0
def stat(start): return io.StringIO("1 (x) S "+" ".join(["0"]*18)+" "+start+" 0")
def fakeopen(path,*args,**kw):
    if path=="/proc/stat": return io.StringIO("cpu %d 0 0 %d 0"%(100*(step+1),50*(step+1)))
    if path==sys.argv[4]: return io.StringIO("1 777\n2 555\n" if step>=2 else "1 777\n")
    if path=="/proc/1/cmdline": return io.BytesIO(b"/other/process\0" if step>=2 else b"/owned/blockvolume\0")
    if path=="/proc/1/stat": return stat("999" if step>=2 else "777")
    if path=="/proc/1/status": return io.StringIO("VmRSS: 1024 kB\n")
    if path=="/proc/2/cmdline": return io.BytesIO(b"/owned/blockvolume\0")
    if path=="/proc/2/stat": return stat("555")
    if path=="/proc/2/status":
        if step==2: raise OSError("unreadable")
        return io.StringIO("VmRSS: 2048 kB\n")
    return realopen(path,*args,**kw)
def listing(path):
    if path=="/proc": raise AssertionError("the sampler listed /proc")
    if path in ("/proc/1/fd","/proc/2/fd"): return [0,1,2]
    return reallist(path)
def sleep(n):
    global step
    step+=1
builtins.open=fakeopen; os.listdir=listing; time.sleep=sleep
time.monotonic=lambda: float(step)
os.path.exists=lambda p: step>=4 if p==sys.argv[3] else realexists(p)
`)
	if got.IncompleteTicks < 1 || got.Rescans < 1 {
		t.Fatalf("a failed resample was not counted as incomplete: %+v", got)
	}
	if got.RSS != 2 {
		t.Fatalf("the fresh holder was not credited once readable: %+v", got)
	}
}

// The sampler's holders are the pids the runner listed, never a /proc scan: a listed pid that now names another
// process is not credited, a holder listed later is picked up, and an unreadable list is counted (the last list kept).
func TestHostSamplerReadsOnlyTheListedHolders(t *testing.T) {
	got := samplerHarness(t, `import builtins,io,os,sys,time
realopen=builtins.open; reallist=os.listdir; realexists=os.path.exists
step=0
def stat(start): return io.StringIO("1 (x) S "+" ".join(["0"]*18)+" "+start+" 0")
def fakeopen(path,*args,**kw):
    if path=="/proc/stat": return io.StringIO("cpu %d 0 0 %d 0"%(100*(step+1),50*(step+1)))
    if path==sys.argv[4]:
        if step==6: raise OSError("unreadable list")
        return io.StringIO("1 100\n7 700\n9 900\n" if step>=5 else "1 100\n7 700\n")
    if path in ("/proc/1/cmdline","/proc/9/cmdline"): return io.BytesIO(b"/owned/blockvolume\0")
    if path=="/proc/7/cmdline": return io.BytesIO(b"/other/process\0")
    if path=="/proc/1/stat": return stat("100")
    if path=="/proc/7/stat": return stat("700")
    if path=="/proc/9/stat": return stat("900")
    if path=="/proc/1/status": return io.StringIO("VmRSS: 1024 kB\n")
    if path=="/proc/7/status": return io.StringIO("VmRSS: 9999999 kB\n")
    if path=="/proc/9/status": return io.StringIO("VmRSS: 2048 kB\n")
    return realopen(path,*args,**kw)
def listing(path):
    if path=="/proc": raise AssertionError("the sampler listed /proc")
    if path in ("/proc/1/fd","/proc/7/fd","/proc/9/fd"): return [0,1]
    return reallist(path)
def sleep(n):
    global step
    step+=1
builtins.open=fakeopen; os.listdir=listing; time.sleep=sleep
time.monotonic=lambda: float(step)
os.path.exists=lambda p: step>=12 if p==sys.argv[3] else realexists(p)
`)
	if got.RSS != 3 || got.FDs != 4 {
		t.Fatalf("holders credited: rss %v MiB fds %d (want 1+2 MiB and 2+2 fds: pids 1 and 9, never 7)", got.RSS, got.FDs)
	}
	if got.ListErrors < 1 {
		t.Fatalf("an unreadable holders list was not counted: %+v", got)
	}
}

// A started holder the host sampler cannot list fails its start: the sampling must not run silently short.
func TestAttachFailsWhenTheHolderCannotBeListed(t *testing.T) {
	s := &vsSet{Bin: "/b", Root: "/w/vol"}
	v := &vsVolume{Name: "v001", LayoutID: "0011223344556677", Hosts: [2]setVsHost{{Server: "a-v001", Status: "127.0.0.1:1"}}}
	n := (&fakeNode{}).on("mkdir -p", ok("")).on("setsid", ok("4242 123456\n")).on("holders.pids", fakeAnswer{code: 1})
	o := s.attach(context.Background(), n, v, 0, time.Second)
	if o.Result != "unknown" || !strings.Contains(o.Detail, "could not be registered") || !n.issued("echo 4242 123456 >> /w/vol/holders.pids") {
		t.Fatalf("outcome %+v calls %v", o, n.calls)
	}
}

// roundAnswer is vsblocks' answer for v's round: "LBA SHA256" per block.
func roundAnswer(v *vsVolume, round string, blocks uint64) string {
	var b strings.Builder
	for _, lba := range lbas(blocks) {
		fmt.Fprintf(&b, "%d %s\n", lba, setBlockSHA(setBlockTag(v.Name, round, lba)))
	}
	return b.String()
}

// A round's blocks of one volume are written by ONE writer process (vsblocks), not a shell pipeline per block (an
// interpreter, tee, sha256sum and dd each), and each block it answers for is credited with its expected sum.
func TestWriteRoundIsOneWriterProcessPerVolume(t *testing.T) {
	s := &vsSet{Bin: "/b", Blocks: 16384}
	v := &vsVolume{Name: "v001", NQN: "nqn.x"}
	n := (&fakeNode{}).on("/sys/class/nvme", ok("nvme1n1\n")).on("/b/vsblocks", ok(roundAnswer(v, "r1", s.Blocks)))
	o := s.writeRound(context.Background(), n, v, "r1")
	writers, pipelines := 0, 0
	for _, c := range n.calls {
		if strings.Contains(c, "/b/vsblocks") {
			writers++
		}
		if strings.Contains(c, "python3") || strings.Contains(c, "dd of=") {
			pipelines++
		}
	}
	if o.Result != "ok" || writers != 1 || pipelines != 0 {
		t.Fatalf("outcome %+v; writer processes %d, shell pipelines %d: %v", o, writers, pipelines, n.calls)
	}
	for _, lba := range lbas(s.Blocks) {
		want := setBlockSHA(setBlockTag(v.Name, "r1", lba))
		if got := v.Expect[strconv.FormatUint(lba, 10)]; len(got) != 1 || got[0] != want {
			t.Fatalf("lba %d expects %v, want [%s]", lba, got, want)
		}
	}
}

// vsblocks itself: each LBA=TAG block is TAG repeated to 4096 bytes at LBA x 4096, and its answer is that block's sum.
func TestVsblocksWritesTheTaggedBlocks(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go unavailable")
	}
	dev := filepath.Join(t.TempDir(), "dev")
	if err := os.WriteFile(dev, make([]byte, 16*4096), 0o644); err != nil {
		t.Fatal(err)
	}
	tags := map[uint64]string{0: setBlockTag("v1", "r1", 0), 7: setBlockTag("v1", "r1", 7), 15: setBlockTag("v1", "r1", 15)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, goBin, "run", "vsblocks/main.go", "-direct=false", "-dev", dev,
		"0="+tags[0], "7="+tags[7], "15="+tags[15]).Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	nl := string(rune(10))
	want := fmt.Sprintf("0 %s%s7 %s%s15 %s%s", setBlockSHA(tags[0]), nl, setBlockSHA(tags[7]), nl, setBlockSHA(tags[15]), nl)
	if string(out) != want {
		t.Fatalf("answer %q, want %q", out, want)
	}
	b, err := os.ReadFile(dev)
	if err != nil {
		t.Fatal(err)
	}
	for lba, tag := range tags {
		blk := b[lba*4096 : (lba+1)*4096]
		if !strings.HasPrefix(string(blk), tag+tag) || setBlockSHA(tag) != fmt.Sprintf("%x", sha256.Sum256(blk)) {
			t.Fatalf("lba %d does not hold its tagged block", lba)
		}
	}
	if b[4096] != 0 {
		t.Fatal("an unnamed block was written")
	}
}

// One writer process writes the whole round, so a missing answer proves nothing about the blocks after it: the writer
// may have written them before its answer was lost or cut. Each block is judged on its own receipt: its sum credits
// it, a wrong sum or no receipt makes it unknown (old or new); only an explicit "LBA ERROR" line proves the blocks
// after it were not attempted (they keep what they held).
func TestWriteRoundJudgesEachBlockOnItsOwnReceipt(t *testing.T) {
	s := &vsSet{Bin: "/b", Blocks: 16384}
	ls := lbas(s.Blocks)
	nl := string(rune(10))
	sum := func(v *vsVolume, lba uint64) string { return setBlockSHA(setBlockTag(v.Name, "r2", lba)) }
	line := func(v *vsVolume, lba uint64) string { return fmt.Sprintf("%d %s%s", lba, sum(v, lba), nl) }
	type state int
	const (
		isNew state = iota
		isUnknown
		isOld
	)
	for name, c := range map[string]struct {
		answer func(v *vsVolume) fakeAnswer
		want   [3]state
	}{
		"an error on the second block": {func(v *vsVolume) fakeAnswer {
			return fakeAnswer{out: line(v, ls[0]) + fmt.Sprintf("%d ERROR write: input/output error%s", ls[1], nl), code: 1}
		}, [3]state{isNew, isUnknown, isOld}},
		"no answer at all": {func(v *vsVolume) fakeAnswer { return fakeAnswer{code: 137} }, [3]state{isUnknown, isUnknown, isUnknown}},
		"the answer cut after the first block": {func(v *vsVolume) fakeAnswer {
			return fakeAnswer{out: line(v, ls[0]), code: 255}
		}, [3]state{isNew, isUnknown, isUnknown}},
		"a wrong sum on the second block, right ones after": {func(v *vsVolume) fakeAnswer {
			return fakeAnswer{out: line(v, ls[0]) + fmt.Sprintf("%d %s%s", ls[1], strings.Repeat("0", 64), nl) + line(v, ls[2])}
		}, [3]state{isNew, isUnknown, isNew}},
	} {
		t.Run(name, func(t *testing.T) {
			v := &vsVolume{Name: "v002", NQN: "nqn.y", Expect: map[string][]string{}}
			for _, lba := range ls {
				v.Expect[strconv.FormatUint(lba, 10)] = []string{"old"}
			}
			n := (&fakeNode{}).on("/sys/class/nvme", ok("nvme1n1\n")).on("/b/vsblocks", c.answer(v))
			if o := s.writeRound(context.Background(), n, v, "r2"); o.Result != "unknown" {
				t.Fatalf("outcome %+v", o)
			}
			for i, lba := range ls {
				got := v.Expect[strconv.FormatUint(lba, 10)]
				switch c.want[i] {
				case isNew:
					if len(got) != 1 || got[0] != sum(v, lba) {
						t.Errorf("block %d should be credited: %v", i, got)
					}
				case isUnknown:
					if len(got) != 2 || !setContains(got, "old") || !setContains(got, sum(v, lba)) {
						t.Errorf("block %d should be unknown (old or new): %v", i, got)
					}
				case isOld:
					if len(got) != 1 || got[0] != "old" {
						t.Errorf("block %d was not attempted and should keep its value: %v", i, got)
					}
				}
			}
		})
	}
}

// A registered holder is its pid AND the start time its launch read: a later process on the same pid, even of the
// same binary, is never credited. A registry line without its start is malformed,
// counted as a list error, and admits nothing.
func TestHostSamplerAdmitsOnlyTheRegisteredStart(t *testing.T) {
	got := samplerHarness(t, `import builtins,io,os,sys,time
realopen=builtins.open; reallist=os.listdir; realexists=os.path.exists
step=0
def stat(start): return io.StringIO("1 (x) S "+" ".join(["0"]*18)+" "+start+" 0")
def fakeopen(path,*args,**kw):
    if path=="/proc/stat": return io.StringIO("cpu %d 0 0 %d 0"%(100*(step+1),50*(step+1)))
    if path==sys.argv[4]: return io.StringIO("1 777\n2\n")
    if path in ("/proc/1/cmdline","/proc/2/cmdline"): return io.BytesIO(b"/owned/blockvolume\0")
    if path=="/proc/1/stat": return stat("900" if step>=3 else "777")
    if path=="/proc/1/status": return io.StringIO("VmRSS: %d kB\n"%(9999999 if step>=3 else 1024))
    if path=="/proc/2/stat": return stat("555")
    if path=="/proc/2/status": return io.StringIO("VmRSS: 4096 kB\n")
    return realopen(path,*args,**kw)
def listing(path):
    if path=="/proc": raise AssertionError("the sampler listed /proc")
    if path in ("/proc/1/fd","/proc/2/fd"): return [0,1]
    return reallist(path)
def sleep(n):
    global step
    step+=1
builtins.open=fakeopen; os.listdir=listing; time.sleep=sleep
time.monotonic=lambda: float(step)
os.path.exists=lambda p: step>=8 if p==sys.argv[3] else realexists(p)
`)
	if got.RSS != 1 {
		t.Fatalf("credited rss %v MiB: want only the registered holder before its pid was reused (1 MiB)", got.RSS)
	}
	if got.ListErrors < 1 {
		t.Fatalf("a registry line without its start time was not counted: %+v", got)
	}
}

// A holder registry the sampler could not read leaves the holder coverage unknown: the public result says how many
// reads failed and never calls the maxima complete.
func TestHostResultCountsListErrorsAsIncomplete(t *testing.T) {
	res := hostResult(hostPeak{Samples: 7, MaxGap: 1, Elapsed: 7, Complete: true, ListErrors: 1})
	if res["list_errors"] != "1" || res["holder_maxima_complete"] != "false" {
		t.Fatalf("list_errors=%q holder_maxima_complete=%q: want 1 and false", res["list_errors"], res["holder_maxima_complete"])
	}
	if hostResult(hostPeak{Samples: 7, MaxGap: 1, Elapsed: 7, Complete: true})["holder_maxima_complete"] != "true" {
		t.Fatal("a clean run is not complete")
	}
}

// The sampler starts with an existing (possibly empty) registry, so the time before the first attach is not a list
// error.
func TestHostSamplerStartCreatesTheRegistry(t *testing.T) {
	s := &vsSet{Bin: "/b", Root: "/w/vol"}
	cmd := hostSamplerStartCmd(s, "/w/vol/host-samples.json", "/w/vol/host-samples.json.stop", "")
	touch, launch := strings.Index(cmd, "touch "+shellQuote(s.holdersFile())), strings.Index(cmd, "setsid python3")
	if touch < 0 || launch < 0 || touch > launch {
		t.Fatalf("the start command does not create the registry before the sampler: %s", cmd)
	}
}

// attach registers exactly the identity the launch itself reported, "PID START": a holder that exits early and whose
// pid is reused before any later read can never be registered as the replacement. A launch that reports no start time
// fails the start like a failed registration.
func TestAttachRegistersTheLaunchedIdentity(t *testing.T) {
	s := &vsSet{Bin: "/b", Root: "/w/vol"}
	v := &vsVolume{Name: "v001", LayoutID: "0011223344556677", Hosts: [2]setVsHost{{Server: "a-v001", Status: "127.0.0.1:1"}}}
	// a later read of pid 4242 would find a reused process (start 999999): it must not be what is registered
	n := (&fakeNode{}).on("mkdir -p", ok("")).on("setsid", ok("4242 123456\n")).on("/proc/4242/stat", ok("999999\n")).on("holders.pids", fakeAnswer{code: 1})
	s.attach(context.Background(), n, v, 0, time.Second)
	if !n.issued("echo 4242 123456 >> /w/vol/holders.pids") {
		t.Fatalf("the launch's own identity was not registered: %v", n.calls)
	}
	for _, c := range n.calls {
		if strings.Contains(c, "/proc/4242/stat") {
			t.Fatalf("the start time was read again after the launch: %q", c)
		}
	}
	n2 := (&fakeNode{}).on("mkdir -p", ok("")).on("setsid", ok("4242\n"))
	if o := s.attach(context.Background(), n2, v, 0, time.Second); o.Result != "unknown" || !strings.Contains(o.Detail, "identity") {
		t.Fatalf("a launch without its start time: %+v, want unknown naming the identity", o)
	}
}

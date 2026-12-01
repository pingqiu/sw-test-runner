package v3block

import (
	"context"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/pingqiu/sw-test-runner/infra"
)

// cpuHarness fakes a host with holders 1 (listed from the start) and 9 (listed from step 5, with 1000 jiffies spent
// before it was ever sampled), and a runner pid 50 whose utime and cutime grow every step; runnerArg is the sampler's
// 5th argument ("" = the runner is not on this host), and from step lostAt on pid 50 is another process.
func cpuHarness(runnerArg string, lostAt int) string {
	return `import builtins,io,os,sys,time
sys.argv.append("` + runnerArg + `")
os.sysconf=lambda n: 100
realopen=builtins.open; reallist=os.listdir; realexists=os.path.exists
step=0
def stat(start,u,c=0): return io.StringIO("1 (x) S "+" ".join(["0"]*10)+" %d 0 %d 0 "%(u,c)+" ".join(["0"]*4)+" "+start+" 0")
def fakeopen(path,*args,**kw):
    if path=="/proc/stat": return io.StringIO("cpu %d 0 0 %d 0"%(100*(step+1),50*(step+1)))
    if path==sys.argv[4]: return io.StringIO("1 100\n9 900\n" if step>=5 else "1 100\n")
    if path in ("/proc/1/cmdline","/proc/9/cmdline"): return io.BytesIO(b"/owned/blockvolume\0")
    if path=="/proc/1/stat": return stat("100",10*step)
    if path=="/proc/9/stat": return stat("900",1000+5*step)
    if path=="/proc/50/stat": return stat("500" if step<` + strconv.Itoa(lostAt) + ` else "501",20*step,30*step)
    if path in ("/proc/1/status","/proc/9/status"): return io.StringIO("VmRSS: 1024 kB\n")
    return realopen(path,*args,**kw)
def listing(path):
    if path=="/proc": raise AssertionError("the sampler listed /proc")
    if path in ("/proc/1/fd","/proc/9/fd"): return [0,1]
    return reallist(path)
def sleep(n):
    global step
    step+=1
builtins.open=fakeopen; os.listdir=listing; time.sleep=sleep
time.monotonic=lambda: float(step)
os.path.exists=lambda p: step>=12 if p==sys.argv[3] else realexists(p)
`
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

// The sampler attributes the host's CPU: busy and capacity from /proc/stat; the holders' own time only while sampled
// (holder 9's 1000 earlier jiffies are not credited); the runner tree's time (its own plus its reaped children's)
// while the pid stays the runner; none when the runner is not on the host.
func TestHostSamplerAttributesCPU(t *testing.T) {
	got := samplerHarness(t, cpuHarness("50", 99))
	// 12 ticks of 100 busy / 150 total jiffies; holder 1: 11 deltas of 10, holder 9: 6 deltas of 5 (first sampled at
	// step 6); runner: (20+30) x 12 since the start
	if !near(got.BusyCPU, 12) || !near(got.CapacityCPU, 18) || !near(got.HoldersCPU, 1.4) {
		t.Fatalf("busy %v capacity %v holders %v (want 12, 18, 1.4)", got.BusyCPU, got.CapacityCPU, got.HoldersCPU)
	}
	if got.RunnerCPU == nil || !near(*got.RunnerCPU, 6) || got.RunnerLost {
		t.Fatalf("runner %v lost %v (want 6, not lost)", got.RunnerCPU, got.RunnerLost)
	}
	if got.SamplerCPU < 0 {
		t.Fatalf("sampler CPU %v", got.SamplerCPU)
	}
	lost := samplerHarness(t, cpuHarness("50", 6))
	if lost.RunnerCPU == nil || !near(*lost.RunnerCPU, 2.5) || !lost.RunnerLost {
		t.Fatalf("a runner pid reused at step 6: runner %v lost %v (want the last value 2.5, lost)", lost.RunnerCPU, lost.RunnerLost)
	}
	none := samplerHarness(t, cpuHarness("", 99))
	if none.RunnerCPU != nil || none.RunnerLost || !near(none.HoldersCPU, 1.4) {
		t.Fatalf("no runner on the host: runner %v lost %v holders %v", none.RunnerCPU, none.RunnerLost, none.HoldersCPU)
	}
}

// The report splits busy time into holders, runner, sampler and other; an absent runner is named, not zero.
func TestHostAttributionReport(t *testing.T) {
	r := 3.0
	got := hostPeak{BusyCPU: 10, CapacityCPU: 40, HoldersCPU: 4, RunnerCPU: &r, SamplerCPU: 0.5}.attribution()
	if got["other_cpu_s"] != "2.50" || got["runner_cpu_s"] != "3.00" || got["holders_share_pct"] != "40.0" {
		t.Fatalf("%v", got)
	}
	got = hostPeak{BusyCPU: 10, HoldersCPU: 4}.attribution()
	if got["other_cpu_s"] != "6.00" || !strings.HasPrefix(got["runner_cpu_s"], "absent") {
		t.Fatalf("%v", got)
	}
}

// The runner's pid goes to the sampler only when the runner is a process on the sampled host.
func TestRunnerPIDOnlyOnTheSampledHost(t *testing.T) {
	self := strconv.Itoa(os.Getpid())
	if got := runnerPIDOn(&fakeNode{}); got != "" {
		t.Fatalf("an unknown runner kind: %q", got)
	}
	if got := runnerPIDOn(&infra.Node{Host: "h", User: "u"}); got != "" {
		t.Fatalf("over ssh: %q", got)
	}
	want := ""
	if runtime.GOOS == "linux" {
		want = self
	}
	for _, n := range []*infra.Node{{IsNative: true}, {IsLocal: true}} {
		if got := runnerPIDOn(n); got != want {
			t.Fatalf("native=%v local=%v on %s: %q, want %q", n.IsNative, n.IsLocal, runtime.GOOS, got, want)
		}
	}
	_ = context.Background
}

// An on-host runner the sampler could not read even once is lost, never "absent": the report must not claim the
// runner is off the host when only its reading failed.
func TestHostAttributionNamesALostRunner(t *testing.T) {
	got := hostPeak{BusyCPU: 10, HoldersCPU: 4, RunnerLost: true}.attribution()
	if !strings.HasPrefix(got["runner_cpu_s"], "lost") || got["runner_lost"] != "true" {
		t.Fatalf("runner_cpu_s=%q runner_lost=%q: want lost and true", got["runner_cpu_s"], got["runner_lost"])
	}
	if a := (hostPeak{BusyCPU: 10}).attribution(); !strings.HasPrefix(a["runner_cpu_s"], "absent") || a["runner_lost"] != "false" {
		t.Fatalf("no runner on the host: %v", a)
	}
}

// /proc/stat's guest and guest_nice are already inside user and nice, and steal is time this VM did not get: busy is
// user+nice+system+irq+softirq, the capacity is the first eight fields, and steal is reported apart.
func TestHostSamplerCountsBusyWithoutGuestOrSteal(t *testing.T) {
	h := strings.Replace(cpuHarness("", 99),
		`if path=="/proc/stat": return io.StringIO("cpu %d 0 0 %d 0"%(100*(step+1),50*(step+1)))`,
		`if path=="/proc/stat": return io.StringIO("cpu %d 0 0 %d 0 0 0 %d %d 0"%(100*(step+1),50*(step+1),20*(step+1),40*(step+1)))`, 1)
	if !strings.Contains(h, "0 0 0 %d %d 0") {
		t.Fatal("the fixture's /proc/stat line was not replaced")
	}
	got := samplerHarness(t, h)
	// 12 ticks: user 100 (of it guest 40), idle 50, steal 20 per tick
	if !near(got.BusyCPU, 12) || !near(got.CapacityCPU, 20.4) || !near(got.StealCPU, 2.4) {
		t.Fatalf("busy %v capacity %v steal %v: want 12, 20.4, 2.4", got.BusyCPU, got.CapacityCPU, got.StealCPU)
	}
}

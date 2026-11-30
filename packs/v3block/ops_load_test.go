package v3block

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

const oneDevice = "ctrl nvme3\nns nvme3c3n1\nend\n"

func durable(cutsOK, cutSeq int) string {
	return `{"Volumes":[{"VolumeID":"v1","Chunk":{"Stats":{"CutsOK":` + strconv.Itoa(cutsOK) + `,"CutSeq":` + strconv.Itoa(cutSeq) +
		`,"KnownZeroChunks":65536,"DirtyChunks":12,"StagedChunks":0}}}]}`
}

// The load runs stage2io on the kernel's device of the volume, never over a second NVMe/TCP connection.
func TestLoadRunsOnTheKernelDevice(t *testing.T) {
	v, _, e := testVolume()
	n := (&fakeNode{}).on("/sys/class/nvme", ok(oneDevice)).on("stage2io", ok(writeOK)).on("sha256sum", ok("ab\n"))
	s := loadSpec{mode: "write", lbas: "0-4095", journal: "/w/j.jsonl", seed: 7, gen: 1, flush: 64, bound: time.Minute, expect: 4096}
	r, res, failed := e.runLoad(context.Background(), n, v, s)
	if r != tr.OutcomeOK || failed != "" || res["journal_sha256"] != "ab" {
		t.Fatalf("%s %v %q", r, res, failed)
	}
	if !n.issued("/b/stage2io write -dev /dev/nvme3n1 -journal /w/j.jsonl -seed 7 -gen 1 -lbas 0-4095 -flush-every 64") {
		t.Fatalf("stage2io not run on the device: %v", n.calls)
	}
	if n.issued("-addr") || n.issued("-nqn") {
		t.Fatal("the load opened its own NVMe/TCP connection")
	}
}

// A read-back that differs is the device's answer: recorded ok with the counts, and the step fails on it.
func TestLoadMismatchIsRecordedAndFailsTheStep(t *testing.T) {
	v, _, e := testVolume()
	n := (&fakeNode{}).on("/sys/class/nvme", ok(oneDevice)).on("stage2io", fakeAnswer{out: "VERIFY journaled=4096 ok=4095 mismatched=1 read_errors=0\n", code: 1}).on("sha256sum", ok("ab\n"))
	r, res, failed := e.runLoad(context.Background(), n, v, loadSpec{mode: "verify", journal: "/w/j.jsonl", bound: time.Minute, expect: 4096})
	if r != tr.OutcomeOK || failed == "" {
		t.Fatalf("%s %v %q", r, res, failed)
	}
	if !n.issued("-journal /w/j.jsonl -expect 4096") {
		t.Fatalf("the read-back is not bound to the load's size: %v", n.calls)
	}
}

const writeOK = "BUSY op=write refusals=0 max_consecutive=0 exhausted=0\nWRITE acked=4096 failed=0 seconds=1.0 MBps=16.0 flush_p50_ms=1.0 flush_p99_ms=2.0\n"

// Exit 0 alone is not a load: the tool's own summary must cover every block the step asked for.
func TestLoadNeedsASummaryCoveringTheLoad(t *testing.T) {
	v, _, e := testVolume()
	for name, c := range map[string]struct {
		mode, out string
		expect    int
		want      string
	}{
		"write, all acked":          {"write", writeOK, 4096, tr.OutcomeOK},
		"write, fewer acked":        {"write", "WRITE acked=4000 failed=0 seconds=1\n", 4096, tr.OutcomeUnknown},
		"write, no summary":         {"write", "done\n", 4096, tr.OutcomeUnknown},
		"verify, all equal":         {"verify", "VERIFY journaled=4096 ok=4096 mismatched=0 read_errors=0\n", 4096, tr.OutcomeOK},
		"verify, a smaller journal": {"verify", "VERIFY journaled=100 ok=100 mismatched=0 read_errors=0\n", 4096, tr.OutcomeUnknown},
		"zero, all zero":            {"zero", "ZERO checked=8 zero=8 nonzero_or_error=0\n", 8, tr.OutcomeOK},
		"zero, fewer checked":       {"zero", "ZERO checked=4 zero=4 nonzero_or_error=0\n", 8, tr.OutcomeUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			n := (&fakeNode{}).on("/sys/class/nvme", ok(oneDevice)).on("stage2io", ok(c.out)).on("sha256sum", ok("ab\n"))
			s := loadSpec{mode: c.mode, lbas: "0-7", journal: "/w/j.jsonl", bound: time.Minute, expect: c.expect}
			if r, res, _ := e.runLoad(context.Background(), n, v, s); r != c.want {
				t.Fatalf("%s %v", r, res)
			}
		})
	}
}

func TestCountLBAs(t *testing.T) {
	for spec, want := range map[string]int{"0-4095": 4096, "5": 1, "0-9,5-14": 15, "stride:0:8:4": 4, "0-3,stride:0:2:4": 6} {
		if n, err := countLBAs(spec); err != nil || n != want {
			t.Errorf("%s: %d %v, want %d", spec, n, err, want)
		}
	}
	for _, bad := range []string{"", "9-1", "a", "stride:0:0:4", "stride:1:2", "0-"} {
		if _, err := countLBAs(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Every other exit, and no device, is the runner's environment: unknown, never a product result.
func TestLoadEnvironmentFailuresAreUnknown(t *testing.T) {
	v, _, e := testVolume()
	for name, n := range map[string]*fakeNode{
		"usage":     (&fakeNode{}).on("/sys/class/nvme", ok(oneDevice)).on("stage2io", fakeAnswer{errOut: "usage", code: 2}),
		"no device": (&fakeNode{}).on("/sys/class/nvme", ok("end\n")),
	} {
		t.Run(name, func(t *testing.T) {
			r, _, failed := e.runLoad(context.Background(), n, v, loadSpec{mode: "zero", lbas: "0-7", bound: time.Minute})
			if r != tr.OutcomeUnknown || failed != "" {
				t.Fatalf("%s %q", r, failed)
			}
		})
	}
}

// The restart is refused before any kill when the holder has published a cut; it reads the counters it needs.
func TestRestartBeforeCutRefusesAfterAPublishedCut(t *testing.T) {
	v, _, _ := testVolume()
	for name, body := range map[string]string{"cuts ok": durable(1, 0), "cut seq": durable(0, 2)} {
		t.Run(name, func(t *testing.T) {
			n := (&fakeNode{}).on("status/durable", ok(body))
			if _, err := beforeFirstCut(context.Background(), n, v); err == nil || !strings.Contains(err.Error(), "has published a cut") {
				t.Fatalf("err %v", err)
			}
			if n.issued("kill") {
				t.Fatal("killed although the precondition failed")
			}
		})
	}
	n := (&fakeNode{}).on("status/durable", ok(durable(0, 0)))
	c, err := beforeFirstCut(context.Background(), n, v)
	if err != nil || c.KnownZeroChunks != 65536 || c.DirtyChunks != 12 {
		t.Fatalf("%+v %v", c, err)
	}
}

// Counters that are absent are not zero: no chunk counters is an error, never "no cut yet".
func TestRestartBeforeCutNeedsTheCounters(t *testing.T) {
	v, _, _ := testVolume()
	for name, body := range map[string]string{
		"no chunk":   `{"Volumes":[{"VolumeID":"v1"}]}`,
		"no cutsok":  `{"Volumes":[{"VolumeID":"v1","Chunk":{"Stats":{"CutSeq":0}}}]}`,
		"unreadable": `{"Volumes":`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := beforeFirstCut(context.Background(), (&fakeNode{}).on("status/durable", ok(body)), v); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

// The sampler bounds itself: a stop file, a time bound, and 30 failed reads in a row.
func TestSampleLoopIsBounded(t *testing.T) {
	l := sampleLoop("/w/s.jsonl", "http://127.0.0.1:1/status/durable?volume=v1", 2, 600)
	for _, want := range []string{"/w/s.jsonl.stop", "+ 600", `"$miss" -lt 30`, "sleep 2", ">> /w/s.jsonl"} {
		if !strings.Contains(l, want) {
			t.Errorf("loop lacks %q:\n%s", want, l)
		}
	}
}

// A long cut keeps the CLI's own request loop: its --timeout is the step's, and its stderr is copied, timestamped,
// to the progress file while the caller still sees it. Without the params the commands are unchanged.
func TestCutTimeoutAndProgress(t *testing.T) {
	plain := opEnv{}
	if got := plain.withProgress("x"); got != "x" || plain.cutTimeoutOr("120s") != "120s" {
		t.Fatalf("unchanged without params: %q", got)
	}
	e := opEnv{cutTimeout: "120m", progress: "/w/v1.detach.progress"}
	got := e.withProgress("cmd")
	for _, want := range []string{"( cmd ) 2>&1 1>&3 3>&- | while", `echo "$(date +%s.%N) $l" >> /w/v1.detach.progress`, `printf '%s\n' "$l" >&2`} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lacks %q", got, want)
		}
	}
	if e.cutTimeoutOr("120s") != "120m" {
		t.Fatal("the step's timeout is not used")
	}
	for _, bad := range []string{"0m", "120", "2d", "1h30m", "-5s"} {
		if cutTimeoutRe.MatchString(bad) {
			t.Errorf("cut_timeout %q accepted", bad)
		}
	}
}

// The launch records itself, and only then publishes its own (pid, start) and becomes the command; a failed record
// exits before the command runs and before any identity exists.
func TestLaunchOwnedRecordsThenPublishesThenRuns(t *testing.T) {
	e := opEnv{ownScript: "/o/own.sh", work: "/w", owner: "tok"}
	got := e.launchOwned("blockvolume-a-v1", "/b/blockvolume --x", "/r/a.log", "/r/a.log.id")
	rec := strings.Index(got, "record /w tok blockvolume-a-v1 $$ || exit 97")
	pub := strings.Index(got, `echo "$$ ${20}" > /r/a.log.id.tmp`)
	run := strings.Index(got, "exec /b/blockvolume --x")
	if rec < 0 || pub < rec || run < pub || !strings.HasPrefix(got, "rm -f /r/a.log.id; setsid bash -c ") {
		t.Fatalf("%s", got)
	}
}

// A signal reaches only the recorded process: a pid now naming another process, or gone, is not signalled.
func TestKillOwnedSignalsOnlyTheRecordedProcess(t *testing.T) {
	for answer, want := range map[string]string{"signalled": "", "other": "gone (other)", "absent": "gone (absent)"} {
		n := (&fakeNode{}).on("/proc/123/stat", ok(answer+"\n"))
		why := killOwned(context.Background(), n, "123", "456", "KILL")
		if (want == "" && why != "") || (want != "" && !strings.Contains(why, want)) {
			t.Errorf("%s: %q", answer, why)
		}
		if !n.issued(`[ "${20}" = 456 ] || { echo other; exit 0; }; kill -KILL 123`) {
			t.Errorf("%s: the start time is not compared in the signalling command: %v", answer, n.calls)
		}
	}
	if why := killOwned(context.Background(), &fakeNode{}, "123", "", "KILL"); why == "" {
		t.Fatal("a pid without its start time was signalled")
	}
}

// A replaced holder gets no signal: when the recorded identity no longer runs, nothing is disconnected or killed.
func TestRestartDoesNotSignalAReplacedHolder(t *testing.T) {
	v, h, e := testVolume()
	v.PID, v.PIDStart = "123", "456"
	n := (&fakeNode{}).on("/proc/123/stat", ok("start 999\n"))
	r, res := e.killAndStart(context.Background(), n, v, h, 4096, time.Second)
	if r != tr.OutcomeUnknown || !strings.Contains(res["detail"].(string), "not running") {
		t.Fatalf("%s %v", r, res)
	}
	if n.issued("kill -") || n.issued("delete_controller") {
		t.Fatalf("signalled or disconnected: %v", n.calls)
	}
}

// The counters must be the requested volume's.
func TestCountersAreTheRequestedVolumes(t *testing.T) {
	v, _, _ := testVolume()
	other := strings.Replace(durable(0, 0), `"VolumeID":"v1"`, `"VolumeID":"v9"`, 1)
	if _, err := beforeFirstCut(context.Background(), (&fakeNode{}).on("status/durable", ok(other)), v); err == nil {
		t.Fatal("another volume's counters were accepted")
	}
}

// The sampler's stop joins it by identity, and answers its line count; one that does not stop fails the stop.
func TestStopSamplerJoinsOrFails(t *testing.T) {
	ctx := context.Background()
	if _, why := stopSampler(ctx, &fakeNode{}, "/w/s.jsonl", "", "", time.Second); why == "" {
		t.Fatal("a stop without a started sampler succeeded")
	}
	done := (&fakeNode{}).on("touch", ok("")).on("/proc/77/stat", ok("absent\n")).on("wc -l", ok("42\n"))
	if n, why := stopSampler(ctx, done, "/w/s.jsonl", "77", "88", time.Second); why != "" || n != 42 {
		t.Fatalf("%d %q", n, why)
	}
	stuck := (&fakeNode{}).on("touch", ok("")).on("kill -KILL", ok("signalled\n")).on("/proc/77/stat", ok("start 88\n"))
	if _, why := stopSampler(ctx, stuck, "/w/s.jsonl", "77", "88", 600*time.Millisecond); !strings.Contains(why, "did not stop") {
		t.Fatalf("%q", why)
	}
	empty := (&fakeNode{}).on("touch", ok("")).on("/proc/77/stat", ok("absent\n")).on("wc -l", ok("0\n"))
	if _, why := stopSampler(ctx, empty, "/w/s.jsonl", "77", "88", time.Second); why == "" {
		t.Fatal("an empty sample file was a receipt")
	}
}

// The caller adopts the identity the launcher published, never a later lookup: a pid now naming another process,
// an id file naming another pid, or no id file at all is not a started process, and nothing is signalled.
func TestStartOwnedAdoptsOnlyThePublishedIdentity(t *testing.T) {
	e := opEnv{ownScript: "/o/own.sh", work: "/w", owner: "tok"}
	ctx := context.Background()
	nl := string(rune(10))
	for name, c := range map[string]struct {
		id   fakeAnswer
		proc string
		want string
	}{
		"published and running":         {ok("77 88" + nl), "start 88" + nl, ""},
		"the pid now names another":     {ok("77 88" + nl), "start 99" + nl, "not running"},
		"the id file names another pid": {ok("78 88" + nl), "start 88" + nl, "the launch was pid 77"},
		"nothing published":             {fakeAnswer{code: 1}, "start 88" + nl, "no identity published"},
	} {
		t.Run(name, func(t *testing.T) {
			n := (&fakeNode{}).on("setsid", ok("77"+nl)).on("s.log.id 2>", c.id).on("/proc/77/stat", ok(c.proc))
			pid, start, why := e.startOwned(ctx, n, "sampler-v1", "true", "/w/s.log")
			if c.want == "" && (why != "" || pid != "77" || start != "88") || c.want != "" && !strings.Contains(why, c.want) {
				t.Fatalf("%s %s %q", pid, start, why)
			}
			if n.issued("kill ") {
				t.Fatal("a signal was sent while starting")
			}
		})
	}
}

// The bracket, run by a real bash: BEGIN first, every stderr line timestamped in order, END with the command's
// own status last; the status is the step's and stdout is untouched.
func TestWithProgressBracketsARealCommand(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	p := filepath.ToSlash(filepath.Join(t.TempDir(), "x.progress"))
	cmd := opEnv{progress: p}.withProgress("echo out; echo err1 >&2; echo err2 >&2; exit 3")
	c := exec.Command(bash, "-c", cmd)
	var so, se strings.Builder
	c.Stdout, c.Stderr = &so, &se
	err = c.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 || strings.TrimSpace(so.String()) != "out" || !strings.Contains(se.String(), "err2") {
		t.Fatalf("exit %v stdout %q stderr %q", err, so.String(), se.String())
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	var words []string
	for _, l := range lines {
		_, rest, _ := strings.Cut(l, " ")
		words = append(words, rest)
	}
	if strings.Join(words, "|") != "BEGIN|err1|err2|END exit=3" {
		t.Fatalf("progress %q", lines)
	}
}

// A guest load qualifies only with its exit status 0 and its own summary showing writes and no failure.
func TestPaceReceipt(t *testing.T) {
	nl := string(rune(10))
	sum := func(ops, failed int) string {
		return "BUSY op=pace refusals=0" + nl + "PACE ops=" + strconv.Itoa(ops) + " failed=" + strconv.Itoa(failed) + " op_p50_ms=1.00" + nl
	}
	for name, c := range map[string]struct {
		exit   fakeAnswer
		out    string
		acked  int
		reason string
	}{
		"all acknowledged":  {ok("0" + nl), sum(40, 0), 40, ""},
		"every write fails": {ok("1" + nl), sum(40, 40), 0, "exited 1"},
		"some writes fail":  {ok("0" + nl), sum(40, 3), 0, "3 failed"},
		"no writes":         {ok("0" + nl), sum(0, 0), 0, "made 0 writes"},
		"no exit status":    {fakeAnswer{code: 1}, sum(40, 0), 0, "no exit status"},
		"no summary":        {ok("0" + nl), "done" + nl, 0, "no PACE summary"},
	} {
		t.Run(name, func(t *testing.T) {
			n := (&fakeNode{}).on("p.log.exit", c.exit).on("p.log.out", ok(c.out))
			acked, why := paceReceipt(context.Background(), n, "/w/p.log")
			if acked != c.acked || (c.reason == "") != (why == "") || !strings.Contains(why, c.reason) {
				t.Fatalf("%d %q", acked, why)
			}
		})
	}
}

// A full volume's range is counted without per-LBA memory, and overlapping parts count once.
func TestCountLBAsAtFullSize(t *testing.T) {
	if n, err := countLBAs("0-67104767"); err != nil || n != 67104768 {
		t.Fatalf("%d %v", n, err)
	}
	if n, err := countLBAs("10-20,0-15,20,30"); err != nil || n != 22 {
		t.Fatalf("%d %v", n, err)
	}
}

// A sample counts as first or terminal only if it was taken after the moment asked.
func TestAwaitSample(t *testing.T) {
	ctx := context.Background()
	fresh := (&fakeNode{}).on("tail -n 1", ok(`{"t":2000000000.5,"CurrentCut":null}`))
	if why := awaitSample(ctx, fresh, "/w/s.jsonl", 2000000000, time.Second); why != "" {
		t.Fatalf("%q", why)
	}
	stale := (&fakeNode{}).on("tail -n 1", ok(`{"t":1999999999,"CurrentCut":null}`))
	if why := awaitSample(ctx, stale, "/w/s.jsonl", 2000000000, 600*time.Millisecond); why == "" {
		t.Fatal("a stale sample counted")
	}
}

// The writer secures its own custody before it runs: recorded, then its own tuple published, then exec; the pace
// shell starts nothing else.
func TestThePaceWriterRecordsBeforeItRuns(t *testing.T) {
	e := opEnv{ownScript: "/o/own.sh", work: "/w", owner: "tok"}
	got := e.ownedExec("pace-writer-v1", "/b/stage2io pace -dev /dev/x", "/w/p.log.child.id")
	rec := strings.Index(got, "record /w tok pace-writer-v1 $$ || exit 97")
	pub := strings.Index(got, "> /w/p.log.child.id.tmp && mv /w/p.log.child.id.tmp /w/p.log.child.id || exit 98")
	run := strings.Index(got, "exec /b/stage2io pace")
	if rec < 0 || pub < rec || run < pub {
		t.Fatalf("%s", got)
	}
}

// The reaper settles only what is proven: a held child after its leader died is stopped (the absent leader is not
// signalled); a replaced pid is not signalled; a proven-absent directory or record is no process. A failed listing,
// an unexpected type, a record that cannot be read, holds no tuple or holds the very text "absent", an unreadable
// identity with the child alive, and a survivor of KILL all leave custody unresolved: never success.
func TestReapDirsSettlesOnlyWhatIsProven(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	nl := string(rune(10))
	list := func(names ...string) fakeAnswer { return ok("LIST:" + strings.Join(names, nl)) }
	content := func(s string) fakeAnswer { return ok("CONTENT:" + s) }
	for name, c := range map[string]struct {
		node    *fakeNode
		ok      bool
		signals []string
		never   []string
	}{
		"held child stopped": {(&fakeNode{}).on("ls -1A", list("p.log.out.id", "p.log.child.id", "s.jsonl")).
			on("p.log.out.id", content("50 500")).on("p.log.child.id", content("60 600")).
			on("kill -TERM 60", ok("signalled"+nl)).on("/proc/50/stat", ok("absent"+nl)).
			on("/proc/60/stat", ok("start 600"+nl), ok("start 600"+nl), ok("absent"+nl)), true, []string{"kill -TERM 60"}, []string{"kill -TERM 50", "kill -KILL"}},
		"replaced pid not signalled": {(&fakeNode{}).on("ls -1A", list("x.id")).on("x.id", content("70 700")).
			on("/proc/70/stat", ok("start 999"+nl)), true, nil, []string{"kill -"}},
		"a proven-absent directory": {(&fakeNode{}).on("ls -1A", ok("ABSENT:")), true, nil, nil},
		"a proven-absent record":    {(&fakeNode{}).on("ls -1A", list("z.id")).on("z.id", ok("ABSENT:")), true, nil, nil},
		"the listing fails":         {(&fakeNode{}).on("ls -1A", ok("ERROR:Permission denied")), false, nil, []string{"kill -"}},
		"the run fails":             {(&fakeNode{}).on("ls -1A", fakeAnswer{code: 3}), false, nil, nil},
		"an untagged answer":        {(&fakeNode{}).on("ls -1A", ok("p.log.out.id")), false, nil, nil},
		"a record unreadable":       {(&fakeNode{}).on("ls -1A", list("u.id")).on("u.id", ok("ERROR:Permission denied")), false, nil, nil},
		"a record malformed":        {(&fakeNode{}).on("ls -1A", list("m.id")).on("m.id", content("garbage")), false, nil, nil},
		"a record holding absent":   {(&fakeNode{}).on("ls -1A", list("a.id")).on("a.id", content("absent")), false, nil, nil},
		"an identity unreadable, child alive": {(&fakeNode{}).on("ls -1A", list("q.child.id")).on("q.child.id", content("90 900")).
			on("/proc/90/stat", fakeAnswer{code: 3}), false, nil, []string{"kill -"}},
		"survives KILL": {(&fakeNode{}).on("ls -1A", list("k.id")).on("k.id", content("80 800")).
			on("kill -", ok("signalled"+nl)).on("/proc/80/stat", ok("start 800"+nl)), false, []string{"kill -TERM 80", "kill -KILL 80"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			_, why := reapDirs(ctx, c.node, []string{"/w/io"})
			if (why == "") != c.ok {
				t.Fatalf("ok=%v: %q", why == "", why)
			}
			for _, s := range c.signals {
				if !c.node.issued(s) {
					t.Errorf("not issued: %s", s)
				}
			}
			for _, s := range c.never {
				if c.node.issued(s) {
					t.Errorf("issued: %s", s)
				}
			}
		})
	}
}

// bashNode runs commands with a real bash: the shell boundary itself, not a fake's answer.
type bashNode struct{ bash string }

func (b bashNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	c := exec.CommandContext(ctx, b.bash, "-c", cmd)
	var so, se strings.Builder
	c.Stdout, c.Stderr = &so, &se
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return so.String(), se.String(), ee.ExitCode(), nil
	}
	return so.String(), se.String(), 0, err
}
func (b bashNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return b.Run(ctx, cmd)
}

// Through a real shell: only a proven ENOENT is absence. A listed record holding the text "absent", a directory path
// that is a file, and a path through a regular file (not a directory) are unresolved, never "absent".
func TestReapDirsAtTheShellBoundary(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	n, ctx := bashNode{bash}, context.Background()
	root := filepath.ToSlash(t.TempDir())
	if len(root) > 1 && root[1] == ':' { // a Windows path, as Git Bash names it: D:/x is /d/x
		root = "/" + strings.ToLower(root[:1]) + root[2:]
	}
	native := func(p string) string { // the same path for os calls
		if len(p) > 2 && p[0] == '/' && p[2] == '/' && filepath.Separator != '/' {
			return strings.ToUpper(p[1:2]) + ":" + p[2:]
		}
		return p
	}
	write := func(p, s string) {
		if err := os.WriteFile(filepath.FromSlash(native(p)), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.FromSlash(native(root+"/io")), 0o755); err != nil {
		t.Fatal(err)
	}
	write(root+"/io/a.id", "absent")
	write(root+"/plainfile", "x")
	for name, c := range map[string]struct {
		dirs []string
		ok   bool
	}{
		"a missing directory":             {[]string{root + "/nothere"}, true},
		"a listed record holding absent":  {[]string{root + "/io"}, false},
		"a directory path that is a file": {[]string{root + "/plainfile"}, false},
		"a path through a regular file":   {[]string{root + "/plainfile/sub"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, why := reapDirs(ctx, n, c.dirs)
			if (why == "") != c.ok || strings.Contains(why, "not absolute") {
				t.Fatalf("ok=%v: %q", why == "", why)
			}
			t.Logf("%q", why)
		})
	}
	if kind, _ := observe(ctx, n, readFileCmd(root+"/io/missing.id")); kind != "ABSENT" {
		t.Fatalf("a missing record read as %s", kind)
	}
	if kind, body := observe(ctx, n, readFileCmd(root+"/io/a.id")); kind != "CONTENT" || body != "absent" {
		t.Fatalf("a record holding absent read as %s %q", kind, body)
	}
}

// A restart on the same host is admitted at the recorded epoch (the master re-issues it with a new assignment
// version); a fresh start must serve above it; nobody is admitted below.
func TestEpochAdmits(t *testing.T) {
	for _, c := range []struct {
		serving, recorded uint64
		same, want        bool
	}{{2, 1, false, true}, {1, 1, false, false}, {1, 1, true, true}, {2, 1, true, true}, {0, 1, true, false}} {
		if got := epochAdmits(c.serving, c.recorded, c.same); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// A restart that did not answer ok fails its step: nothing after it runs on a holder that may not be serving.
func TestRestartOutcomeFailsTheStep(t *testing.T) {
	if _, err := restartOutcome(map[string]string{"value": tr.OutcomeOK}, nil, "restart", "v1"); err != nil {
		t.Fatalf("ok failed: %v", err)
	}
	for _, v := range []string{tr.OutcomeUnknown, tr.OutcomeRefused} {
		if _, err := restartOutcome(map[string]string{"value": v}, nil, "restart", "v1"); err == nil || !strings.Contains(err.Error(), v) {
			t.Errorf("%s: %v", v, err)
		}
	}
	if _, err := restartOutcome(nil, context.Canceled, "restart", "v1"); err != context.Canceled {
		t.Fatalf("the record's own error is not kept: %v", err)
	}
}

// After a stop the sampler ends only when the holder the stop recorded is proven gone: a recorded holder, no recorded
// stop, an identity still running, and an unreadable check all refuse; gone or replaced is proven.
func TestHolderProvenGone(t *testing.T) {
	ctx := context.Background()
	nl := string(rune(10))
	for name, c := range map[string]struct {
		v    opVolume
		node *fakeNode
		ok   bool
	}{
		"gone":                {opVolume{GonePID: "50", GoneStart: "500"}, (&fakeNode{}).on("/proc/50/stat", ok("absent"+nl)), true},
		"replaced":            {opVolume{GonePID: "50", GoneStart: "500"}, (&fakeNode{}).on("/proc/50/stat", ok("start 999"+nl)), true},
		"still running":       {opVolume{GonePID: "50", GoneStart: "500"}, (&fakeNode{}).on("/proc/50/stat", ok("start 500"+nl)), false},
		"unreadable":          {opVolume{GonePID: "50", GoneStart: "500"}, (&fakeNode{}).on("/proc/50/stat", fakeAnswer{code: 3}), false},
		"a holder recorded":   {opVolume{PID: "60", PIDStart: "600", GonePID: "50", GoneStart: "500"}, &fakeNode{}, false},
		"no stop recorded":    {opVolume{}, &fakeNode{}, false},
		"no start time known": {opVolume{GonePID: "50"}, &fakeNode{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			v := c.v
			if why := holderProvenGone(ctx, c.node, &v); (why == "") != c.ok {
				t.Fatalf("ok=%v: %q", why == "", why)
			}
		})
	}
}

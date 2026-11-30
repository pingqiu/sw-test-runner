package v3block

import (
	"context"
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
	n := (&fakeNode{}).on("/sys/class/nvme", ok(oneDevice)).on("stage2io", ok("written=4096 journaled=4096\n")).on("sha256sum", ok("ab\n"))
	s := loadSpec{mode: "write", lbas: "0-4095", journal: "/w/j.jsonl", seed: 7, gen: 1, flush: 64, bound: time.Minute}
	r, res, failed := e.runLoad(context.Background(), n, v, s)
	if r != tr.OutcomeOK || failed != "" || res["written"] != 4096 || res["journal_sha256"] != "ab" {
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
	n := (&fakeNode{}).on("/sys/class/nvme", ok(oneDevice)).on("stage2io", fakeAnswer{out: "verified=4095 mismatched=1\n", code: 1}).on("sha256sum", ok("ab\n"))
	r, res, failed := e.runLoad(context.Background(), n, v, loadSpec{mode: "verify", journal: "/w/j.jsonl", bound: time.Minute})
	if r != tr.OutcomeOK || failed == "" || res["mismatched"] != 1 {
		t.Fatalf("%s %v %q", r, res, failed)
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
	for _, want := range []string{"cmd 2> >(", `echo "$(date +%s.%N) $l" >> /w/v1.detach.progress`, `printf '%s\n' "$l" >&2`} {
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

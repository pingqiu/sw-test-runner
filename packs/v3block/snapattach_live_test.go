package v3block

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// cmdNode answers every command with one canned reply and records the commands.
type cmdNode struct {
	cmds         []string
	out, errText string
	code         int
}

func (n *cmdNode) Run(_ context.Context, cmd string) (string, string, int, error) {
	n.cmds = append(n.cmds, cmd)
	return n.out, n.errText, n.code, nil
}

func (n *cmdNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

// The product takes a snapshot only as an operation (Prefer: respond-async,
// then its handle; a plain POST is refused with 400). plainSnapshot must use
// the product's own client, which admits the operation and observes it to the
// end, bounded from outside, and must accept only a result naming its snapshot.
func TestSnapattachPlainSnapshotUsesOperationClient(t *testing.T) {
	newRun := func(n *cmdNode) *sdRun {
		v := &vsVolume{Name: "v1"}
		v.Hosts[0].Status = "localhost:19501"
		return &sdRun{ctx: context.Background(), node: n, s: &vsSet{Bin: "/w/bin"}, v: v}
	}
	ok := `{"volumeID":"v1","name":"n1","headGen":3,"cutLSN":7,"state":"ready"}`
	n := &cmdNode{out: ok + "\n"}
	if err := newRun(n).plainSnapshot("n1"); err != nil {
		t.Fatalf("a result naming the snapshot: %v", err)
	}
	if len(n.cmds) != 1 {
		t.Fatalf("one command, got %q", n.cmds)
	}
	c := n.cmds[0]
	for _, want := range []string{"timeout ", "/w/bin/sw-block", " ops chunk snapshot ", "--volume " + shellQuote("v1"),
		"--status-addr " + shellQuote("localhost:19501"), "--name " + shellQuote("n1"), "--request-id "} {
		if !strings.Contains(c, want) {
			t.Errorf("command lacks %q: %s", want, c)
		}
	}
	if !strings.HasPrefix(c, "timeout ") {
		t.Errorf("the observation has no deadline of its own; bound it from outside: %s", c)
	}
	for _, bad := range []string{"curl", "--no-wait"} {
		if strings.Contains(c, bad) {
			t.Errorf("command has %q: %s", bad, c)
		}
	}
	for name, n := range map[string]*cmdNode{
		"refused":     {code: 1, errText: "bad_request: a snapshot is an operation"},
		"empty":       {out: ""},
		"not json":    {out: "done"},
		"other name":  {out: `{"volumeID":"v1","name":"n2","cutLSN":7}`},
		"other vol":   {out: `{"volumeID":"v2","name":"n1","cutLSN":7}`},
		"timeout 124": {code: 124},
	} {
		if err := newRun(n).plainSnapshot("n1"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// teardownStopScript is the committed teardown step that stops the store's
// processes: the exec action whose env names WORK.
func teardownStopScript(t *testing.T) string {
	t.Helper()
	s, err := tr.ParseFile("../../scenarios/v3block/snapshot-attachment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, ph := range s.Phases {
		if ph.Name != "teardown" {
			continue
		}
		for _, a := range ph.Actions {
			if a.Action == "exec" && a.Params["env.WORK"] != "" {
				return a.Params["cmd"]
			}
		}
	}
	t.Fatal("no teardown exec with env.WORK")
	return ""
}

// The teardown stops each recorded store process that is still the process
// it started (pid + start time), and fails when one survives. 2026-12-11: its
// owner check never matched, so it skipped live processes and reported PASS.
func TestSnapshotAttachmentTeardownStopsOwned(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc/<pid>/stat")
	}
	script := teardownStopScript(t)
	startOf := func(pid int) string {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return ""
		}
		s := string(b)
		f := strings.Fields(s[strings.LastIndex(s, ")")+2:])
		return f[19]
	}
	run := func(t *testing.T, prefix string, record func(work string, pid int)) (int, *exec.Cmd) {
		work := t.TempDir()
		p := exec.Command("sleep", "300")
		if err := p.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Process.Kill(); _, _ = p.Process.Wait() })
		go func() { _, _ = p.Process.Wait() }() // reap, so a stopped process leaves /proc
		record(work, p.Process.Pid)
		sh := exec.Command("bash", "-c", prefix+script)
		sh.Env = append(os.Environ(), "WORK="+work)
		out, _ := sh.CombinedOutput()
		t.Logf("teardown: %s", out)
		return sh.ProcessState.ExitCode(), p
	}
	write := func(work, name, pid, start string) {
		_ = os.WriteFile(filepath.Join(work, "weed-"+name+".pid"), []byte(pid+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(work, "weed-"+name+".pid.start"), []byte(start+"\n"), 0o644)
	}
	alive := func(pid int, start string) bool { return start != "" && startOf(pid) == start }

	t.Run("owned is stopped", func(t *testing.T) {
		var pid int
		var st string
		rc, _ := run(t, "", func(work string, p int) {
			pid, st = p, startOf(p)
			write(work, "volume", strconv.Itoa(p), st)
		})
		if rc != 0 || alive(pid, st) {
			t.Fatalf("rc %d, alive %v", rc, alive(pid, st))
		}
	})
	t.Run("a survivor fails the teardown", func(t *testing.T) {
		var pid int
		var st string
		// kill does nothing: the owned process survives TERM and KILL
		// (sleep does nothing too, so the step's wait is not spent).
		rc, _ := run(t, "kill() { return 0; }; sleep() { :; }\n", func(work string, p int) {
			pid, st = p, startOf(p)
			write(work, "volume", strconv.Itoa(p), st)
		})
		if rc == 0 {
			t.Fatalf("teardown passed with owned pid %d alive", pid)
		}
	})
	t.Run("a reused pid is left alone", func(t *testing.T) {
		var pid int
		var st string
		rc, _ := run(t, "", func(work string, p int) {
			pid, st = p, startOf(p)
			write(work, "volume", strconv.Itoa(p), "1") // recorded start differs: not ours
		})
		if rc != 0 || !alive(pid, st) {
			t.Fatalf("rc %d, alive %v: a process not ours was signalled", rc, alive(pid, st))
		}
	})
}

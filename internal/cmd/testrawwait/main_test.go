package main

import (
	"os"
	"reflect"
	"testing"
)

func TestNewRawWaitsOnly(t *testing.T) {
	src := []byte(`package p
import (
 c "context"
 e "os/exec"
 "time"
)
func old() { time.Sleep(0) }
func newTest() {
 time.After(0)
 c.WithTimeout(nil, 0)
 e.Command(
   "sh")
 group.Wait()
 kit.Poll(nil, 0, nil)
}
`)
	lines, err := violations("x_test.go", src, map[int]bool{9: true, 10: true, 12: true, 13: true, 14: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"x_test.go:9: time.After", "x_test.go:10: context.WithTimeout", "x_test.go:11: os/exec.Command", "x_test.go:13: raw Wait"}; !reflect.DeepEqual(lines, want) {
		t.Fatalf("got %v, want %v", lines, want)
	}
}

func TestHunkTracksNewLinesOnly(t *testing.T) {
	got := addedLines([]byte("@@ -2,2 +2,3 @@\n-old\n+first\n+second\n unchanged\n@@ -11,1 +12,0 @@\n-removed\n"))
	if want := map[int]bool{2: true, 3: true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}
func TestTimerConstructorsAreRawWaits(t *testing.T) {
	for _, name := range []string{"NewTimer", "NewTicker", "Tick"} {
		src := []byte("package p\nimport clock \"time\"\nfunc f() { clock." + name + "(0) }\n")
		got, err := violations("x_test.go", src, map[int]bool{3: true})
		if want := []string{"x_test.go:3: time." + name}; err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, %v, want %v", name, got, err, want)
		}
	}
}

func TestOnlySelectCommunicationMayReceive(t *testing.T) {
	src := []byte(`package p
func f(ch chan int, done chan struct{}, other chan chan int) {
 <-ch
 select {}
 select {
 case value := (<-ch):
   _ = value
   <-ch
 case <-ctx.Done():
 }
 select {
 case <-<-other:
 case <-ctx.Done():
 }
}
`)
	added := map[int]bool{}
	for i := 3; i <= 14; i++ {
		added[i] = true
	}
	got, err := violations("x_test.go", src, added)
	want := []string{"x_test.go:3: channel receive outside select communication", "x_test.go:4: empty select", "x_test.go:8: channel receive outside select communication", "x_test.go:12: channel receive outside select communication"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, %v, want %v", got, err, want)
	}
}
func TestTestCodePaths(t *testing.T) {
	for path, want := range map[string]bool{
		"packs/v3block/solver_test.go":            true,
		"packs/v3block/fixtures/process_linux.go": true,
		"internal/testhelpers/helper.go":          true,
		"testutil/poll.go":                        true,
		"internal/testkit/child_linux.go":         false,
		"internal/testkit/child_linux_test.go":    true,
		"packs/v3block/fixture.go":                false,
	} {
		if got := isTestCode(path); got != want {
			t.Errorf("%s: got %v want %v", path, got, want)
		}
	}
}
func TestSelectWithTestkitDeadlinePasses(t *testing.T) {
	src := []byte(`package p
func f(t *testing.T, done chan struct{}) error {
 ctx, cancel := testkit.Deadline(t, context.Background(), time.Second)
 defer cancel()
 select {
 case <-done:
  return nil
 case <-ctx.Done():
  return ctx.Err()
 }
}
`)
	got, err := violations("fixtures/wait.go", src, map[int]bool{3: true, 5: true, 6: true, 8: true})
	if err != nil || len(got) != 0 {
		t.Fatalf("valid bounded select: %v %v", got, err)
	}
}

func TestRenamePreservesOldWaitButRejectsAddedWait(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(key, "Test")
	}
	for _, key := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(key, "test@example.com")
	}
	run := func(args ...string) {
		t.Helper()
		if _, err := git(args...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, src string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q")
	src := "package demo\nimport \"time\"\n// This wait predates the added-lines policy and is tracked for migration.\nfunc legacy() { time.NewTicker(0) }\n"
	write("old_test.go", src)
	run("add", ".")
	run("commit", "-qm", "base")
	run("branch", "baseline")
	run("mv", "old_test.go", "renamed_test.go")
	run("commit", "-qm", "rename")
	if err := check("baseline", "HEAD"); err != nil {
		t.Errorf("pure rename: %v", err)
	}
	write("renamed_test.go", src+"func introduced() { time.After(0) }\n")
	run("add", ".")
	run("commit", "-qm", "add wait")
	if err := check("baseline", "HEAD"); err == nil {
		t.Fatal("renamed file hid its added wait")
	}
}
func TestBlockingSelectRequiresDoneCase(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		blocked    bool
	}{
		{"no deadline", "case v := <-ch: _ = v", true},
		{"deadline", "case v := <-ch: _ = v; case <-ctx.Done():", false},
		{"nonblocking", "case v := <-ch: _ = v; default:", false},
		{"done in body", "case <-ch: _ = ctx.Done()", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := []byte("package p\nfunc f() { select { " + tc.body + " } }\n")
			got, err := violations("x_test.go", src, map[int]bool{2: true})
			if err != nil {
				t.Fatal(err)
			}
			if tc.blocked {
				want := []string{"x_test.go:2: select without default or Done() receive"}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("got %v want %v", got, want)
				}
			} else if len(got) != 0 {
				t.Fatalf("unexpected finding: %v", got)
			}
		})
	}
}
func TestLegacySelectIgnoresCaseBodyOnlyEdits(t *testing.T) {
	src := []byte(`package p
func f(ch chan int) {
 select {
 case value := <-ch:
  log.Print(value)
 }
}
`)
	for _, tc := range []struct {
		line int
		want []string
	}{
		{3, []string{"legacy_test.go:3: select without default or Done() receive"}},
		{4, []string{"legacy_test.go:3: select without default or Done() receive"}},
		{5, nil},
	} {
		got, err := violations("legacy_test.go", src, map[int]bool{tc.line: true})
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("added line %d: got %v, %v, want %v", tc.line, got, err, tc.want)
		}
	}
}

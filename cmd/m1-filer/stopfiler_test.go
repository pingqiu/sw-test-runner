package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// stopHarness runs m1-filer.sh's cold step up to (and past) its filer stop,
// with stand-ins: the ledger records weed-filer as pid 4242, start 99; reads
// of /proc/4242/stat go through statScript (the STAT_READ seam), which
// sees the read's number in $N; the stand-in kill logs its arguments and
// retires the fake /proc entry. It returns the script's output and error and
// the kill log.
func stopHarness(t *testing.T, statScript string) (string, error, string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	work := t.TempDir()
	w := filepath.ToSlash(work)
	for _, d := range []string{"bin", "m1", filepath.Join("proc", "4242")} {
		if err := os.MkdirAll(filepath.Join(work, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("owned", "4242 99 weed-filer\n")
	write(filepath.Join("proc", "4242", "stat"), "4242 (weed) S"+strings.Repeat(" 0", 18)+" 99 0 0\n")
	write(filepath.Join("bin", "m1-filer"), "#!/bin/sh\nexit 0\n")
	write("own.sh", "#!/bin/sh\nexit 0\n")
	write("kill.sh", "#!/bin/sh\necho \"kill $*\" >> '"+w+"/kills'\nmv \"$PROC/$2\" \"$PROC/gone-$2\"\n")
	write("stat.sh", "#!/bin/sh\nn=$(cat '"+w+"/reads' 2>/dev/null || echo 0); N=$((n+1)); echo $N > '"+w+"/reads'\n"+statScript)
	script, _ := filepath.Abs(filepath.Join("..", "..", "scenarios", "m1", "m1-filer.sh"))
	cmd := exec.Command(bash, filepath.ToSlash(script), "cold", w, "tok", w+"/own.sh")
	cmd.Env = append(os.Environ(), "LADDER=100", "SEED=s", "PER_VOLUME=100", "CONCS=1", "LOOKUPS=1", "UPDATES_PER_VOLUME=1",
		"STALE_EVERY=1000", "LIST_PAGES=1", "LIST_FULL=1", "RAND_SEED=1", "WEED=/bin/weed", "FILER_GRPC=127.0.0.1:1",
		"FILER_METRICS=127.0.0.1:2", "VOLUME_HTTP=127.0.0.1:3", "COLD_MEMORY_MAX=2G", "COLD_EVICT=false", "MP=1", "FP=2", "FG=3", "FM=4",
		"PROC="+w+"/proc", "KILL="+w+"/kill.sh", "SYSTEMD_RUN=true", "STAT_READ="+w+"/stat.sh")
	out, err := cmd.CombinedOutput()
	kills, _ := os.ReadFile(filepath.Join(work, "kills"))
	return string(out), err, string(kills)
}

const statLine = `stat() { echo "4242 (weed) S 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 $1 0 0"; }
`

// Red (review item 1): the filer stop signals the ledger's recorded
// identity (pid AND start time) only. The green: the recorded process is
// stopped. A then B: the pid is valid at the ledger read (start 99) and holds
// another process at the final read (start 100): nothing is sent. An
// identity that cannot be read at the final read: nothing is sent.
func TestStopFilerSignalsOnlyTheRecordedIdentity(t *testing.T) {
	// green: start 99 at every read, until the stand-in kill retires the entry
	out, err, kills := stopHarness(t, statLine+`[ -e "$1" ] || exit 1
stat 99
`)
	if err != nil || strings.TrimSpace(kills) != "kill -TERM 4242" {
		t.Fatalf("owned green: %v, kills %q\n%s", err, kills, out)
	}
	// A then B: the first read sees the recorded process, later reads another
	out, err, kills = stopHarness(t, statLine+`if [ "$N" -le 1 ]; then stat 99; else stat 100; fi
`)
	if err == nil || kills != "" || !strings.Contains(out, "nothing sent") {
		t.Fatalf("pid reused between the reads: %v, kills %q\n%s", err, kills, out)
	}
	// unreadable at the final read
	out, err, kills = stopHarness(t, statLine+`if [ "$N" -le 1 ]; then stat 99; else exit 1; fi
`)
	if err == nil || kills != "" || !strings.Contains(out, "nothing sent") {
		t.Fatalf("identity unreadable at the final read: %v, kills %q\n%s", err, kills, out)
	}
}

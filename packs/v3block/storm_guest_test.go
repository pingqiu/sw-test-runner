package v3block

import (
	"errors"
	"strings"
	"testing"
)

// The guest's flags: the plan's defaults when no param is given, a param
// passed through, a non-number refused before any guest starts.
func TestGuestFlagsDefaultsAndRefusals(t *testing.T) {
	none := func(string) string { return "" }
	flags, err := guestFlags(none)
	if err != nil || strings.Join(flags, " ") != "--block-iops=20 --file-ops=5 --block-mib=256 --dirs=20 --max-files=2000 --stuck-after=60s" {
		t.Fatalf("defaults: %v %v", flags, err)
	}
	flags, err = guestFlags(func(k string) string { return map[string]string{"block_iops": "2.5", "stuck_after_seconds": "30"}[k] })
	if err != nil || flags[0] != "--block-iops=2.5" || flags[5] != "--stuck-after=30s" {
		t.Fatalf("given: %v %v", flags, err)
	}
	if _, err := guestFlags(func(k string) string { return map[string]string{"file_ops": "5; rm -rf /"}[k] }); err == nil {
		t.Fatal("a param that is not a number was passed to the guest's command line")
	}
}

// Each volume's guest gets its own seed, directory and ledger, all quoted.
func TestGuestRunCommandNamesItsVolume(t *testing.T) {
	cmd := guestRunCommand("/b/stormguest", "/mnt/storm/v 1", "/l/v1.jsonl", "v1", 8, 3600, []string{"--dirs=20"})
	if !strings.Contains(cmd, "--dir '/mnt/storm/v 1'") {
		t.Fatalf("%q does not quote a directory with a space", cmd)
	}
	for _, want := range []string{shellQuote("/b/stormguest") + " run", "--ledger " + shellQuote("/l/v1.jsonl"), "--volume " + shellQuote("v1"), "--seed 8", "--duration 3600s", "--dirs=20"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("%q lacks %q", cmd, want)
		}
	}
}

// A volume that does not hold an acknowledged write is refused (the product
// returned other data); a check that could not run judges nothing.
func TestGuestVerifyOutcome(t *testing.T) {
	for _, c := range []struct {
		code   int
		err    error
		result string
	}{{0, nil, "ok"}, {3, nil, "refused"}, {1, nil, "unknown"}, {2, nil, "unknown"}, {0, errors.New("ssh"), "unknown"}} {
		if o := guestVerifyOutcome(`{"findings":[]}`, "boom", c.code, c.err); o.Result != c.result {
			t.Fatalf("code %d err %v: %+v, want %s", c.code, c.err, o, c.result)
		}
	}
}

// A refused volume and one that could not be checked are counted apart.
func TestGuestVerifyCountsKeepRefusedApartFromUnknown(t *testing.T) {
	r, u := guestVerifyCounts([]outcome{{Result: "ok"}, {Result: "refused"}, {Result: "unknown"}, {Result: "unknown"}})
	if r != 1 || u != 2 {
		t.Fatalf("refused %d unknown %d", r, u)
	}
}

// Every guest exit is named in the outcome.
func TestGuestRunExitNamesEachCode(t *testing.T) {
	for code, want := range map[int]string{1: "failed", 2: "refused", 4: "interrupted", 5: "reaped", 6: "not reaped"} {
		if got := guestRunExit(code); !strings.Contains(got, want) {
			t.Fatalf("code %d: %q", code, got)
		}
	}
}

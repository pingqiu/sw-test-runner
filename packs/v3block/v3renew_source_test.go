package v3block

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The L-3 renewal load is the product's schedule, not the runner's (CELLS-L3
// r1, the architect's condition): v3renew drives each synthetic lease through
// the product's own guard (volume.NewWorkspaceLeaseGuard and its Run: the
// renewal delay, the 2 s renewal timeout and the expiry fence), and only wraps
// the gRPC client to record each call. This pins it in the source: the guard
// is constructed and run, the master's RenewWorkspaceLease is called only by
// the recording wrapper (inside the guard's calls), and no renewal schedule of
// the renewer's own exists (no sleep, no delay or timeout of its own on the
// renewal path).
func TestV3renewDrivesTheProductsLeaseGuard(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("v3renew", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(raw), "//go:build ignore\n") {
		t.Fatal("v3renew/main.go must start with //go:build ignore: it is built in the product checkout, never in the runner module")
	}
	// Code only: a comment naming a call must not satisfy the checks below.
	src := regexp.MustCompile(`(?m)^\s*//.*$`).ReplaceAllString(string(raw), "")
	src = regexp.MustCompile(`(?m)\s+//[^"\n]*$`).ReplaceAllString(src, "")
	for _, want := range []string{
		`"github.com/seaweedfs/seaweed-block/core/host/volume"`,
		"volume.NewWorkspaceLeaseGuard(",
		".Run(ctx)",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("v3renew/main.go does not contain %q: the renewal schedule must be the product guard's", want)
		}
	}
	if n := strings.Count(src, ".RenewWorkspaceLease("); n != 1 {
		t.Errorf("RenewWorkspaceLease appears %d times as a call; want exactly the recording wrapper's call to the master's client", n)
	}
	if !regexp.MustCompile(`c\.inner\.RenewWorkspaceLease\(ctx, id, opts\.\.\.\)`).MatchString(src) {
		t.Error("the recording wrapper must pass the guard's own context (its 2 s renewal timeout) through unchanged")
	}
	// A fence's attribution is the guard's latched cause, never the context's
	// state after Run returned (a real fence latched first keeps its own
	// cause when the stop arrives second).
	// The core (v3renewcore.StartHolder, tested there) records the fence and
	// attributes it; the renewer must hand it the guard's latched cause.
	if !strings.Contains(src, "cause := g.FenceCause()") || !strings.Contains(src, "return cause, runErr, nil") || !strings.Contains(src, "StartHolder(ctx, wg, holderSteps(") {
		t.Error("the guard step must answer the guard's latched cause (cause := g.FenceCause() ... return cause, runErr, nil) to the core's StartHolder")
	}
	if regexp.MustCompile(`Declared:\s*ctx\.Err\(\)`).MatchString(src) {
		t.Error("the fence record attributes from ctx.Err(): a real fence can be relabelled as the renewer's own stop")
	}
	for _, forbidden := range []string{"time.Sleep(", "renewDelay", "renewalRPCTimeout", "time.NewTimer(", ".Refresh("} {
		if strings.Contains(src, forbidden) {
			t.Errorf("v3renew/main.go contains %q: a renewal schedule of the renewer's own", forbidden)
		}
	}
	// The only timeout is the heartbeat call's (the holder's own heartbeat,
	// not a renewal).
	for _, m := range regexp.MustCompile(`context\.WithTimeout\([^)]*\)`).FindAllString(src, -1) {
		if m != "context.WithTimeout(ctx, 5*time.Second)" {
			t.Errorf("v3renew/main.go sets a timeout of its own: %s", m)
		}
	}
}

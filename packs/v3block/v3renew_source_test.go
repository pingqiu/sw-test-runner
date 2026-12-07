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
	src := string(raw)
	if !strings.HasPrefix(src, "//go:build ignore\n") {
		t.Fatal("v3renew/main.go must start with //go:build ignore: it is built in the product checkout, never in the runner module")
	}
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
	for _, forbidden := range []string{"time.Sleep(", "renewDelay", "renewalRPCTimeout", "time.NewTimer(", ".Refresh("} {
		if strings.Contains(src, forbidden) {
			t.Errorf("v3renew/main.go contains %q: a renewal schedule of the renewer's own", forbidden)
		}
	}
	// The only timeouts are the heartbeat's (the holder's own heartbeat call,
	// not a renewal) and the assignment re-subscribe pause.
	for _, m := range regexp.MustCompile(`context\.WithTimeout\([^)]*\)`).FindAllString(src, -1) {
		if m != "context.WithTimeout(ctx, 5*time.Second)" && m != "context.WithTimeout(ctx, *duration)" {
			t.Errorf("v3renew/main.go sets a timeout of its own: %s", m)
		}
	}
}

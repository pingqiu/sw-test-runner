package randomrun

import (
	"context"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// G5 reserves thirty minutes for setup without counting setup as load.
func TestG5DurationMarginWithSlowSetup(t *testing.T) {
	clock := time.Unix(0, 0)
	handlers := (&fakeLoopProduct{}).handlers()
	create := handlers["create"]
	handlers["create"] = func(ctx context.Context, actx *tr.ActionContext, a tr.Action) (map[string]string, error) {
		clock = clock.Add(5 * time.Minute)
		return create(ctx, actx, a)
	}
	var cycleStart time.Time
	write := handlers["write"]
	handlers["write"] = func(ctx context.Context, actx *tr.ActionContext, a tr.Action) (map[string]string, error) {
		if cycleStart.IsZero() {
			cycleStart = clock
		}
		return write(ctx, actx, a)
	}
	r := LoopRunner{Runner: Runner{Name: "g5-margin", Node: "n", Driver: testDriver{}, Handlers: handlers}}
	r.Now = func() time.Time { clock = clock.Add(time.Minute); return clock }
	c := baseConfig(t)
	c.Pool = []string{"a", "b", "c", "d"}
	c.Iterations = 0
	c.Duration = 12*time.Hour + 30*time.Minute
	actx, _ := loopCtx(t)
	out, err := r.RunLoop(context.Background(), actx, c)
	if err != nil {
		t.Fatal(err)
	}
	if out["value"] != "duration" || cycleStart.IsZero() || clock.Sub(cycleStart) < 12*time.Hour {
		t.Fatalf("duration=%v cycle=%v", out, clock.Sub(cycleStart))
	}
}

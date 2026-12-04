package v3block

// v3_sample_resources (not implemented yet: sample_resources_test.go states it).

import (
	"context"
	"errors"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

var (
	sampleTicks = func(d time.Duration) (<-chan time.Time, func()) {
		t := time.NewTicker(d)
		return t.C, t.Stop
	}
	sampleTicked func(tick int)
)

func v3SampleResources(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	return nil, errors.New("v3_sample_resources: not implemented")
}

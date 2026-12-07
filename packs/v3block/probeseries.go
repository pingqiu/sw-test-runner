package v3block

import (
	"context"
	"errors"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

var (
	probeSecond  = time.Second
	probeHandler = func(name string) tr.ActionHandlerFunc { return genHandlers[name] }
)

func v3ProbeSeries(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	return nil, errors.New("v3_probe_series: not built")
}

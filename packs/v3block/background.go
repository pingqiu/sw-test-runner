package v3block

import (
	"context"
	"errors"

	tr "github.com/pingqiu/sw-test-runner"
)

func v3Background(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	return nil, errors.New("v3_background: not built")
}

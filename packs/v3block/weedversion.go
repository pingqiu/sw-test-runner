package v3block

import (
	"context"
	"fmt"

	tr "github.com/pingqiu/sw-test-runner"
)

// v3_weed_version: the store's version as the run's weed binary reports it
// (red: not yet written).
func v3WeedVersion(_ context.Context, _ *tr.ActionContext, _ tr.Action) (map[string]string, error) {
	return nil, fmt.Errorf("v3_weed_version: not written")
}

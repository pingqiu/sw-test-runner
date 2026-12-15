package v3block

import (
	"sort"
	"testing"
)

// Every action a random run can call has a runner deadline in the product
// description (actions.json: a declared action, or an exception for a Go
// handler). A handler without one fails at run time on the real product,
// never under a fake that answers it directly.
func TestEveryGeneratedActionHasARunnerDeadline(t *testing.T) {
	var names []string
	for name := range genHandlers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		d, err := runnerDeadline(name, map[string]string{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if d <= 0 {
			t.Errorf("%s: runner deadline %v", name, d)
		}
	}
}

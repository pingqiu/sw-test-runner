package v3block

import (
	"os"
	"regexp"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The L-8 scenario's budgets.json names every budget the overload judge
// requires (its BUDGET_KEYS): a missing one makes the judge refuse the
// invocation, so no step is judged.
func TestL8BudgetsNameEveryJudgeBudget(t *testing.T) {
	src, err := os.ReadFile("../../checkers/overload_judge.py")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)\nBUDGET_KEYS = \{(.*?)\n\}`).FindSubmatch(src)
	if block == nil {
		t.Fatal("no BUDGET_KEYS block in the overload judge")
	}
	var keys []string
	for _, m := range regexp.MustCompile(`(?m)^\s*'([a-z0-9_]+)':`).FindAllSubmatch(block[1], -1) {
		keys = append(keys, string(m[1]))
	}
	if len(keys) == 0 {
		t.Fatal("BUDGET_KEYS names no key")
	}
	s, err := tr.ParseFile(l8Scenario)
	if err != nil {
		t.Fatal(err)
	}
	budgets := ""
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if v, ok := a.Params["env.BUDGETS"]; ok {
				budgets = v
			}
		}
	}
	if budgets == "" {
		t.Fatal("no action writes the budgets (env.BUDGETS)")
	}
	for _, k := range keys {
		if !strings.Contains(budgets, `"`+k+`":`) {
			t.Errorf("the L-8 budgets lack %s (the overload judge's BUDGET_KEYS): %s", k, budgets)
		}
		if _, ok := s.Env[k]; !ok {
			t.Errorf("the L-8 env does not declare %s", k)
		}
	}
	// And no budget the judge does not read: a bound with no product rule
	// behind it (busy_clear_s_max: the pending list clears when it drains)
	// is no budget at all.
	known := map[string]bool{}
	for _, k := range keys {
		known[k] = true
	}
	for _, m := range regexp.MustCompile(`"([a-z0-9_]+)":`).FindAllStringSubmatch(budgets, -1) {
		if !known[m[1]] {
			t.Errorf("the L-8 budgets carry %s, which the overload judge does not read (not in BUDGET_KEYS)", m[1])
		}
	}
	if _, ok := s.Env["busy_clear_s_max"]; ok {
		t.Errorf("the L-8 env declares busy_clear_s_max: no product rule bounds a busy run")
	}
}

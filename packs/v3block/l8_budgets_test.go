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
}

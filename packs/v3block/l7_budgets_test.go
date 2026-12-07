package v3block

import (
	"os"
	"regexp"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The L-7 scenario's budgets.json names every budget the overload judge
// requires (its BUDGET_KEYS: a missing one makes the judge refuse the
// invocation, so no step is judged) and no key the judge does not read
// (busy_clear_s_max: no product rule bounds a busy run).
func TestL7BudgetsNameEveryJudgeBudgetAndNoOther(t *testing.T) {
	src, err := os.ReadFile("../../checkers/overload_judge.py")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)\nBUDGET_KEYS = \{(.*?)\n\}`).FindSubmatch(src)
	if block == nil {
		t.Fatal("no BUDGET_KEYS block in the overload judge")
	}
	known := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s*'([a-z0-9_]+)':`).FindAllSubmatch(block[1], -1) {
		known[string(m[1])] = true
	}
	if len(known) == 0 {
		t.Fatal("BUDGET_KEYS names no key")
	}
	s, err := tr.ParseFile(l7Scenario)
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
	for k := range known {
		if !strings.Contains(budgets, `"`+k+`":`) {
			t.Errorf("the L-7 budgets lack %s (the overload judge's BUDGET_KEYS): %s", k, budgets)
		}
		if _, ok := s.Env[k]; !ok {
			t.Errorf("the L-7 env does not declare %s", k)
		}
	}
	for _, m := range regexp.MustCompile(`"([a-z0-9_]+)":`).FindAllStringSubmatch(budgets, -1) {
		if !known[m[1]] {
			t.Errorf("the L-7 budgets carry %s, which the overload judge does not read (not in BUDGET_KEYS)", m[1])
		}
	}
	if _, ok := s.Env["busy_clear_s_max"]; ok {
		t.Errorf("the L-7 env declares busy_clear_s_max: no product rule bounds a busy run")
	}
}

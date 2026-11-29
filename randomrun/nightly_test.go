package randomrun

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

func TestNightlySeedsAreStableDistinctAndDerivedFromTheNightlySeed(t *testing.T) {
	a := NightlySeeds(20261127, 5)
	b := NightlySeeds(20261127, 5)
	for i := range a {
		if a[i] != b[i] {
			t.Fatal("not stable")
		}
		for j := range a {
			if i != j && a[i] == a[j] {
				t.Fatal("two runs share a seed")
			}
		}
	}
	if c := NightlySeeds(20261128, 5); c[0] == a[0] {
		t.Fatal("another night gave the same first seed")
	}
	// Pinned values: a run replays from (nightly, index) alone, so the function
	// may never change silently.
	if got := NightlySeeds(0, 1)[0]; got != 0xe220a8397b1dcdaf {
		t.Fatalf("splitmix64(0) = %#x", got)
	}
}

func coverageFile(t *testing.T, cells map[string]int, never []string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gen-coverage.json")
	b, _ := json.Marshal(map[string]any{"cells": cells, "cells_never_reached": never})
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNightPassesOnlyIfEveryRunPasses(t *testing.T) {
	ok1 := coverageFile(t, map[string]int{"write|up": 5}, []string{"move|up"})
	ok2 := coverageFile(t, map[string]int{"move|up": 1}, []string{"delete|new"})
	h, ck := historyFile(t, "C0,C6"), checksFile(t)
	all := []NightRun{{Index: 0, Exit: 0, Coverage: ok1, History: h, Checks: ck}, {Index: 1, Exit: 0, Coverage: ok2, History: h, Checks: ck}}
	rep := Judge(7, all)
	if rep.Verdict != "PASS" || rep.Runs[0].Verdict != "PASS" || rep.UnionCells["write|up"] != 5 {
		t.Fatalf("%+v", rep)
	}
	// A cell one run never reached but the other did is reached in the union.
	if len(rep.UnionNeverReached) != 1 || rep.UnionNeverReached[0] != "delete|new" {
		t.Fatalf("union never reached %v", rep.UnionNeverReached)
	}
	for name, runs := range map[string][]NightRun{
		"one run exits nonzero":   {{Exit: 0, Coverage: ok1, History: h, Checks: ck}, {Exit: 1, Coverage: ok2, History: h, Checks: ck}},
		"one run has no coverage": {{Exit: 0, Coverage: ok1, History: h, Checks: ck}, {Exit: 0, History: h, Checks: ck}},
		"a coverage file is bad":  {{Exit: 0, Coverage: ok1, History: h, Checks: ck}, {Exit: 0, Coverage: filepath.Join(t.TempDir(), "missing.json"), History: h, Checks: ck}},
		"no runs at all":          {},
	} {
		if r := Judge(7, runs); r.Verdict != "FAIL" {
			t.Errorf("%s: night %s", name, r.Verdict)
		}
	}
}

func writeJSON(t *testing.T, name string, v any) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	b, _ := json.Marshal(v)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// historyFile is a history whose gen_header names the checker set cs ("":
// none).
func historyFile(t *testing.T, cs string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "history.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	res := map[string]any{"generator": "x/1"}
	if cs != "" {
		res["checkers"] = cs
	}
	_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_header", Result: res})
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

func checksFile(t *testing.T, c6 ...string) string {
	return writeJSON(t, "checks.json", map[string]any{"C0": map[string]any{"findings": []string{}, "verdict": "PASS", "judged": 3},
		"C6": map[string]any{"findings": c6, "verdict": "PASS", "judged": 1}})
}

// A night with fault runs needs one run whose C6 resolved an unknown.
func TestNightWithFaultRunsNeedsAnUnknownResolved(t *testing.T) {
	plain := coverageFile(t, map[string]int{"write|up": 5}, nil)
	fault := writeJSON(t, "gen-coverage.json", map[string]any{"cells": map[string]int{"write|up": 5}, "fault_cells": map[string]int{"kill|p0": 1}})
	none, two := checksFile(t, "unknowns resolved: 0"), checksFile(t, "unknown v1 seq 9 resolved", "unknowns resolved: 2")
	h := historyFile(t, "C0")

	rep := Judge(7, []NightRun{{Exit: 0, Coverage: fault, Checks: none, History: h}, {Index: 1, Exit: 0, Coverage: fault, Checks: two, History: h}})
	if rep.Verdict != "PASS" || !rep.Runs[0].Faults || rep.Runs[0].UnknownsResolved != 0 || rep.Runs[1].UnknownsResolved != 2 {
		t.Fatalf("one fault run resolved two: %+v", rep)
	}
	// Red controls: fault runs, and no run resolved anything.
	for name, runs := range map[string][]NightRun{
		"every fault run resolved 0":    {{Exit: 0, Coverage: fault, Checks: none, History: h}, {Exit: 0, Coverage: plain, Checks: none, History: h}},
		"no checks.json":                {{Exit: 0, Coverage: fault, History: h}},
		"C6 without the count":          {{Exit: 0, Coverage: fault, Checks: checksFile(t, "unknown v1 seq 9 resolved"), History: h}},
		"a count that is not a number":  {{Exit: 0, Coverage: fault, Checks: checksFile(t, "unknowns resolved: two"), History: h}},
		"a checks.json that is no JSON": {{Exit: 0, Coverage: fault, Checks: writeJSON(t, "checks.json", "x"), History: h}},
	} {
		r := Judge(7, runs)
		// The unknowns rule's finding, once (a failing run adds its own line).
		n := 0
		for _, f := range r.Findings {
			if strings.Contains(f, "no run's C6 resolved an unknown") {
				n++
			}
		}
		if r.Verdict != "FAIL" || n != 1 {
			t.Errorf("%s: night %s %v", name, r.Verdict, r.Findings)
		}
	}
	// A night without fault runs does not need one.
	if r := Judge(7, []NightRun{{Exit: 0, Coverage: plain, Checks: none, History: h}}); r.Verdict != "PASS" || r.Runs[0].Faults {
		t.Fatalf("a night without faults: %+v", r)
	}
	// The count is read whatever the run's kind; a plain run's count also satisfies a night with fault runs.
	if r := Judge(7, []NightRun{{Exit: 0, Coverage: fault, Checks: none, History: h}, {Exit: 0, Coverage: plain, Checks: two, History: h}}); r.Verdict != "PASS" {
		t.Fatalf("%+v", r)
	}
}

// A run's required checker set (its header's checkers) must all be in its
// checks.json: one missing is "not run" and fails the run and the night; one
// present but not required is ignored.
func TestNightRequiresTheRunsCheckerSet(t *testing.T) {
	cov := coverageFile(t, map[string]int{"write|up": 1}, nil)
	ck := checksFile(t) // holds C0 and C6
	rep := Judge(7, []NightRun{{Exit: 0, Coverage: cov, History: historyFile(t, "C0"), Checks: ck}})
	if rep.Verdict != "PASS" || strings.Join(rep.Runs[0].Checkers, ",") != "C0" || len(rep.Runs[0].NotRun) != 0 {
		t.Fatalf("C6 present but not required must be ignored: %+v", rep)
	}
	rep = Judge(7, []NightRun{{Exit: 0, Coverage: cov, History: historyFile(t, "C0,C5,C6,MO"), Checks: ck}})
	r := rep.Runs[0]
	if rep.Verdict != "FAIL" || r.Verdict != "FAIL" || strings.Join(r.NotRun, ",") != "C5,MO" || r.Error != "not run: C5, MO" {
		t.Fatalf("a required checker missing: %+v", rep)
	}
	for name, run := range map[string]NightRun{
		"no checker set in the header": {Exit: 0, Coverage: cov, History: historyFile(t, ""), Checks: ck},
		"no history":                   {Exit: 0, Coverage: cov, Checks: ck},
		"no checks.json":               {Exit: 0, Coverage: cov, History: historyFile(t, "C0")},
		"a checks.json that is no JSON": {Exit: 0, Coverage: cov, History: historyFile(t, "C0"),
			Checks: writeJSON(t, "checks.json", "x")},
	} {
		if r := Judge(7, []NightRun{run}); r.Verdict != "FAIL" {
			t.Errorf("%s: night %s %+v", name, r.Verdict, r.Runs)
		}
	}
}

// The fault scenario's condition: every required checker PASSes with its
// own count above zero in every run; each run reports checker -> judged.
func TestNightRequiresEachCheckerToJudgeSomething(t *testing.T) {
	cov := coverageFile(t, map[string]int{"write|up": 1}, nil)
	h := historyFile(t, "C0,C6")
	checks := func(c0, c6 map[string]any) string {
		return writeJSON(t, "checks.json", map[string]any{"C0": c0, "C6": c6})
	}
	pass := map[string]any{"verdict": "PASS", "judged": 4}
	rep := Judge(7, []NightRun{{Exit: 0, Coverage: cov, History: h, Checks: checks(pass, map[string]any{"verdict": "PASS", "judged": 2})}})
	if rep.Verdict != "PASS" || rep.Runs[0].Judged["C0"] != 4 || rep.Runs[0].Judged["C6"] != 2 {
		t.Fatalf("green: %+v", rep.Runs[0])
	}
	for name, c := range map[string]struct {
		c6   map[string]any
		want string
	}{
		"judged 0":        {map[string]any{"verdict": "PASS", "judged": 0}, "C6 judged nothing"},
		"a missing count": {map[string]any{"verdict": "PASS"}, "C6 judged nothing"},
		"not PASS":        {map[string]any{"verdict": "UNKNOWN", "judged": 5}, "C6 verdict UNKNOWN"},
	} {
		r := Judge(7, []NightRun{{Exit: 0, Coverage: cov, History: h, Checks: checks(pass, c.c6)}})
		if r.Verdict != "FAIL" || r.Runs[0].Verdict != "FAIL" || !strings.Contains(r.Runs[0].Error, c.want) {
			t.Errorf("%s: %s, %q", name, r.Verdict, r.Runs[0].Error)
		}
	}
	// A checker not required may judge nothing.
	r := Judge(7, []NightRun{{Exit: 0, Coverage: cov, History: historyFile(t, "C0"), Checks: checks(pass, map[string]any{"verdict": "FAIL", "judged": 0})}})
	if r.Verdict != "PASS" {
		t.Fatalf("a checker outside the set decided the run: %+v", r.Runs[0])
	}
}

// A kill HIT is not an unknown: a kill that landed inside an operation may
// still have been answered ok. The unknowns rule stays its own line, on
// C6's count alone; the in-operation hits are reported beside it and never
// satisfy it. Red control: a night whose only "hits" are kills answered ok
// (hit cells reached, C6 resolved nothing) FAILs the unknowns rule. A store
// pause hit ends unknown and is placed by C6 by definition, so its run
// counts through C6's count, not through its hit cell.
func TestKillHitsNeverSatisfyTheUnknownsRule(t *testing.T) {
	h := historyFile(t, "C0")
	killsOK := writeJSON(t, "gen-coverage.json", map[string]any{"cells": map[string]int{"write|up": 5},
		"fault_cells": map[string]int{"kill|p0": 1, "kill_during|v3_op_write|hit": 1, "kill_during|v3_op_snapshot|hit": 1}})
	none := checksFile(t, "unknowns resolved: 0")
	rep := Judge(7, []NightRun{{Exit: 0, Coverage: killsOK, Checks: none, History: h}, {Index: 1, Exit: 0, Coverage: killsOK, Checks: none, History: h}})
	if rep.Verdict != "FAIL" || len(rep.Findings) != 1 || !strings.Contains(rep.Findings[0], "no run's C6 resolved an unknown") {
		t.Fatalf("kills answered ok satisfied the unknowns rule: %s %v", rep.Verdict, rep.Findings)
	}
	want := []string{
		"in-operation hit kill_during|v3_op_snapshot|hit: 2 in 2 of 2 runs (beside the unknowns rule, never toward it)",
		"in-operation hit kill_during|v3_op_write|hit: 2 in 2 of 2 runs (beside the unknowns rule, never toward it)",
	}
	if strings.Join(rep.InOp, "|") != strings.Join(want, "|") || rep.Runs[0].InOpHits["kill_during|v3_op_write|hit"] != 1 {
		t.Fatalf("in-operation lines %v, run hits %v", rep.InOp, rep.Runs[0].InOpHits)
	}
	// The store pause's run: its snapshot ended unknown and C6 placed it, so
	// C6's count is 1 and the rule holds, on that count.
	paused := writeJSON(t, "gen-coverage.json", map[string]any{"cells": map[string]int{"write|up": 5},
		"fault_cells": map[string]int{"kill|p0": 1, "store_pause|v3_op_snapshot|hit": 1}})
	rep = Judge(7, []NightRun{{Exit: 0, Coverage: killsOK, Checks: none, History: h}, {Index: 1, Exit: 0, Coverage: paused, Checks: checksFile(t, "unknowns resolved: 1"), History: h}})
	if rep.Verdict != "PASS" || len(rep.Findings) != 0 || len(rep.InOp) != 3 {
		t.Fatalf("a placed unknown: %s %v %v", rep.Verdict, rep.Findings, rep.InOp)
	}
	// And a store pause hit cell without C6's count does not satisfy it either.
	rep = Judge(7, []NightRun{{Exit: 0, Coverage: paused, Checks: none, History: h}})
	if rep.Verdict != "FAIL" {
		t.Fatalf("a hit cell alone satisfied the rule: %v", rep.Findings)
	}
}

// The union holds every cell any run reached, a fault cell too: a fault
// cell one run lists never reached and another run reached is reached in
// the union (red control: the union of before summed only the ordinary
// cells, and listed it never reached). And the night records why it
// FAILs: each failing run's line, with its index, seed and error.
func TestUnionHoldsAFaultCellAnyRunReached(t *testing.T) {
	h, ck := historyFile(t, "C0"), checksFile(t, "unknowns resolved: 1")
	hitCell := "kill_during|v3_op_write|hit"
	reached := writeJSON(t, "gen-coverage.json", map[string]any{"cells": map[string]int{"write|up": 5},
		"cells_never_reached": []string{}, "fault_cells": map[string]int{"kill|p0": 1, hitCell: 1}})
	missed := writeJSON(t, "gen-coverage.json", map[string]any{"cells": map[string]int{"write|up": 5},
		"cells_never_reached": []string{hitCell, "kill|p9"}, "fault_cells": map[string]int{"kill|p0": 1, "kill_during|v3_op_write|missed": 1}})
	rep := Judge(7, []NightRun{{Index: 0, Seed: 11, Exit: 0, Coverage: reached, Checks: ck, History: h}, {Index: 1, Seed: 12, Exit: 0, Coverage: missed, Checks: ck, History: h}})
	if rep.Verdict != "PASS" || rep.UnionFaultCells[hitCell] != 1 || slices.Contains(rep.UnionNeverReached, hitCell) {
		t.Fatalf("a hit one run reached: %s never %v fault cells %v", rep.Verdict, rep.UnionNeverReached, rep.UnionFaultCells)
	}
	if !slices.Equal(rep.UnionNeverReached, []string{"kill|p9"}) {
		t.Fatalf("a fault cell no run reached is never reached: %v", rep.UnionNeverReached)
	}
	// A night that lists a never-reached fault cell says that nights before
	// the fix overstated them.
	if len(rep.Findings) != 1 || !strings.HasPrefix(rep.Findings[0], "note: night verdicts before d105834") {
		t.Fatalf("the note: %v", rep.Findings)
	}
	// A failing run's reason is a night finding.
	rep = Judge(7, []NightRun{{Index: 0, Seed: 11, Exit: 0, Coverage: reached, Checks: ck, History: h}, {Index: 4, Seed: 15, Exit: 1, Coverage: reached, Checks: ck, History: h}})
	if rep.Verdict != "FAIL" || len(rep.Findings) != 1 || rep.Findings[0] != "run 4 (seed 15) FAILs: run exited 1" {
		t.Fatalf("the night's reason: %s %v", rep.Verdict, rep.Findings)
	}
}

// The night separates its failing checkers by kind (checks.json
// "fail_kind"): a coverage FAIL, or a count of zero, is coverage; a FAIL of
// kind violation, a FAIL from before the kinds, another verdict or a
// checker not run is a violation. Either fails the night.
func TestNightSeparatesViolationsFromCoverage(t *testing.T) {
	cov := coverageFile(t, map[string]int{"c": 1}, nil)
	pass := map[string]any{"verdict": "PASS", "judged": 3}
	checks := func(c3 map[string]any) string {
		return writeJSON(t, "checks.json", map[string]any{"C0": pass, "C3": c3})
	}
	h := historyFile(t, "C0,C3")
	rep := Judge(7, []NightRun{
		{Index: 0, Exit: 0, Coverage: cov, History: h, Checks: checks(map[string]any{"verdict": "FAIL", "judged": 0, "fail_kind": "coverage"})},
		{Index: 1, Exit: 0, Coverage: cov, History: h, Checks: checks(pass)},
		{Index: 2, Exit: 0, Coverage: cov, History: h, Checks: checks(map[string]any{"verdict": "FAIL", "judged": 4, "fail_kind": "violation"})},
		{Index: 3, Exit: 0, Coverage: cov, History: h, Checks: checks(map[string]any{"verdict": "FAIL", "judged": 89, "fail_kind": "coverage"})},
		{Index: 4, Exit: 0, Coverage: cov, History: h, Checks: checks(map[string]any{"verdict": "FAIL", "judged": 1})},
	})
	if want := "violations: 2 checkers (run-2 C3, run-4 C3); coverage: 2 checkers (run-0 C3, run-3 C3)"; rep.Summary != want {
		t.Fatalf("summary %q, want %q", rep.Summary, want)
	}
	if rep.Verdict != "FAIL" {
		t.Fatalf("a night with coverage fails counted: %s", rep.Verdict)
	}
	// Coverage alone still fails the night: a counted night needs both at zero.
	only := Judge(7, []NightRun{{Index: 0, Exit: 0, Coverage: cov, History: h, Checks: checks(map[string]any{"verdict": "FAIL", "judged": 5, "fail_kind": "coverage"})}})
	if only.Verdict != "FAIL" || only.Summary != "violations: 0 checkers; coverage: 1 checkers (run-0 C3)" {
		t.Fatalf("coverage only: %s %q", only.Verdict, only.Summary)
	}
	clean := Judge(7, []NightRun{{Index: 0, Exit: 0, Coverage: cov, History: h, Checks: checks(pass)}})
	if clean.Summary != "violations: 0 checkers; coverage: 0 checkers" {
		t.Fatalf("a clean night: %q", clean.Summary)
	}
}

// The night prints each run's pair hold (its coverage "pair_hold"), the
// longest hold also as a share of the run, so a hold that covers most of a
// short run shows; the dependency-kill cell is a fault cell of the union.
func TestNightPrintsThePairHoldAndUnionsTheDependencyKillCell(t *testing.T) {
	ck, h := checksFile(t, "unknowns resolved: 1"), historyFile(t, "C0")
	hold := map[string]any{"pairs": 2, "withheld_ops": 30, "withheld_draws": 12, "deflected_fault_targets": 1, "deflected_store_pause_detaches": 0,
		"longest_hold_ops": 240, "held_ops": 300, "learnt_ops": 300, "dependency_kills_in_hold": 2, "dependency_kills_outside_hold": 0}
	cov := func(n int) string {
		c := map[string]any{"cells": map[string]int{"c": 1}, "fault_cells": map[string]int{}, "cells_never_reached": []string{}, "pair_hold": hold}
		if n > 0 {
			c["fault_cells"] = map[string]int{"kill|restore_dependency_outside_pair_window": n}
		} else {
			c["cells_never_reached"] = []string{"kill|restore_dependency_outside_pair_window"}
		}
		return writeJSON(t, "gen-coverage.json", c)
	}
	rep := Judge(7, []NightRun{{Index: 0, Exit: 0, Coverage: cov(0), Checks: ck, History: h}})
	want := "run 0 pair hold: 2 pairs; withheld 30 operations in 12 draws; deflected 1 fault targets and 0 store-pause detaches; longest hold 240 ops (80% of 300); dependency kills 2 in a hold, 0 outside"
	if rep.Runs[0].HoldLine != want {
		t.Fatalf("hold line %q, want %q", rep.Runs[0].HoldLine, want)
	}
	if !slices.Contains(rep.UnionNeverReached, "kill|restore_dependency_outside_pair_window") {
		t.Fatalf("the cell missed by every run is not in the union's never reached: %v", rep.UnionNeverReached)
	}
	rep = Judge(7, []NightRun{{Index: 0, Exit: 0, Coverage: cov(0), Checks: ck, History: h}, {Index: 1, Exit: 0, Coverage: cov(1), Checks: ck, History: h}})
	if slices.Contains(rep.UnionNeverReached, "kill|restore_dependency_outside_pair_window") || rep.UnionFaultCells["kill|restore_dependency_outside_pair_window"] != 1 {
		t.Fatalf("one run reached it: %v %v", rep.UnionNeverReached, rep.UnionFaultCells)
	}
}

// A run whose history has no end record says what ended it: the history's
// last record (an operation never answered, a completion the runner's
// deadline ended) and the run's exit (a signal, an exit status), so a
// product that hung and a runner stop are told apart without the log.
func TestNightSaysWhatCutARunShort(t *testing.T) {
	hist := func(lines ...string) string {
		p := filepath.Join(t.TempDir(), "history.jsonl")
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	head := `{"seq":1,"kind":"observe","verb":"gen_header","result":{"checkers":"C0"}}`
	hung := hist(head, `{"seq":2,"kind":"invoke","verb":"write","volume":"v1"}`)
	timedOut := hist(head, `{"seq":2,"kind":"invoke","verb":"write","volume":"v1"}`, `{"seq":3,"kind":"complete","of":2,"verb":"write","outcome":"unknown","result":{"detail":"timeout after 150s"}}`)
	whole := hist(head, `{"seq":2,"kind":"end"}`)
	for name, c := range map[string]struct {
		r    NightRun
		want string
	}{
		"the product never answered, the run killed": {NightRun{History: hung, Exit: -1, Error: "signal: killed"},
			"an operation never answered: write v1 seq 2 is the history's last record; the run was ended by a signal: killed"},
		"a runner deadline, the run exited 1": {NightRun{History: timedOut, Exit: 1, Error: "exit status 1"},
			"a runner deadline: the last record, seq 3, completes seq 2 unknown (timeout after 150s); the run exited 1"},
		"a whole history": {NightRun{History: whole}, ""},
	} {
		if got := cutShort(c.r); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	rep := Judge(7, []NightRun{{Index: 0, Seed: 9, Exit: -1, Error: "signal: killed", History: hung, Coverage: coverageFile(t, map[string]int{"c": 1}, nil)}})
	if !slices.ContainsFunc(rep.Findings, func(f string) bool {
		return strings.HasPrefix(f, "run 0 (seed 9) cut short: an operation never answered")
	}) {
		t.Fatalf("the night does not say what cut the run short: %v", rep.Findings)
	}
}

// The night prints each run's C3 exempt directions (checks.json
// c3_exemption) with its hold line.
func TestNightPrintsTheC3ExemptDirections(t *testing.T) {
	h := historyFile(t, "C0,C3")
	ck := writeJSON(t, "checks.json", map[string]any{"C0": map[string]any{"verdict": "PASS", "judged": 3},
		"C3": map[string]any{"verdict": "PASS", "judged": 9, "exempt_directions": 1}})
	cov := writeJSON(t, "gen-coverage.json", map[string]any{"cells": map[string]int{"c": 1}, "pair_hold": map[string]any{"pairs": 2, "learnt_ops": 10}})
	rep := Judge(7, []NightRun{{Index: 0, Exit: 0, Coverage: cov, Checks: ck, History: h}})
	if l := rep.Runs[0].HoldLine; !strings.HasSuffix(l, "; C3 exempt directions 1") {
		t.Fatalf("hold line %q", l)
	}
	if e := rep.Runs[0].C3Exempt; e == nil || *e != 1 {
		t.Fatalf("C3 exempt %v", e)
	}
}

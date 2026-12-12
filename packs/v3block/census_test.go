package v3block

// The HEAD-write causes FM reads (checks.json net_cut write_causes and
// attach_causes) against the product's own census, checked by a machine.
//
// Two checks. The one that matters runs in every run that uses the lists:
// v3_census_check (census.go), a build-phase step against the product UNDER
// TEST; its controls are below, with a fake node. The other is the copy's own
// consistency check: at net_cut.causes_read_at, the commit the lists were
// copied from, the census rows (in table order) and the cause strings
// head_cause.go declares must be write_causes exactly, and every attach
// cause one of them. PRODUCT_SRC is a product checkout that has that commit;
// without it that check is SKIPPED, loudly, like the citation test.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

func loadNetCutCauses(t *testing.T) netCutCauses {
	t.Helper()
	nc, err := readNetCutCauses(checksJSON)
	if err != nil {
		t.Fatal(err)
	}
	return nc
}

func TestNetCutCausesMatchTheCensus(t *testing.T) {
	nc := loadNetCutCauses(t)
	src := os.Getenv("PRODUCT_SRC")
	if src == "" {
		t.Skip("PRODUCT_SRC is NOT SET: net_cut's HEAD-write causes are NOT compared with the product's census at causes_read_at. " +
			"Set PRODUCT_SRC to a seaweed-block checkout that has net_cut.causes_read_at (CI does).")
	}
	// The pin names its repository: the standalone seaweed-block (PRODUCT_SRC)
	// or the seaweedfs monorepo (PRODUCT_MONO_SRC), whose module root is
	// seaweed-block/.
	prefix := ""
	pin, ok := strings.CutPrefix(nc.ReadAt, "seaweed-block ")
	if !ok {
		if pin, ok = strings.CutPrefix(nc.ReadAt, "seaweedfs "); ok {
			if src = os.Getenv("PRODUCT_MONO_SRC"); src == "" {
				t.Skip("PRODUCT_MONO_SRC is NOT SET: net_cut's HEAD-write causes are NOT compared with the product's census at causes_read_at. " +
					"Set PRODUCT_MONO_SRC to a seaweedfs checkout that has net_cut.causes_read_at (CI does).")
			}
			prefix = "seaweed-block/"
		}
	}
	if !ok || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(pin) {
		t.Fatalf("net_cut.causes_read_at %q is not \"seaweed-block <40-hex commit>\" or \"seaweedfs <40-hex commit>\"", nc.ReadAt)
	}
	show := func(path string) []byte {
		path = prefix + path
		b, err := exec.Command("git", "-C", src, "show", pin+":"+path).Output()
		if err != nil {
			t.Fatalf("%s at %s (PRODUCT_SRC %s): %v", path, pin[:12], src, err)
		}
		return b
	}
	census, err := censusCauses(show(censusPath))
	if err != nil {
		t.Fatalf("%s at %s: %v", censusPath, pin[:12], err)
	}
	for _, d := range causeDrift(census, declaredCauses(string(show(headCausePath))), nc) {
		t.Errorf("at %s: %s", pin[:12], d)
	}
	t.Logf("%d census causes and %d attach causes checked at %s", len(census), len(nc.Attach), pin[:12])
}

// Red controls, without the product: a census with one extra cause, one
// missing, or reordered, a declaration that disagrees with the rows, and an
// attach cause outside the census are each caught, naming the cause; the
// matching lists pass.
func TestNetCutCauseDriftIsCaught(t *testing.T) {
	nc := loadNetCutCauses(t)
	same := append([]string(nil), nc.Write...)
	if d := causeDrift(same, same, nc); len(d) != 0 {
		t.Fatalf("the matching lists drift: %v", d)
	}
	extra := append(append([]string(nil), nc.Write...), "a-new-writer")
	swapped := append([]string(nil), nc.Write...)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	for name, c := range map[string]struct {
		census, declared []string
		want             string
	}{
		"a census with one extra cause":   {extra, extra, "new in the census, not in write_causes: a-new-writer"},
		"a census with one cause missing": {nc.Write[1:], nc.Write[1:], "gone from the census: " + nc.Write[0]},
		"a census reordered":              {swapped, swapped, "not the census rows' order"},
		"a declaration not the rows":      {same, extra, "declares and the census rows do not: a-new-writer"},
	} {
		if d := strings.Join(causeDrift(c.census, c.declared, nc), "; "); !strings.Contains(d, c.want) {
			t.Errorf("red control %s: %q, want %q", name, d, c.want)
		}
	}
	bad := nc
	bad.Attach = append(append([]string(nil), nc.Attach...), "attach-by-magic")
	if d := strings.Join(causeDrift(same, same, bad), "; "); !strings.Contains(d, "attach cause(s) not in the census: attach-by-magic") {
		t.Errorf("red control an attach cause outside the census: %q", d)
	}
}

// censusFiles is a product tree's two files, as the step cats them.
func censusNode(t *testing.T, causes, declared []string) *fakeNode {
	t.Helper()
	rows := make([]map[string]any, 0, len(causes))
	for _, c := range causes {
		rows = append(rows, map[string]any{"cause": c, "kind": "update", "may_change": []string{}})
	}
	b, err := json.Marshal(map[string]any{"schema_version": 1, "rows": rows})
	if err != nil {
		t.Fatal(err)
	}
	var g strings.Builder
	g.WriteString("package layout\n\nconst (\n")
	for i, c := range declared {
		g.WriteString("\tCauseX" + strings.Repeat("x", i) + " HeadWriteCause = \"" + c + "\"\n")
	}
	g.WriteString(")\n")
	return (&fakeNode{}).on(censusPath, ok(string(b))).on(headCausePath, ok(g.String()))
}

// The build-phase step, against the product under test: the matching census
// passes; one extra cause at the tested tree fails the step naming it; a
// cause gone fails naming it; an unreadable census fails; no product_src
// is refused.
func TestCensusCheckStepAgainstTheProductUnderTest(t *testing.T) {
	nc := loadNetCutCauses(t)
	run := func(n *fakeNode, params map[string]string) error {
		actx, _ := deadlineCtx(t, n)
		defer actx.History.Close()
		_, err := v3CensusCheck(context.Background(), actx, tr.Action{Node: "host", Params: params})
		return err
	}
	src := map[string]string{"product_src": "/p/seaweed-block"}
	green := censusNode(t, nc.Write, nc.Write)
	if err := run(green, src); err != nil {
		t.Fatalf("the matching census: %v", err)
	}
	if !green.issued("cat -- " + shellQuote("/p/seaweed-block/"+censusPath)) {
		t.Errorf("the census was not read from the tree under test: %v", green.calls)
	}
	extra := append(append([]string(nil), nc.Write...), "a-new-writer")
	err := run(censusNode(t, extra, extra), src)
	if err == nil || !strings.Contains(err.Error(), "new in the census, not in write_causes: a-new-writer") {
		t.Errorf("a census with one extra cause: %v", err)
	}
	err = run(censusNode(t, nc.Write[1:], nc.Write[1:]), src)
	if err == nil || !strings.Contains(err.Error(), "gone from the census: "+nc.Write[0]) {
		t.Errorf("a cause gone: %v", err)
	}
	if err := run((&fakeNode{}).on(headCausePath, ok("")), src); err == nil || !strings.Contains(err.Error(), censusPath) {
		t.Errorf("an unreadable census: %v", err)
	}
	if err := run(green, map[string]string{}); err == nil || !strings.Contains(err.Error(), "product_src is required") {
		t.Errorf("no product_src: %v", err)
	}
}

// The census step cannot be forgotten: a scenario using a net_cut fault
// (the typed step, or a generated run with fault_net_cut above 0, given or
// from env) with no v3_census_check before it is refused at load, naming
// it; the census step first, or no net_cut, loads; t8-netcut loads. Through
// the real parser and load check: a census step the engine may skip (when),
// whose failure it ignores (ignore_error), in a parallel phase (with the cut
// or before it) or in an always phase does not count, and the refusal names
// it and why.
func TestANetCutScenarioWithoutTheCensusStepIsRefusedAtLoad(t *testing.T) {
	r := tr.NewRegistry()
	RegisterPack(r)
	load := func(y string) []error {
		t.Helper()
		s, err := tr.Parse([]byte(y))
		if err != nil {
			t.Fatal(err)
		}
		return tr.ValidateVars(s, r)
	}
	const head = "name: %s\ntimeout: 1m\nenv: {n: \"%s\"}\ntopology: {nodes: {host: {is_local: true}}}\nphases:\n  - name: build\n    actions:\n"
	census := "      - {action: v3_census_check, node: host, product_src: /p}\n"
	cut := "      - {action: v3_op_fault_apply_net, node: host, failsafe_seconds: \"60\", max_cut_seconds: \"30\", barrier_seconds: \"65\"}\n"
	gen := "      - {action: v3_gen_run, node: host, fault_net_cut: \"{{ n }}\"}\n"
	for name, c := range map[string]struct {
		y      string
		refuse bool
	}{
		"a cut without the census":            {fmt.Sprintf(head, "nocensus", "0") + cut, true},
		"a cut before the census":             {fmt.Sprintf(head, "late", "0") + cut + census, true},
		"a generated run with net cuts":       {fmt.Sprintf(head, "gen", "2") + gen, true},
		"the census, then the cut":            {fmt.Sprintf(head, "ok", "0") + census + cut, false},
		"a generated run with no net cut":     {fmt.Sprintf(head, "gen0", "0") + gen, false},
		"a generated run with net cuts off":   {fmt.Sprintf(head, "genoff", "off") + gen, false},
		"a generated run with net cuts empty": {fmt.Sprintf(head, "genempty", "") + gen, false},
		"a generated run with net cuts given as off": {fmt.Sprintf(head, "genoff2", "2") +
			"      - {action: v3_gen_run, node: host, fault_net_cut: \"off\"}\n", false},
		// Only a census step whose failure stops the run before the cut counts.
		"a census the engine may skip (when), then the cut": {fmt.Sprintf(head, "skipped", "0") +
			"      - {action: v3_census_check, node: host, product_src: /p, when: {var: n, equals: \"0\"}}\n" + cut, true},
		"a census whose failure is ignored, then the cut": {fmt.Sprintf(head, "ignored", "0") +
			"      - {action: v3_census_check, node: host, product_src: /p, ignore_error: true}\n" + cut, true},
		"a census in a parallel phase with the cut": {fmt.Sprintf(head, "parallel", "0") + census + cut, true},
		"a census in a parallel phase, the cut after it": {fmt.Sprintf(head, "parallel2", "0") + census +
			"  - name: sequence\n    actions:\n" + cut, true},
		// the cut in a later ordinary phase: a cut in the always phase itself
		// is refused by its own rule (TestANetCutInAnAlwaysPhaseIsRefusedAtLoad)
		"a census in an always phase, then the cut": {fmt.Sprintf(head, "always", "0") + census +
			"  - name: sequence\n    actions:\n" + cut, true},
		"the census in its own sequential phase, the cut after it": {fmt.Sprintf(head, "ok2", "0") + census +
			"  - name: sequence\n    actions:\n" + cut, false},
	} {
		switch {
		case strings.HasPrefix(name, "a census in a parallel phase"):
			c.y = strings.Replace(c.y, "  - name: build\n", "  - name: build\n    parallel: true\n", 1)
		case strings.HasPrefix(name, "a census in an always phase"):
			c.y = strings.Replace(c.y, "  - name: build\n", "  - name: build\n    always: true\n", 1)
		}
		errs := load(c.y)
		got := strings.Join(func() []string {
			var out []string
			for _, e := range errs {
				out = append(out, e.Error())
			}
			return out
		}(), "; ")
		refused := strings.Contains(got, "uses a net_cut fault and no v3_census_check step comes before it")
		if refused != c.refuse {
			t.Errorf("%s: refused %v, want %v (%s)", name, refused, c.refuse, got)
		}
		if c.refuse && !strings.Contains(got, "scenario \"") {
			t.Errorf("%s: the refusal does not name the scenario: %s", name, got)
		}
		for prefix, why := range map[string]string{
			"a census the engine may skip": "carries when (n = \"0\"): the engine may skip it",
			"a census whose failure":       "carries ignore_error: its failure would not stop the run",
			"a census in a parallel phase": "sits in a parallel phase: it races the phase's other steps",
			"a census in an always phase":  "sits in an always phase",
		} {
			if strings.HasPrefix(name, prefix) && !strings.Contains(got, "a census step that does not gate it: phase \"build\" action 0 "+why) {
				t.Errorf("%s: the refusal does not name the census step and why: %s", name, got)
			}
		}
	}
	s, err := tr.ParseFile("../../scenarios/v3block/t8-netcut.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range netCutNeedsCensus(s) {
		t.Errorf("t8-netcut: %v", e)
	}
}

// A net_cut use in an always phase is refused at load whatever comes
// before it: the engine runs always phases after a failed phase, so a
// census step that failed would not stop it. Through the real parser and
// load check; a cut in an ordinary phase after the census, and an always
// phase with no cut, load.
func TestANetCutInAnAlwaysPhaseIsRefusedAtLoad(t *testing.T) {
	r := tr.NewRegistry()
	RegisterPack(r)
	load := func(y string) string {
		t.Helper()
		s, err := tr.Parse([]byte(y))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range tr.ValidateVars(s, r) {
			out = append(out, e.Error())
		}
		return strings.Join(out, "; ")
	}
	const head = "name: %s\ntimeout: 1m\nenv: {n: \"%s\"}\ntopology: {nodes: {host: {is_local: true}}}\nphases:\n  - name: build\n    actions:\n" +
		"      - {action: v3_census_check, node: host, product_src: /p}\n"
	later := func(always bool, step string) string {
		ph := "  - name: later\n"
		if always {
			ph += "    always: true\n"
		}
		return ph + "    actions:\n" + step
	}
	cut := "      - {action: v3_op_fault_apply_net, node: host, failsafe_seconds: \"60\", max_cut_seconds: \"30\", barrier_seconds: \"65\"}\n"
	gen := "      - {action: v3_gen_run, node: host, fault_net_cut: \"{{ n }}\"}\n"
	for name, c := range map[string]struct {
		y      string
		refuse bool
	}{
		"the census, then a cut in an always phase":           {fmt.Sprintf(head, "always", "0") + later(true, cut), true},
		"the census, then a generated cut in an always phase": {fmt.Sprintf(head, "alwaysgen", "2") + later(true, gen), true},
		"the census, then a cut in an ordinary phase":         {fmt.Sprintf(head, "ordinary", "0") + later(false, cut), false},
		"the census, then an always phase with no cut":        {fmt.Sprintf(head, "nocut", "off") + later(true, gen), false},
	} {
		got := load(c.y)
		refused := strings.Contains(got, "uses a net_cut fault in an always phase: the engine runs it after a failed phase")
		if refused != c.refuse {
			t.Errorf("%s: refused %v, want %v (%s)", name, refused, c.refuse, got)
		}
		if c.refuse && !strings.Contains(got, "phase \"later\", action 0") {
			t.Errorf("%s: the refusal does not name the step: %s", name, got)
		}
	}
}

// The census of the build of record (seaweedfs 8ac17a92, seaweed-block/):
// testdata/census-8ac17a92 holds its head-write-census.json and
// head_cause.go as read there. net_cut's lists agree with it, the check
// v3_census_check runs against the product under test (the L-6 run at that
// build stopped on it while write_causes lacked list-publish, list-advance
// and snapshot-delete-intent).
func TestNetCutCausesMatchTheBuildOfRecord(t *testing.T) {
	nc := loadNetCutCauses(t)
	raw, err := os.ReadFile("testdata/census-8ac17a92/head-write-census.json")
	if err != nil {
		t.Fatal(err)
	}
	decl, err := os.ReadFile("testdata/census-8ac17a92/head_cause.go.txt")
	if err != nil {
		t.Fatal(err)
	}
	census, err := censusCauses(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(census) != 21 {
		t.Fatalf("the build of record's census has %d rows, want 21", len(census))
	}
	for _, d := range causeDrift(census, declaredCauses(string(decl)), nc) {
		t.Errorf("at 8ac17a92: %s", d)
	}
}

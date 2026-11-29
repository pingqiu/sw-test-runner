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
	pin, ok := strings.CutPrefix(nc.ReadAt, "seaweed-block ")
	if !ok || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(pin) {
		t.Fatalf("net_cut.causes_read_at %q is not \"seaweed-block <40-hex commit>\"", nc.ReadAt)
	}
	show := func(path string) []byte {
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

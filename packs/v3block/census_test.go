package v3block

// The HEAD-write causes FM reads (checks.json net_cut write_causes and
// attach_causes) against the product's own census, checked by a machine
// rather than once by hand. At the commit net_cut.causes_read_at names, the
// census file's rows (head-write-census.json, in table order) and the cause
// strings declared in head_cause.go must be write_causes exactly, and every
// attach cause must be one of them.
//
// PRODUCT_SRC is a product checkout that has that commit. Without it the
// check is SKIPPED, loudly, like the citation test; CI sets it.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const (
	censusPath    = "core/frontend/chunkstore/layout/head-write-census.json"
	headCausePath = "core/frontend/chunkstore/layout/head_cause.go"
)

var headCauseConst = regexp.MustCompile(`(?m)^\s*Cause\w+\s+HeadWriteCause\s*=\s*"([^"]+)"`)

type netCutCauses struct {
	Write  []string `json:"write_causes"`
	Attach []string `json:"attach_causes"`
	ReadAt string   `json:"causes_read_at"`
}

func loadNetCutCauses(t *testing.T) netCutCauses {
	t.Helper()
	b, err := os.ReadFile("product/checks.json")
	if err != nil {
		t.Fatal(err)
	}
	var d struct {
		NetCut netCutCauses `json:"net_cut"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.NetCut.Write) == 0 || len(d.NetCut.Attach) == 0 {
		t.Fatalf("checks.json net_cut names no write_causes or attach_causes: %+v", d.NetCut)
	}
	return d.NetCut
}

// censusCauses reads the census rows' causes, in table order.
func censusCauses(raw []byte) ([]string, error) {
	var c struct {
		Rows []struct {
			Cause string `json:"cause"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(c.Rows))
	for _, r := range c.Rows {
		out = append(out, r.Cause)
	}
	return out, nil
}

// causeDrift lists every difference between the product's causes (the
// census rows in order, and the set head_cause.go declares) and checks.json's.
func causeDrift(census, declared []string, nc netCutCauses) []string {
	var bad []string
	if strings.Join(census, ",") != strings.Join(nc.Write, ",") {
		bad = append(bad, fmt.Sprintf("write_causes %v differ from the census rows %v", nc.Write, census))
	}
	a, b := append([]string(nil), census...), append([]string(nil), declared...)
	sort.Strings(a)
	sort.Strings(b)
	if strings.Join(a, ",") != strings.Join(b, ",") {
		bad = append(bad, fmt.Sprintf("the census rows %v and the causes %s declares %v differ", census, headCausePath, declared))
	}
	in := map[string]bool{}
	for _, c := range census {
		in[c] = true
	}
	for _, c := range nc.Attach {
		if !in[c] {
			bad = append(bad, fmt.Sprintf("attach cause %q is not in the census", c))
		}
	}
	return bad
}

func TestNetCutCausesMatchTheCensus(t *testing.T) {
	nc := loadNetCutCauses(t)
	src := os.Getenv("PRODUCT_SRC")
	if src == "" {
		t.Skip("PRODUCT_SRC is NOT SET: net_cut's HEAD-write causes are NOT compared with the product's census. " +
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
	if err != nil || len(census) == 0 {
		t.Fatalf("%s at %s: %v (%d rows)", censusPath, pin[:12], err, len(census))
	}
	var declared []string
	for _, m := range headCauseConst.FindAllStringSubmatch(string(show(headCausePath)), -1) {
		declared = append(declared, m[1])
	}
	for _, d := range causeDrift(census, declared, nc) {
		t.Errorf("at %s: %s", pin[:12], d)
	}
	t.Logf("%d census causes and %d attach causes checked at %s", len(census), len(nc.Attach), pin[:12])
}

// Red controls, without the product: a census with one extra cause, one
// missing, or reordered, a declaration that disagrees with the rows, and an
// attach cause outside the census are each caught; the matching lists pass.
func TestNetCutCauseDriftIsCaught(t *testing.T) {
	nc := loadNetCutCauses(t)
	same := append([]string(nil), nc.Write...)
	if d := causeDrift(same, same, nc); len(d) != 0 {
		t.Fatalf("the matching lists drift: %v", d)
	}
	extra := append(append([]string(nil), nc.Write...), "a-new-writer")
	swapped := append([]string(nil), nc.Write...)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	for name, c := range map[string]struct{ census, declared []string }{
		"a census with one extra cause":   {extra, extra},
		"a census with one cause missing": {nc.Write[1:], nc.Write[1:]},
		"a census reordered":              {swapped, swapped},
		"a declaration not the rows":      {same, extra},
	} {
		if len(causeDrift(c.census, c.declared, nc)) == 0 {
			t.Errorf("red control %s: not caught", name)
		}
	}
	bad := nc
	bad.Attach = append(append([]string(nil), nc.Attach...), "attach-by-magic")
	if len(causeDrift(same, same, bad)) == 0 {
		t.Error("red control an attach cause outside the census: not caught")
	}
}

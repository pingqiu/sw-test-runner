package v3block

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"gopkg.in/yaml.v3"
)

func isStoreSample(a tr.Action) bool {
	return a.Params["weed_master"] != "" && (a.Action == "v3_sample_resources" ||
		(a.Action == "v3_background" && a.Params["run"] == "v3_sample_resources"))
}

// samplesWithoutLayout names each direct or background sampler that samples the
// store (weed_master set) but names no store_replication: the sampler
// refuses it at run time (sample_resources.go: the layout the product's
// chunk assign asks for), so the scenario stops at its first sample.
func samplesWithoutLayout(phases []tr.Phase) []string {
	var bad []string
	for _, p := range phases {
		for i, a := range p.Actions {
			if isStoreSample(a) && a.Params["store_replication"] == "" {
				bad = append(bad, p.Name+"#"+strconv.Itoa(i))
			}
		}
	}
	return bad
}

func TestEveryStoreSampleNamesTheLayout(t *testing.T) {
	files, err := filepath.Glob("../../scenarios/v3block/*.yaml")
	if err != nil || len(files) < 10 {
		t.Fatalf("found %d scenario files (%v): the glob is wrong", len(files), err)
	}
	samples := 0
	var bad []string
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var sc tr.Scenario
		if err := yaml.Unmarshal(raw, &sc); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, p := range sc.Phases {
			for _, a := range p.Actions {
				if isStoreSample(a) {
					samples++
				}
			}
		}
		for _, s := range samplesWithoutLayout(sc.Phases) {
			bad = append(bad, filepath.Base(f)+": "+s)
		}
	}
	if samples < 5 {
		t.Fatalf("found %d store samples in the scenarios: the reader is wrong", samples)
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Errorf("store samples with no store_replication (refused at the first sample):\n  %s", strings.Join(bad, "\n  "))
	}
}

// The control: a store sample with no layout is found; one with it, or a
// sample of holders only (no weed_master), is not.
func TestStoreSampleWithoutTheLayoutIsFound(t *testing.T) {
	act := func(p map[string]string) tr.Action { return tr.Action{Action: "v3_sample_resources", Params: p} }
	for name, c := range map[string]struct {
		a    tr.Action
		want int
	}{
		"store, no layout":  {act(map[string]string{"weed_master": "127.0.0.1:1"}), 1},
		"store, its layout": {act(map[string]string{"weed_master": "127.0.0.1:1", "store_replication": "000"}), 0},
		"holders only":      {act(map[string]string{"volumes": "v001"}), 0},
	} {
		if got := samplesWithoutLayout([]tr.Phase{{Name: "s", Actions: []tr.Action{c.a}}}); len(got) != c.want {
			t.Errorf("%s: %v, want %d", name, got, c.want)
		}
	}
}

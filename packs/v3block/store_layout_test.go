package v3block

import (
	"slices"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// storeLayouts is a weed master's /dir/status with the product's layout
// full (collection "", replication 000, no writable volume) beside weed's
// own _meta collection, which still has writable volumes: the store an L-7
// run's 1x step read once it was full.
const storeLayouts = `{"Topology":{"Max":32,"Free":0,"DataCenters":[],"Layouts":[` +
	`{"replication":"000","ttl":"","writables":[],"collection":"","diskType":"hdd"},` +
	`{"replication":"000","ttl":"","writables":[8,9,17,18],"collection":"_meta","diskType":"hdd"},` +
	`{"replication":"001","ttl":"","writables":[21],"collection":"","diskType":"hdd"}]},"Version":"30GB 4.56"}`

// The store sample counts the writable volumes the product's assign can
// use: the layout of the product's own collection and replication (the
// build-of-record chunk config the scenario declares), not every layout
// the master lists. Another collection's or another replication's
// writable volumes are not the product's room.
func TestSampleResourcesCountsOnlyTheProductsLayout(t *testing.T) {
	for _, c := range []struct {
		collection, replication string
		want                    float64
	}{
		{"", "000", 0},
		{"_meta", "000", 4},
		{"", "001", 1},
		{"blk", "000", 0},
	} {
		t.Run(c.collection+"/"+c.replication, func(t *testing.T) {
			node := sampleHost()
			node.storeStatus = storeLayouts
			node.storeUsed = "1"
			node.storeFree = "1000"
			_, recs, err := sampleRun(t, node, map[string]string{"volumes": "v01 v02", "weed_master": "127.0.0.1:21000", "store_dir": "/w/weed/v",
				"store_collection": c.collection, "store_replication": c.replication}, nil,
				func(h *tr.History, tick int) { endBoth(h) })
			if err != nil {
				t.Fatal(err)
			}
			st := samples(recs, "store")
			if len(st) != 1 {
				t.Fatalf("store samples %v", st)
			}
			if st[0]["writable_volumes"] != c.want || st[0]["free_volumes"] != float64(0) {
				t.Errorf("writable_volumes %v free_volumes %v, want %v and 0", st[0]["writable_volumes"], st[0]["free_volumes"], c.want)
			}
			if st[0]["collection"] != c.collection || st[0]["replication"] != c.replication {
				t.Errorf("sample names collection %v replication %v, want %q %q", st[0]["collection"], st[0]["replication"], c.collection, c.replication)
			}
		})
	}
}

// A store sample with no declared replication is refused at the start:
// the layout it counts is the product's config, never a guess.
func TestSampleResourcesRefusesAStoreWithoutItsLayout(t *testing.T) {
	node := sampleHost()
	node.storeStatus = storeLayouts
	_, _, err := sampleRun(t, node, map[string]string{"volumes": "v01 v02", "weed_master": "127.0.0.1:21000", "store_dir": "/w/weed/v"}, nil,
		func(h *tr.History, tick int) { endBoth(h) })
	if err == nil || !strings.Contains(err.Error(), "store_replication") {
		t.Fatalf("err %v, want a refusal naming store_replication", err)
	}
}

// The L scenarios declare the product's chunk collection and replication
// once, pass them to the blockmaster (the volumes' chunk config) and give
// the same two to the store sample.
func TestLScenariosStoreSampleCountsTheProductsLayout(t *testing.T) {
	for _, path := range []string{l7Scenario, l8Scenario} {
		s, err := tr.ParseFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := s.Env["chunk_collection"]; !ok || s.Env["chunk_replication"] == "" {
			t.Errorf("%s: chunk_collection %q chunk_replication %q, want both declared", path, s.Env["chunk_collection"], s.Env["chunk_replication"])
		}
		master, samplers := 0, 0
		for _, ph := range s.Phases {
			for _, a := range ph.Actions {
				if cmd := a.Params["cmd"]; strings.Contains(cmd, `"$WORK/bin/blockmaster"`) {
					master++
					if !strings.Contains(cmd, `--chunk-collection "$CC" --chunk-replication "$CR"`) ||
						a.Params["env.CC"] != "{{ chunk_collection }}" || a.Params["env.CR"] != "{{ chunk_replication }}" {
						t.Errorf("%s: the blockmaster is not given the declared chunk collection and replication", path)
					}
				}
				if a.Params["weed_master"] != "" && a.Params["run"] == "v3_sample_resources" {
					samplers++
					if a.Params["store_collection"] != "{{ chunk_collection }}" || a.Params["store_replication"] != "{{ chunk_replication }}" {
						t.Errorf("%s: sampler store_collection %q store_replication %q, want the declared chunk config", path, a.Params["store_collection"], a.Params["store_replication"])
					}
				}
			}
		}
		if master != 1 || samplers == 0 {
			t.Errorf("%s: %d blockmaster launches, %d store samplers", path, master, samplers)
		}
	}
}

// lShellWords splits a shell command line as bash does for unexpanded
// words: a backslash-newline joins lines, a backslash quotes the next
// character, double and single quotes group (variables stay unexpanded).
func lShellWords(cmd string) []string {
	var words []string
	var cur strings.Builder
	in, quote := false, rune(0)
	rs := []rune(cmd)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case quote == '\'' && c != '\'':
			cur.WriteRune(c)
		case c == '\\' && quote != '\'' && i+1 < len(rs):
			i++
			if rs[i] != '\n' {
				cur.WriteRune(rs[i])
				in = true
			}
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote, in = c, true
		case quote == 0 && (c == ' ' || c == '\t' || c == '\n'):
			if in {
				words = append(words, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(c)
			in = true
		}
	}
	if in {
		words = append(words, cur.String())
	}
	return words
}

// The blockmaster gets the declared chunk collection and replication as
// flags it parses: its argv, as bash builds it, holds no positional word
// before them (Go's flag parsing stops at the first one and leaves the rest
// unread). Every phase of the L scenarios has actions.
func TestLScenariosBlockmasterParsesTheChunkFlags(t *testing.T) {
	for _, path := range []string{l7Scenario, l8Scenario} {
		s, err := tr.ParseFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, ph := range s.Phases {
			if len(ph.Actions) == 0 && ph.Include == "" {
				t.Errorf("%s: phase %q has no actions", path, ph.Name)
			}
			for _, a := range ph.Actions {
				cmd := a.Params["cmd"]
				i := strings.Index(cmd, `"$WORK/bin/blockmaster"`)
				if i < 0 {
					continue
				}
				words := lShellWords(cmd[i:])
				for j := 1; j < len(words); j++ {
					w := words[j]
					if !strings.HasPrefix(w, "--") {
						t.Errorf("%s: blockmaster word %d %q is positional (after %q): the flags after it are never parsed", path, j, w, words[j-1])
						break
					}
					if !strings.Contains(w, "=") && w != "--workspace-rpc" {
						j++ // the flag's value
					}
				}
				if !slices.Contains(words, "--chunk-collection") || !slices.Contains(words, "--chunk-replication") {
					t.Errorf("%s: blockmaster argv %q lacks the chunk flags", path, words)
				}
			}
		}
	}
}

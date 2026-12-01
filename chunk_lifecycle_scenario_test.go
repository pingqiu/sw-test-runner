package testrunner_test

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// chunk-lifecycle's weed volume server -max: derived from size_bytes (the
// volumes of weed_volume_size_mb the chunk store needs, a quarter of
// headroom and 8 spare, at least 600) unless weed_max_volumes overrides it.
// The derivation is the scenario's own step, run here as the engine runs
// it (sh), with the scenario's env. Red: a 1 TiB row needs 1024 volumes of
// 1024 MiB; the fixed 600 could not hold it.
func TestChunkLifecycleWeedMaxVolumes(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	s, err := tr.ParseFile("scenarios/public/chunk-lifecycle.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var derive, store *tr.Action
	for i := range s.Phases {
		for j := range s.Phases[i].Actions {
			a := &s.Phases[i].Actions[j]
			if a.SaveAs == "weed_max_volumes_used" {
				derive = a
			}
			if a.Action == "exec" && strings.Contains(a.Params["cmd"], "weed-volume") {
				store = a
			}
		}
	}
	if derive == nil || store == nil {
		t.Fatal("no step derives the volume server's -max (save_as weed_max_volumes_used), or no step starts it")
	}
	if store.Params["env.MAXV"] != "{{ weed_max_volumes_used }}" || !strings.Contains(store.Params["cmd"], "-max=$MAXV") ||
		!strings.Contains(store.Params["cmd"], `echo "weed volume -max $MAXV`) {
		t.Fatalf("the volume server does not start with the derived -max, or does not record it: %v", store.Params)
	}
	if !strings.Contains(store.Params["cmd"], "-volumeSizeLimitMB=$VMB") || store.Params["env.VMB"] != "{{ weed_volume_size_mb }}" {
		t.Fatal("the master's volume size is not the one the derivation divides by")
	}
	run := func(size, maxv string) (int, error) {
		c := exec.Command(sh, "-c", derive.Params["cmd"])
		c.Env = append(c.Environ(), "SIZE="+size, "MAXV="+maxv, "VMB="+s.Env["weed_volume_size_mb"])
		out, err := c.Output()
		if err != nil {
			return 0, err
		}
		return strconv.Atoi(strings.TrimSpace(string(out)))
	}
	if s.Env["weed_max_volumes"] != "auto" || s.Env["weed_volume_size_mb"] != "1024" {
		t.Fatalf("defaults weed_max_volumes %q, weed_volume_size_mb %q", s.Env["weed_max_volumes"], s.Env["weed_volume_size_mb"])
	}
	const gib = 1 << 30
	for _, c := range []struct {
		name       string
		size, maxv string
		want       int
	}{
		{"1 TiB, derived", strconv.Itoa(1024 * gib), "auto", 1288}, // 1024 volumes x 1.25 + 8
		{"1 TiB, empty", strconv.Itoa(1024 * gib), "", 1288},
		{"10 TiB, derived", strconv.Itoa(10240 * gib), "auto", 12808},
		{"256 GiB keeps 600", strconv.Itoa(256 * gib), "auto", 600},
		{"an explicit override", strconv.Itoa(1024 * gib), "2000", 2000},
		{"an explicit smaller override", strconv.Itoa(256 * gib), "300", 300},
	} {
		got, err := run(c.size, c.maxv)
		if err != nil || got != c.want {
			t.Errorf("%s: -max %d %v, want %d", c.name, got, err, c.want)
		}
		if size, _ := strconv.Atoi(c.size); (c.maxv == "auto" || c.maxv == "") && got < (size+1024*1024*1024-1)/(1024*1024*1024) {
			t.Errorf("%s: -max %d below the volumes the store needs", c.name, got)
		}
	}
	for _, bad := range []string{"many", "-5", "0"} {
		if _, err := run(strconv.Itoa(256*gib), bad); err == nil {
			t.Errorf("weed_max_volumes %q accepted", bad)
		}
	}
}

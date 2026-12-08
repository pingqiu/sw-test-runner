//go:build linux

package v3block

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

func TestL5ScenarioLaunchesMasterWithTheSameStoresAndChunkFlags(t *testing.T) {
	_, phases := l5Scenario(t)
	fixture := testkit.NewFixture(t)
	stub := filepath.Join(fixture.Dir(), "own.sh")
	record := filepath.Join(fixture.Dir(), "argv")
	if err := os.WriteFile(stub, []byte("printf '%s\\0' \"$@\" > \"$RECORD\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, action := range phases["master"].Actions {
		if action.Action != "exec" || !strings.Contains(action.Params["cmd"], "--cluster-spec") {
			continue
		}
		ctx, cancel := testkit.Deadline(t, t.Context(), 5*time.Second)
		defer cancel()
		work := filepath.Join(fixture.Dir(), "state with space")
		if err := os.MkdirAll(filepath.Join(work, "log"), 0o755); err != nil {
			t.Fatal(err)
		}
		child, err := testkit.StartChild(fixture, ctx, time.Second, testkit.Command{
			Name: "bash", Args: []string{"-c", action.Params["cmd"]},
			Env: append(os.Environ(), "OWN="+stub, "RECORD="+record, "WORK="+work, "MP=21003",
				"TOK=owner", "FG=21004", "CP=/l5", "SKEW=20s"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := child.Join(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		argv := strings.Split(strings.TrimSuffix(string(got), "\x00"), "\x00")
		split := slices.Index(argv, "--")
		want := []string{
			work + "/bin/blockmaster", "--listen", "127.0.0.1:21003",
			"--authority-store", work + "/master/authority", "--lifecycle-store", work + "/master/lifecycle",
			"--cluster-spec", work + "/cluster-spec.yaml", "--expected-slots-per-volume", "1",
			"--workspace-rpc", "--workspace-max-clock-skew", "20s", "--chunk-filer", "127.0.0.1:21004", "--chunk-path", "/l5",
		}
		if split < 0 || !slices.Equal(argv[split+1:], want) {
			t.Fatalf("launched argv:\n%q\nwant:\n%q", argv, want)
		}
		return
	}
	t.Fatal("missing blockmaster launch")
}

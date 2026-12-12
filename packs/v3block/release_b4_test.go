package v3block

import (
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

func TestReleaseB4ScenariosLoadWithPinnedInputs(t *testing.T) {
	registry := tr.NewRegistry()
	RegisterPack(registry)

	for _, mode := range []string{"upgrade", "density"} {
		t.Run(mode, func(t *testing.T) {
			scenario, err := tr.ParseFile("../../scenarios/v3block/release-b4-" + mode + ".yaml")
			if err != nil {
				t.Fatal(err)
			}
			scenario.Env["product_src_old"] = "/src/v113"
			scenario.Env["product_src_new"] = "/src/v114-rc"
			if errs := tr.ValidateVars(scenario, registry); len(errs) != 0 {
				t.Fatal(errs)
			}
		})
	}
}

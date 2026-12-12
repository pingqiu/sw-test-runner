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

// The declared device operations treat success as the default. Variable
// validation alone accepts the invalid explicit "ok" expectation.
func TestReleaseB4DensityUsesImplicitSuccess(t *testing.T) {
	scenario, err := tr.ParseFile("../../scenarios/v3block/release-b4-density.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range scenario.Phases {
		for _, action := range phase.Actions {
			if action.Params["expect"] == "ok" {
				t.Errorf("phase %q: %s must leave its success expectation implicit", phase.Name, action.Action)
			}
		}
	}
}

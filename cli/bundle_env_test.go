package cli

import (
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// A run's bundle names the run and the scenario it ran to the scenario's
// variables: run_id, bundle_dir, artifacts_dir, and scenario_file and
// scenario_sha256 (the scenario file and the hash of its content, as the
// bundle's manifest records them), so the run header can carry the run's
// identity into the history.
func TestBundleEnvNamesTheRunAndTheScenario(t *testing.T) {
	b := &tr.RunBundle{Dir: "/r/run-1", Manifest: tr.RunManifest{RunID: "run-1", ScenarioFile: "scenarios/v3block/x.yaml",
		ScenarioSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}
	env := map[string]string{"keep": "1"}
	bundleEnv(env, b)
	want := map[string]string{"keep": "1", "run_id": "run-1", "bundle_dir": "/r/run-1", "artifacts_dir": b.ArtifactsDir(),
		"scenario_file": "scenarios/v3block/x.yaml", "scenario_sha256": b.Manifest.ScenarioSHA256}
	if len(env) != len(want) {
		t.Fatalf("env %v, want %v", env, want)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
}

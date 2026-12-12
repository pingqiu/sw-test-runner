package v3block

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

func releaseB4UpgradeJudge(t *testing.T) tr.Phase {
	t.Helper()
	s, err := tr.ParseFile("../../scenarios/v3block/release-b4-upgrade.yaml")
	if err != nil {
		t.Fatal(err)
	}
	idx := map[string]int{}
	for i, ph := range s.Phases {
		idx[ph.Name] = i
	}
	judge, ok := idx["judge-blocks"]
	if !ok {
		t.Fatal("no judge-blocks phase")
	}
	if teardown, ok := idx["teardown"]; !ok || teardown > judge {
		t.Fatalf("the teardown (phase %d, present %v) must come before the judge (phase %d)", teardown, ok, judge)
	}
	ph := s.Phases[judge]
	if !ph.Always || len(ph.Actions) != 3 {
		t.Fatalf("judge-blocks: always=%v with %d actions, want an always phase of 3", ph.Always, len(ph.Actions))
	}
	return ph
}

// writeB4History writes a complete upgrade history: 1,024 blocks written,
// then read twice, on each of the two patterns.
func writeB4History(t *testing.T, path string) {
	t.Helper()
	var b strings.Builder
	seq := 0
	for _, step := range []struct{ verb, digest string }{
		{"write", "a"}, {"read", "a"}, {"read", "a"}, {"write", "b"}, {"read", "b"}, {"read", "b"},
	} {
		for lba := range 1024 {
			sum := strings.Repeat(step.digest, 64)
			args := map[string]any{"lba": lba}
			result := map[string]any{}
			if step.verb == "write" {
				args["sha256"] = sum
			} else {
				result["sha256"] = sum
			}
			for _, rec := range []map[string]any{
				{"seq": seq + 1, "kind": "invoke", "verb": step.verb, "volume": "v1", "args": args, "mono_ns": seq},
				{"seq": seq + 2, "kind": "complete", "of": seq + 1, "verb": step.verb, "volume": "v1", "outcome": "ok", "result": result, "mono_ns": seq + 1},
			} {
				line, _ := json.Marshal(rec)
				b.Write(append(line, '\n'))
			}
			seq += 2
		}
	}
	line, _ := json.Marshal(map[string]any{"seq": seq + 1, "kind": "end", "result": map[string]any{"open_invocations": 0}})
	b.Write(append(line, '\n'))
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An always phase runs every step even after one fails, so each judge step
// must refuse on its own: each step runs alone, as the scenario writes it,
// from a fresh state. With the certificate missing, another run's, or beside
// a stale proof and stale verdicts, it exits 3 and leaves neither the proof
// nor its output; with this run's certificate it publishes the proof and runs
// its judge (the block judge passes and the mismatch control is rejected on
// a complete run).
func TestReleaseB4UpgradeJudgeStepsRefuseWithoutThisRunsTeardown(t *testing.T) {
	ph := releaseB4UpgradeJudge(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not on PATH")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not on PATH")
	}
	runner, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	const token = "owner-token-1"
	for i, a := range ph.Actions {
		for _, state := range []string{"missing", "another run's", "stale proof", "valid"} {
			t.Run(fmt.Sprintf("step%d/%s", i, state), func(t *testing.T) {
				dir := t.TempDir()
				work, bundle, artifacts := filepath.Join(dir, "work"), filepath.Join(dir, "bundle"), filepath.Join(dir, "artifacts")
				for _, d := range []string{work, bundle, artifacts} {
					if err := os.MkdirAll(d, 0o755); err != nil {
						t.Fatal(err)
					}
				}
				writeB4History(t, filepath.Join(bundle, "history.jsonl"))
				switch state {
				case "another run's":
					os.WriteFile(filepath.Join(work, "teardown.certified"), []byte("owner-token-0\n"), 0o644)
				case "stale proof":
					os.WriteFile(filepath.Join(work, "teardown.certified"), []byte("owner-token-0\n"), 0o644)
					os.WriteFile(filepath.Join(artifacts, "teardown.json"), []byte(`{"teardown_certified": true, "token": "owner-token-1"}`), 0o644)
					for _, f := range []string{"checks.json", "block-verification.json", "mismatch-control.json"} {
						os.WriteFile(filepath.Join(artifacts, f), []byte(`{"verdict": "PASS", "failures": []}`), 0o644)
					}
				case "valid":
					os.WriteFile(filepath.Join(work, "teardown.certified"), []byte(token+"\n"), 0o644)
				}
				expand := strings.NewReplacer("{{ work }}", work, "{{ owner }}", token, "{{ runner_src }}", runner,
					"{{ bundle_dir }}", bundle, "{{ artifacts_dir }}", artifacts)
				{
					env := os.Environ()
					for k, v := range a.Params {
						if name, ok := strings.CutPrefix(k, "env."); ok {
							env = append(env, name+"="+expand.Replace(v))
						}
					}
					cmd := exec.Command(bash, "-c", expand.Replace(a.Params["cmd"]))
					cmd.Env = env
					out, err := cmd.CombinedOutput()
					code := 0
					var exit *exec.ExitError
					if errors.As(err, &exit) {
						code = exit.ExitCode()
					} else if err != nil {
						t.Fatal(err)
					}
					output := expand.Replace(a.Params["env.OUT"])
					_, proofErr := os.Stat(expand.Replace(a.Params["env.PROOF"]))
					_, outErr := os.Stat(output)
					step := fmt.Sprintf("step %d (%s)", i, filepath.Base(output))
					if state != "valid" {
						if code != 3 || proofErr == nil || outErr == nil {
							t.Errorf("%s: exit %d, proof present %v, output present %v; want exit 3 and neither: %s", step, code, proofErr == nil, outErr == nil, out)
						}
						return
					}
					if proofErr != nil {
						t.Errorf("%s: this run's certificate did not publish the proof: %s", step, out)
					}
					if i > 0 && (code != 0 || outErr != nil) {
						t.Errorf("%s: exit %d, output present %v on a complete run: %s", step, code, outErr == nil, out)
					}
				}
				if strings.HasSuffix(a.Params["env.OUT"], "/mismatch-control.json") {
					var control map[string]any
					raw, err := os.ReadFile(filepath.Join(artifacts, "mismatch-control.json"))
					if err != nil || json.Unmarshal(raw, &control) != nil || control["rejected"] != true || control["block"] != float64(1023) {
						t.Fatalf("the mismatch control on a complete run: %s, %v", raw, err)
					}
				}
			})
		}
	}
}

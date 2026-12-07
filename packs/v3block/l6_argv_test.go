package v3block

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// masterBoolFlags are the blockmaster flags the L-6 launch gives with no
// value; every other flag word takes the next word as its value.
var masterBoolFlags = map[string]bool{"--workspace-rpc": true}

// spawnedArgv runs a scenario step's cmd the way it runs (bash, line
// continuations and quoting included) with the owned-process script ($OWN)
// replaced by a stub that records each spawn's words, and every env.* of
// the step set to a placeholder; it returns the argv after "--" of the
// spawn named name.
func spawnedArgv(t *testing.T, a tr.Action, name string) []string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	out := filepath.ToSlash(filepath.Join(dir, "spawns"))
	stub := filepath.Join(dir, "own.sh")
	if err := os.WriteFile(stub, []byte("printf '%s\\0' \"$@\" >> \""+out+"\"\nprintf '\\n\\0' >> \""+out+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "-c", a.Params["cmd"])
	env := append(os.Environ(), "OWN="+filepath.ToSlash(stub))
	var keys []string
	for k := range a.Params {
		if v, ok := strings.CutPrefix(k, "env."); ok && v != "OWN" {
			keys = append(keys, v)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := "x-" + strings.ToLower(k)
		if k == "WORK" {
			v = filepath.ToSlash(filepath.Join(dir, "work"))
		}
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the step's cmd under the stub: %v\n%s", err, b)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range bytes.Split(raw, []byte("\n\x00")) {
		words := strings.Split(strings.TrimSuffix(string(rec), "\x00"), "\x00")
		// spawn WORK TOK NAME PORT -- argv...
		if len(words) > 5 && words[0] == "spawn" && words[3] == name && words[5] == "--" {
			return words[6:]
		}
	}
	t.Fatalf("no spawn of %s in %q", name, raw)
	return nil
}

// masterArgvError is why blockmaster's argv would not reach its chunk
// flags: Go's flag package stops at the first positional word, so any word
// that is neither a flag nor a value-taking flag's value, before
// --chunk-collection and --chunk-replication, leaves them unparsed.
func masterArgvError(argv []string) error {
	if len(argv) == 0 {
		return fmt.Errorf("no argv")
	}
	seen := map[string]bool{}
	for i := 1; i < len(argv); i++ {
		w := argv[i]
		if !strings.HasPrefix(w, "-") {
			return fmt.Errorf("positional word %q at %d: the flags after it (%s) are never parsed", w, i, strings.Join(argv[i+1:], " "))
		}
		name, _, inline := strings.Cut(w, "=")
		seen[name] = true
		if !inline && !masterBoolFlags[name] {
			i++ // its value
		}
	}
	for _, f := range []string{"--chunk-collection", "--chunk-replication"} {
		if !seen[f] {
			return fmt.Errorf("%s is not given", f)
		}
	}
	return nil
}

func l6MasterStep(t *testing.T) tr.Action {
	t.Helper()
	s, err := tr.ParseFile(l6Scenario)
	if err != nil {
		t.Fatal(err)
	}
	var found []tr.Action
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if strings.Contains(a.Params["cmd"], `"$WORK/bin/blockmaster"`) {
				found = append(found, a)
			}
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d blockmaster launches in %s, want 1", len(found), l6Scenario)
	}
	return found[0]
}

// L-6's blockmaster launch, run as it runs: its argv reaches
// --chunk-collection "$CC" and --chunk-replication "$CR" with no
// positional word before them (a stray word would make blockmaster ignore
// them and the store layout the samplers count would differ). Negative
// controls: a stray word injected before the chunk flags, or after the
// one value-less flag, fails the same check.
func TestL6BlockmasterArgvReachesItsChunkFlags(t *testing.T) {
	a := l6MasterStep(t)
	argv := spawnedArgv(t, a, "blockmaster")
	if err := masterArgvError(argv); err != nil {
		t.Fatalf("argv %q: %v", argv, err)
	}
	cc := strings.Index(strings.Join(argv, " "), "--chunk-collection x-cc --chunk-replication x-cr")
	if cc < 0 {
		t.Fatalf("argv %q: the chunk flags do not carry $CC and $CR", argv)
	}
	for name, edit := range map[string][2]string{
		"stray word before the chunk flags":  {`--chunk-path "$CP" \`, `--chunk-path "$CP" stray \`},
		"stray word after a value-less flag": {`--workspace-rpc --chunk-filer`, `--workspace-rpc stray --chunk-filer`},
	} {
		bad := a
		bad.Params = map[string]string{}
		for k, v := range a.Params {
			bad.Params[k] = v
		}
		if strings.Count(bad.Params["cmd"], edit[0]) != 1 {
			t.Fatalf("%s: the launch no longer holds %q", name, edit[0])
		}
		bad.Params["cmd"] = strings.Replace(bad.Params["cmd"], edit[0], edit[1], 1)
		if err := masterArgvError(spawnedArgv(t, bad, "blockmaster")); err == nil || !strings.Contains(err.Error(), "stray") {
			t.Errorf("%s: not caught (%v)", name, err)
		}
	}
}

package v3block

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const tlsScenario = "../../scenarios/v3block/t8-netcut-loss-tls.yaml"

func stepNames(as []tr.Action) []string {
	var out []string
	for _, a := range as {
		n := a.Action
		if a.Action == "exec" {
			n += ":" + strings.SplitN(strings.TrimSpace(a.Params["cmd"]), "\n", 2)[0]
		}
		for _, k := range []string{"volume", "dry_run", "host", "lbas", "process"} {
			if a.Params[k] != "" {
				n += " " + k + "=" + a.Params[k]
			}
		}
		out = append(out, n)
	}
	return out
}

// The TLS scenario's loss sequence is the local smoke's, with the identity
// probe after host 0 serves and its two gates at the end (the probe's
// answer, the audit log); there is no relay anywhere, the plan and the spec
// are the no-relay ones, and blockmaster listens on the veth's root end
// with the four TLS flags and its audit log.
func TestT8TLSScenarioIsTheLossSequenceWithoutTheRelay(t *testing.T) {
	s, err := tr.ParseFile(tlsScenario)
	if err != nil {
		t.Fatal(err)
	}
	loss, err := tr.ParseFile(lossScenario)
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	actions.RegisterSystemActions(r)
	RegisterPack(r)
	if n := runHeaders(s); n != 1 {
		t.Errorf("%d run headers, want exactly one", n)
	}
	if s.Env["checkers"] != "C0,FM" {
		t.Errorf("checkers %q, want C0,FM", s.Env["checkers"])
	}
	var master string
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if !r.Has(a.Action) {
				t.Errorf("phase %s: action %s is not registered", p.Name, a.Action)
			}
			for k, v := range a.Params {
				if strings.Contains(strings.ToLower(v), "relay") && !strings.HasPrefix(k, "cut_relay") {
					t.Errorf("phase %s: %s %s names a relay: %s", p.Name, a.Action, k, v)
				}
			}
			if (a.Action == "v3_run_plan" || a.Action == "v3_op_spec") && a.Params["cut_relay"] != "false" {
				t.Errorf("%s with the relay: %v", a.Action, a.Params)
			}
			if a.Action == "v3_run_header" && (a.Params["tls_fingerprints"] != "{{ tls_fingerprints }}" || a.Params["deviation"] != "{{ deviation }}" ||
				a.Params["variant"] != "{{ variant }}" || a.Params["gen_seed"] != "{{ gen_seed }}") {
				t.Errorf("the run header does not record the fingerprints: %v", a.Params)
			}
			if strings.Contains(a.Params["cmd"], "bin/blockmaster\" --listen") {
				master = a.Params["cmd"]
			}
		}
	}
	for _, w := range []string{"--listen $IP:$MP", `--tls-cert "$TLS/master.crt"`, `--tls-key "$TLS/master.key"`, `--tls-client-ca "$TLS/ca.crt"`,
		`--role-file "$TLS/roles"`, `--audit-log "$WORK/log/audit.jsonl"`} {
		if !strings.Contains(master, w) {
			t.Errorf("blockmaster without %s:\n%s", w, master)
		}
	}
	if s.Env["deviation"] != "one kernel; host 0 to master over a veth" || s.Env["master"] != "{{ cut_root_addr }}:{{ master_port }}" || s.Env["tls_dir"] != "{{ work }}/tls" {
		t.Errorf("env deviation %q master %q tls_dir %q", s.Env["deviation"], s.Env["master"], s.Env["tls_dir"])
	}
	got, want := stepNames(lossPhase(t, s, "sequence")), stepNames(lossPhase(t, loss, "sequence"))
	var probe int
	var rest []string
	for i, n := range got {
		if strings.HasPrefix(n, "v3_op_identity_probe") {
			probe = i
			continue
		}
		rest = append(rest, n)
	}
	if probe == 0 || got[probe-1] != "v3_op_observe volume=v1" || got[probe-2] != "v3_op_attach volume=v1" {
		t.Fatalf("the probe is not right after host 0 serves: %v", got)
	}
	if len(rest) != len(want)+2 || strings.Join(rest[:len(want)], "\n") != strings.Join(want, "\n") {
		t.Fatalf("sequence\n%s\nwant the loss sequence\n%s\nand two gates", strings.Join(rest, "\n"), strings.Join(want, "\n"))
	}
	if !strings.Contains(rest[len(want)], "$GOT\" = ok") || !strings.Contains(lossPhase(t, s, "sequence")[len(got)-1].Params["cmd"], "MoveWorkspace") {
		t.Fatalf("the gates: %v", rest[len(want):])
	}
}

// No key is collected or kept: nothing under tls_dir is a collect_path, the
// mint generates host 0's key inside its namespace with umask 077 and checks
// mode 0600, and the teardown removes every key, guarded.
func TestT8TLSScenarioKeepsKeysOutOfTheBundle(t *testing.T) {
	s, err := tr.ParseFile(tlsScenario)
	if err != nil {
		t.Fatal(err)
	}
	var mint, removal string
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if a.Action == "collect_path" && (strings.Contains(a.Params["path"], "tls") || strings.Contains(a.Params["path"], ".key")) {
				t.Errorf("phase %s collects %s", p.Name, a.Params["path"])
			}
			if a.SaveAs == "tls_fingerprints" {
				mint = a.Params["cmd"]
			}
			if p.Name == "teardown" && strings.Contains(a.Params["cmd"], ".key") {
				removal = a.Params["cmd"]
			}
		}
	}
	for _, w := range []string{"umask 077", `ip netns exec "$3" openssl req`, "chmod 600 ./*.key", `= 600 ] ||`, `mkdir -m 700 "$TLS" ||`, `echo "${TOK:?}" > "$TLS/.owner"`,
		`issue runner admin`, `issue "a-$v" node "$ns"`, `issue "b-$v" node`} {
		if !strings.Contains(mint, w) {
			t.Errorf("the mint lacks %s", w)
		}
	}
	if strings.Contains(mint, "cat ") {
		t.Errorf("the mint prints a file")
	}
	if !strings.Contains(removal, `rm -f -- "${TLS:?}"/*.key`) || !strings.Contains(removal, `ls "${TLS:?}"/*.key`) {
		t.Errorf("the teardown does not remove and check every key: %s", removal)
	}
	for _, p := range s.Phases {
		if p.Name == "teardown" && !p.Always {
			t.Error("the teardown is not always run")
		}
	}
}

// The audit gate against sample logs: an attempt by runner (admin) then its
// ok outcome passes; no attempt, an outcome before the attempt, or another
// caller fails.
func TestT8TLSScenarioAuditGate(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	s, err := tr.ParseFile(tlsScenario)
	if err != nil {
		t.Fatal(err)
	}
	seq := lossPhase(t, s, "sequence")
	gate := seq[len(seq)-1].Params["cmd"]
	const m = `"method":"/control.WorkspaceService/MoveWorkspace"`
	attempt := `{"time":"t","event":"attempt",` + m + `,"role":"admin","id":"runner","fingerprint":"f","result":"pending"}`
	okLine := `{"time":"t","event":"call",` + m + `,"role":"admin","id":"runner","fingerprint":"f","result":"ok"}`
	other := `{"time":"t","event":"attempt",` + m + `,"role":"admin","id":"alice","fingerprint":"f","result":"pending"}`
	for _, c := range []struct {
		name  string
		lines []string
		pass  bool
	}{
		{"attempt then ok", []string{`{"event":"reload"}`, attempt, okLine}, true},
		{"no attempt", []string{okLine}, false},
		{"ok before the attempt", []string{okLine, attempt}, false},
		{"another caller", []string{other, strings.Replace(okLine, "runner", "alice", 1)}, false},
		{"attempt, no outcome", []string{attempt}, false},
	} {
		p := filepath.Join(t.TempDir(), "audit.jsonl")
		if err := os.WriteFile(p, []byte(strings.Join(c.lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(sh, "-c", gate)
		cmd.Env = append(os.Environ(), "AUDIT="+filepath.ToSlash(p))
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.pass {
			t.Errorf("%s: %v %s", c.name, err, out)
		}
	}
}

// The mint itself (Linux, with openssl; host 0's namespace replaced by none):
// every role-file line is the guide's (sha256:<64 hex> <role> <id>), runner
// is admin and each host a node by its server id, every key is mode 0600,
// and the printed fingerprints name certificates only.
func TestT8TLSScenarioMint(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("key modes are Linux's")
	}
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("no openssl")
	}
	s, err := tr.ParseFile(tlsScenario)
	if err != nil {
		t.Fatal(err)
	}
	var mint string
	for _, a := range lossPhase(t, s, "build") {
		if a.SaveAs == "tls_fingerprints" {
			mint = a.Params["cmd"]
		}
	}
	dir := filepath.Join(t.TempDir(), "tls")
	cmd := exec.Command("bash", "-c", mint)
	cmd.Env = append(os.Environ(), "TLS="+dir, "TOK=tok", "IP=10.88.21.1", "NETNS=", "POOL=v1", "CUT=")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	roles, _ := os.ReadFile(filepath.Join(dir, "roles"))
	lines := strings.Split(strings.TrimSpace(string(roles)), "\n")
	want := []string{"admin runner", "node a-v1", "node b-v1"}
	for i, l := range lines {
		f := strings.Fields(l)
		if len(f) != 3 || !strings.HasPrefix(f[0], "sha256:") || len(f[0]) != 7+64 || i >= len(want) || f[1]+" "+f[2] != want[i] {
			t.Fatalf("roles %q", roles)
		}
	}
	keys, _ := filepath.Glob(filepath.Join(dir, "*.key"))
	if len(keys) != 5 {
		t.Fatalf("keys %v", keys)
	}
	for _, k := range keys {
		if st, err := os.Stat(k); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", k, st.Mode())
		}
	}
	for _, f := range strings.Fields(string(out)) {
		if strings.Contains(f, "key") || !strings.Contains(f, "=sha256:") {
			t.Errorf("fingerprint %q", f)
		}
	}
}

// The run's certificate directory, by its own commands against planted
// directories: the mint refuses a path that already exists and leaves it
// (and a key in it) unchanged; the teardown removes keys only from a
// directory whose .owner is this run's token, keeps its certificates, and
// leaves a planted directory (no mark, or another run's) unchanged.
func TestT8TLSScenarioKeyCustody(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	s, err := tr.ParseFile(tlsScenario)
	if err != nil {
		t.Fatal(err)
	}
	var mint, teardown string
	for _, a := range lossPhase(t, s, "build") {
		if a.SaveAs == "tls_fingerprints" {
			mint = a.Params["cmd"]
		}
	}
	for _, a := range lossPhase(t, s, "teardown") {
		if strings.Contains(a.Params["cmd"], ".key") {
			teardown = a.Params["cmd"]
		}
	}
	run := func(script, dir string) error {
		cmd := exec.Command(sh, "-c", script)
		cmd.Env = append(os.Environ(), "TLS="+filepath.ToSlash(dir), "TOK=tok", "IP=10.88.21.1", "NETNS=", "POOL=v1", "CUT=")
		return cmd.Run()
	}
	plant := func(owner string) string {
		d := filepath.Join(t.TempDir(), "tls")
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, f := range []string{"ca.key", "a-v1.key", "ca.crt"} {
			if err := os.WriteFile(filepath.Join(d, f), []byte("planted "+f), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if owner != "" {
			if err := os.WriteFile(filepath.Join(d, ".owner"), []byte(owner+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
	unchanged := func(name, d string, mark bool) {
		for _, f := range []string{"ca.key", "a-v1.key", "ca.crt"} {
			if b, err := os.ReadFile(filepath.Join(d, f)); err != nil || string(b) != "planted "+f {
				t.Errorf("%s: %s changed: %q %v", name, f, b, err)
			}
		}
		if _, err := os.Stat(filepath.Join(d, ".owner")); (err == nil) != mark {
			t.Errorf("%s: .owner present %v, want %v", name, err == nil, mark)
		}
	}
	// The mint on an existing directory: refused, nothing touched.
	d := plant("")
	if err := run(mint, d); err == nil {
		t.Error("the mint accepted an existing tls_dir")
	}
	unchanged("mint on a planted directory", d, false)
	// The teardown on a directory it did not acquire: left unchanged.
	d = plant("")
	if err := run(teardown, d); err != nil {
		t.Errorf("teardown on an unmarked directory failed: %v", err)
	}
	unchanged("teardown, no mark", d, false)
	d = plant("another-run")
	if err := run(teardown, d); err != nil {
		t.Errorf("teardown on another run's directory failed: %v", err)
	}
	unchanged("teardown, another run's mark", d, true)
	// The run's own directory: its keys removed, its certificate kept.
	d = plant("tok")
	if err := run(teardown, d); err != nil {
		t.Fatalf("teardown on the run's directory: %v", err)
	}
	if keys, _ := filepath.Glob(filepath.Join(d, "*.key")); len(keys) != 0 {
		t.Errorf("keys left: %v", keys)
	}
	if _, err := os.Stat(filepath.Join(d, "ca.crt")); err != nil {
		t.Errorf("the certificate was removed: %v", err)
	}
	// No directory at all: nothing to do.
	if err := run(teardown, filepath.Join(t.TempDir(), "none")); err != nil {
		t.Errorf("teardown without a directory: %v", err)
	}
}

// Found by the first Linux smoke: the dry run before the barrier is refused
// by design and declares it (C0 counted it unexpected); exec env values are
// expanded one level only, so every TLS step names the directory as
// {{ work }}/tls, the same as tls_dir (a nested {{ tls_dir }} reached the
// shell unexpanded).
func TestT8LossScenariosDeclareTheBarrierRefusalAndOneTLSDir(t *testing.T) {
	for _, f := range []string{lossScenario, tlsScenario} {
		s, err := tr.ParseFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var dry []tr.Action
		for _, a := range lossPhase(t, s, "sequence") {
			if a.Action == "v3_op_force_move" {
				dry = append(dry, a)
			}
		}
		if len(dry) != 3 || dry[0].Params["expect"] != "refused" || dry[1].Params["expect"] != "" || dry[2].Params["expect"] != "" {
			t.Errorf("%s: the force moves %+v: only the first (before the barrier) expects refused", f, dry)
		}
	}
	s, _ := tr.ParseFile(tlsScenario)
	if s.Env["tls_dir"] != "{{ work }}/tls" {
		t.Fatalf("tls_dir %q", s.Env["tls_dir"])
	}
	n := 0
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if v, ok := a.Params["env.TLS"]; ok {
				n++
				if v != "{{ work }}/tls" {
					t.Errorf("phase %s: env.TLS %q: a nested template is not expanded in exec env", p.Name, v)
				}
			}
		}
	}
	if n != 3 {
		t.Errorf("%d steps set env.TLS, want 3 (mint, master, teardown)", n)
	}
}

// Both loss scenarios pass the pack's load rule for a net_cut fault: the
// census of FM's HEAD-write causes runs in the build phase, before the cut
// (found by the smoke: without it the scenario is refused at load).
func TestT8LossScenariosRunTheCensusBeforeTheCut(t *testing.T) {
	for _, f := range []string{lossScenario, tlsScenario} {
		s, err := tr.ParseFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if errs := netCutNeedsCensus(s); len(errs) != 0 {
			t.Errorf("%s: %v", f, errs)
		}
	}
}

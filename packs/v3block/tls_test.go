package v3block

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

const tlsEnvPrefix = "env SW_BLOCK_TLS_CERT=/w/tls/runner.crt SW_BLOCK_TLS_KEY=/w/tls/runner.key SW_BLOCK_TLS_CA=/w/tls/ca.crt "

// With tls_dir set, every declared call of sw-block or v3ctl (each dials
// blockmaster) carries the runner's client certificate in SW_BLOCK_TLS_*;
// without it no call names one (the plaintext commands are unchanged: the
// equivalence tests hold them to the frozen references).
func TestTLSDirGivesTheCLIItsCertificate(t *testing.T) {
	for _, c := range []struct {
		action, bin string
		params      map[string]string
	}{
		{"v3_op_create", "/v3ctl", map[string]string{"volume": "v1"}},
		{"v3_op_snapshot_delete", "/sw-block", map[string]string{"volume": "v1", "name": "s1"}},
		{"v3_op_delete", "/sw-block", map[string]string{"volume": "v1"}},
	} {
		for _, tls := range []string{"/w/tls", ""} {
			r := runEq(t, blockActions.Handler(c.action), eqCase{name: c.action, params: c.params, vars: map[string]string{"tls_dir": tls}}, true)
			seen := false
			for _, call := range r.calls {
				i := strings.Index(call, "/w/bin"+c.bin)
				if i < 0 {
					continue
				}
				seen = true
				has := strings.HasSuffix(call[:i], tlsEnvPrefix)
				if tls != "" && !has {
					t.Errorf("%s tls_dir %q: %s called without the client certificate: %s", c.action, tls, c.bin, call)
				}
				if tls == "" && strings.Contains(call, "SW_BLOCK_TLS") {
					t.Errorf("%s without tls_dir names a certificate: %s", c.action, call)
				}
			}
			if !seen {
				t.Errorf("%s tls_dir %q: no %s call in %v", c.action, tls, c.bin, r.calls)
			}
		}
	}
}

// The runner's own calls of the CLI (the forced move, a workspace show, the
// v3ctl resolve) carry the same prefix; none without tls_dir.
func TestTLSDirGivesTheRunnersCallsTheCertificate(t *testing.T) {
	if got := (opEnv{tlsDir: "/w/tls"}).cliEnv(); got != tlsEnvPrefix {
		t.Fatalf("cliEnv %q", got)
	}
	if got := (opEnv{}).cliEnv(); got != "" {
		t.Fatalf("cliEnv without tls_dir %q", got)
	}
	for _, tls := range []string{"/w/tls", ""} {
		node := (&fakeNode{}).on("force-move", ok(fmPreviewNo))
		actx, _ := deadlineCtx(t, node)
		if tls != "" {
			actx.Vars["tls_dir"] = tls
		}
		if _, err := v3OpForceMove(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "dry_run": "true",
			"target_host": "b-v1", "target_data": "127.0.0.1:1", "target_ctrl": "127.0.0.1:2", "epoch": "3"}}); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		if got := node.issued(tlsEnvPrefix + "/w/bin/sw-block ops workspace force-move"); got != (tls != "") {
			t.Fatalf("tls_dir %q: prefixed force-move %v: %v", tls, got, node.calls)
		}
	}
}

// The holder's command line names its own certificate (CN = --server-id,
// operator-guide "Volume hosts"), key and the CA, only with tls_dir set.
func TestTLSDirGivesTheHolderItsCertificate(t *testing.T) {
	b, err := os.ReadFile("product/actions.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Actions []struct {
			Action  string `json:"action"`
			Process *struct {
				Argv []json.RawMessage `json:"argv"`
			} `json:"process"`
		} `json:"actions"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	want := `{"when":{"field":"config.tls_dir","not_equals":""},"words":["--master-tls-cert","{{config.tls_dir}}/{{volume.server}}.crt","--master-tls-key","{{config.tls_dir}}/{{volume.server}}.key","--master-ca","{{config.tls_dir}}/ca.crt"]}`
	for _, a := range f.Actions {
		if a.Action != "v3_op_attach" {
			continue
		}
		n := 0
		for _, w := range a.Process.Argv {
			var compact strings.Builder
			var v any
			_ = json.Unmarshal(w, &v)
			c, _ := json.Marshal(v)
			compact.Write(c)
			if strings.Contains(compact.String(), "master-tls") || strings.Contains(compact.String(), "master-ca") {
				n++
				if compact.String() != want {
					t.Fatalf("attach TLS words %s", compact.String())
				}
			}
		}
		if n != 1 {
			t.Fatalf("attach has %d TLS groups", n)
		}
		return
	}
	t.Fatal("no v3_op_attach")
}

// The two other runner-side calls of the master carry the prefix with
// tls_dir and none without: a workspace command (sw-block) and the master
// probe (v3ctl resolve).
func TestTLSDirGivesWorkspaceAndResolveTheCertificate(t *testing.T) {
	for _, tls := range []string{"/w/tls", ""} {
		e := opEnv{bin: "/w/bin", master: "10.88.21.1:21003", tlsDir: tls}
		node := (&fakeNode{}).on("ops workspace", ok("{}")).on("resolve", ok("{}"))
		_, _, _, _ = e.workspace(context.Background(), node, "v1", "show")
		_ = masterAnswers(context.Background(), node, e, "v1")
		for _, want := range []string{"/w/bin/sw-block ops workspace show", "/w/bin/v3ctl resolve --master"} {
			var call string
			for _, c := range node.calls {
				if strings.Contains(c, want) {
					call = c
				}
			}
			if call == "" {
				t.Fatalf("tls_dir %q: no call of %s in %v", tls, want, node.calls)
			}
			if has := strings.HasPrefix(call, tlsEnvPrefix); has != (tls != "") || (tls == "" && strings.Contains(call, "SW_BLOCK_TLS")) {
				t.Errorf("tls_dir %q: %s", tls, call)
			}
		}
	}
}

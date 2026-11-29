package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	tRG  = "rg-claude04-standing-20261120"
	tBox = "c04-standing"
	tSub = "11111111-2222-3333-4444-555555555555"
	tTok = "0123456789abcdef01234567"
)

type toolCall struct {
	dir, tool string
	args      []string
}

// fakeStanding replaces the external command boundary. failApply fails terraform apply; a plan whose -var-file
// contains FAILPLAN fails.
type fakeStanding struct {
	calls     []toolCall
	failApply bool
	rgExists  string
	// rgAll is what an untagged `az resource list` of the RG returns, taggedLeft what a list filtered by
	// --tag returns (both default "[]").
	rgAll, taggedLeft string
}

func (f *fakeStanding) native(_ context.Context, dir, tool string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, toolCall{dir, tool, append([]string(nil), args...)})
	j := strings.Join(args, " ")
	switch {
	case tool == "terraform" && args[0] == "apply" && f.failApply:
		return []byte("Error: timeout while waiting for create"), errors.New("exit 1")
	case tool == "terraform" && args[0] == "plan":
		for _, a := range args {
			if p, ok := strings.CutPrefix(a, "-var-file="); ok {
				if b, _ := os.ReadFile(p); bytes.Contains(b, []byte("FAILPLAN")) {
					return []byte("Error: No value for required variable"), errors.New("exit 1")
				}
			}
		}
	case tool == "terraform" && args[0] == "show":
		return []byte(`{"resource_changes":[{"address":"azurerm_linux_virtual_machine.box","change":{"actions":["create"]}}]}`), nil
	case tool == "az" && strings.HasPrefix(j, "group exists"):
		return []byte(f.rgExists), nil
	case tool == "az" && strings.HasPrefix(j, "resource list --tag "):
		if f.taggedLeft != "" {
			return []byte(f.taggedLeft), nil
		}
		return []byte("[]"), nil
	case tool == "az" && strings.HasPrefix(j, "resource list"):
		if f.rgAll != "" {
			return []byte(f.rgAll), nil
		}
		return []byte("[]"), nil
	case tool == "az" && strings.Contains(j, "get-instance-view"):
		return []byte(`{"instanceView":{"statuses":[{"code":"PowerState/deallocated"}]}}`), nil
	}
	return nil, nil
}

func writeVars(t *testing.T, extra string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "box.json")
	if err := os.WriteFile(p, []byte(`{"subscription_id":"`+tSub+`","resource_group_name":"`+tRG+`","name":"`+tBox+`"`+extra+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func setupStanding(t *testing.T) (*fakeStanding, string) {
	t.Helper()
	f := &fakeStanding{rgExists: "false"}
	home := t.TempDir()
	oldTool, oldOS, oldHome := standingTool, standingGOOS, standingHome
	standingTool, standingGOOS, standingHome = f.native, "linux", func() (string, error) { return home, nil }
	t.Cleanup(func() { standingTool, standingGOOS, standingHome = oldTool, oldOS, oldHome })
	return f, writeVars(t, "")
}

func standingRun(t *testing.T, args ...string) standingResult {
	t.Helper()
	var out bytes.Buffer
	run(append([]string{"standing"}, args...), &out)
	var r standingResult
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("%v: %v (%s)", args, err, out.String())
	}
	return r
}

var tModule = filepath.Join("..", "..", "provision", "standing")

func target(rg string) []string { return []string{"--name", tBox, "--resource-group", rg} }
func planArgs(vars string) []string {
	return append(append([]string{"plan"}, target(tRG)...), "--module", tModule, "--vars", vars)
}
func tokArgs(action string) []string {
	return append(append([]string{action}, target(tRG)...), "--launch-token", tTok)
}

func standingBox() string {
	home, _ := standingHome()
	return filepath.Join(home, ".local", "state", "seaweed-cloud", "standing", tBox)
}

// snapshot maps every regular file under dir (recursively) to its content.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			b, _ := os.ReadFile(p)
			out[p] = string(b)
		}
		return nil
	})
	return out
}

func sameSnapshot(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("%s changed %s", what, k)
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			t.Fatalf("%s created %s", what, k)
		}
	}
}

func TestClassifyPowerBillingOnlyWhenNotDeallocated(t *testing.T) {
	view := func(code string) []byte {
		return []byte(`{"instanceView":{"statuses":[{"code":"ProvisioningState/succeeded"},{"code":"` + code + `"}]}}`)
	}
	for _, c := range []struct{ code, state, billing string }{
		{"PowerState/deallocated", "deallocated", "no"},
		{"PowerState/deallocating", "deallocating", "no"},
		{"PowerState/running", "running", "yes"},
		{"PowerState/stopped", "stopped", "yes"}, // OS shutdown: allocated, compute still billing
		{"PowerState/weird", "weird", "UNKNOWN"},
	} {
		if s, b := classifyPower(view(c.code)); s != c.state || b != c.billing {
			t.Fatalf("%s: got %s/%s, want %s/%s", c.code, s, b, c.state, c.billing)
		}
	}
	if s, b := classifyPower([]byte(`{"instanceView":{"statuses":[]}}`)); s != "UNKNOWN" || b != "UNKNOWN" {
		t.Fatalf("no power status: got %s/%s", s, b)
	}
}

// Every refusal happens before the command boundary: zero tool calls.
func TestStandingRefusalsMakeNoToolCall(t *testing.T) {
	f, _ := setupStanding(t)
	other := filepath.Join(t.TempDir(), "other.json")
	_ = os.WriteFile(other, []byte(`{"subscription_id":"`+tSub+`","resource_group_name":"rg-claude04-standing-20261121","name":"`+tBox+`"}`), 0o600)
	for _, c := range []struct {
		args []string
		code string
	}{
		{nil, "USAGE"},
		{append([]string{"reboot"}, target(tRG)...), "USAGE"},
		{append([]string{"status"}, target("rg-codex02-azure-test-20261029")...), "USAGE"},
		{append([]string{"plan"}, target(tRG)...), "USAGE"},
		{append([]string{"apply"}, target(tRG)...), "REFUSED"},
		{append(append([]string{"destroy"}, target(tRG)...), "--launch-token", "xyz"), "REFUSED"},
		{append([]string{"status"}, target(tRG)...), "REFUSED"}, // nothing applied
		{tokArgs("apply"), "REFUSED"},                           // no eligible plan
		{tokArgs("destroy"), "REFUSED"},                         // nothing applied
		{planArgs(other), "REFUSED"},                            // vars name another RG
	} {
		if r := standingRun(t, c.args...); r.Code != c.code {
			t.Fatalf("%v: code %s (%s), want %s", c.args, r.Code, r.Reason, c.code)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("refusals reached the command boundary: %+v", f.calls)
	}
}

func TestStandingLifecycleArgvAndPinnedScope(t *testing.T) {
	f, vars := setupStanding(t)
	if r := standingRun(t, planArgs(vars)...); r.Code != "OK" || r.Generation != "g0001" {
		t.Fatalf("plan: %+v", r)
	}
	box := standingBox()
	work := filepath.Join(box, "g0001")
	pinned := "-var-file=" + filepath.Join(work, standingVarsFile)
	want := [][]string{
		{"init", "-input=false", "-no-color", "-backend=false"},
		{"plan", "-input=false", "-no-color", pinned, "-out=standing.tfplan"},
		{"show", "-json", "standing.tfplan"},
	}
	for i, w := range want {
		if strings.Join(f.calls[i].args, " ") != strings.Join(w, " ") || f.calls[i].dir != work {
			t.Fatalf("plan call %d: %+v, want %v in %s", i, f.calls[i], w, work)
		}
	}
	if b, err := os.ReadFile(filepath.Join(work, "main.tf")); err != nil || !bytes.Contains(b, []byte("features {}")) {
		t.Fatalf("module not copied with its provider block: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(box, standingCurrentFile)); string(b) != "g0001" || !exists(filepath.Join(work, standingReadyFile)) {
		t.Fatalf("CURRENT %q / READY after a completed plan", b)
	}
	n := len(f.calls)
	if r := standingRun(t, tokArgs("apply")...); r.Code != "OK" || r.Generation != "g0001" {
		t.Fatalf("apply: %+v", r)
	}
	if got := strings.Join(f.calls[n].args, " "); got != "apply -input=false -no-color standing.tfplan" || f.calls[n].dir != work {
		t.Fatalf("apply argv %q in %s: options must precede the saved plan", got, f.calls[n].dir)
	}
	// a different RG for the applied box is refused before any tool call
	n = len(f.calls)
	if r := standingRun(t, append([]string{"status"}, target("rg-claude04-standing-20261121")...)...); r.Code != "REFUSED" || len(f.calls) != n {
		t.Fatalf("wrong-RG status: %+v calls %d->%d", r, n, len(f.calls))
	}
	if r := standingRun(t, append([]string{"stop"}, target(tRG)...)...); r.Code != "OK" || r.Billing != "no" {
		t.Fatalf("stop: %+v", r)
	}
	if got := strings.Join(f.calls[n].args, " "); got != "vm deallocate --resource-group "+tRG+" --name "+tBox+" --subscription "+tSub+" --output json --only-show-errors" {
		t.Fatalf("stop argv %q", got)
	}
	n = len(f.calls)
	if r := standingRun(t, tokArgs("destroy")...); r.Code != "OK" {
		t.Fatalf("destroy: %+v", r)
	}
	if got := strings.Join(f.calls[n].args, " "); got != "destroy -input=false -no-color "+pinned+" -auto-approve" || f.calls[n].dir != work {
		t.Fatalf("destroy argv %q: must reuse the applied generation's pinned inputs", got)
	}
	if got := strings.Join(f.calls[n+1].args, " "); got != "group exists --name "+tRG+" --subscription "+tSub+" --output json --only-show-errors" {
		t.Fatalf("verify argv %q: must check the pinned RG in the pinned subscription", got)
	}
	if r := standingRun(t, planArgs(vars)...); r.Code != "OK" || r.Generation != "g0002" {
		t.Fatalf("plan after a verified destroy: %+v", r)
	}
}

// Invariant 1: apply binds exactly one successful plan generation; starting any re-plan, even one that fails,
// revokes the previous plan's eligibility; teardown is bound to the generation actually applied.
func TestStandingFailedReplanRevokesTheOldPlan(t *testing.T) {
	f, vars := setupStanding(t)
	standingRun(t, planArgs(vars)...) // A = g0001, eligible
	box := standingBox()
	genA := snapshot(t, filepath.Join(box, "g0001"))
	if r := standingRun(t, planArgs(writeVars(t, `,"vm_size":"FAILPLAN"`))...); r.Code != "FAILED" || r.Generation != "g0002" {
		t.Fatalf("failing re-plan B: %+v", r)
	}
	sameSnapshot(t, "failed re-plan B (generation A)", genA, snapshot(t, filepath.Join(box, "g0001")))
	if exists(filepath.Join(box, standingCurrentFile)) {
		t.Fatal("a failed re-plan must leave no CURRENT generation")
	}
	n := len(f.calls)
	if r := standingRun(t, tokArgs("apply")...); r.Code != "REFUSED" || len(f.calls) != n {
		t.Fatalf("apply after a failed re-plan must create nothing: %+v calls %d->%d", r, n, len(f.calls))
	}
	if r := standingRun(t, planArgs(vars)...); r.Code != "OK" || r.Generation != "g0003" {
		t.Fatalf("re-plan C: %+v", r)
	}
	n = len(f.calls)
	if r := standingRun(t, tokArgs("apply")...); r.Code != "OK" || r.Generation != "g0003" || f.calls[n].dir != filepath.Join(box, "g0003") {
		t.Fatalf("apply must use generation C: %+v in %s", r, f.calls[n].dir)
	}
	n = len(f.calls)
	if r := standingRun(t, tokArgs("destroy")...); r.Code != "OK" || f.calls[n].dir != filepath.Join(box, "g0003") ||
		strings.Join(f.calls[n].args, " ") != "destroy -input=false -no-color -var-file="+filepath.Join(box, "g0003", standingVarsFile)+" -auto-approve" {
		t.Fatalf("teardown must be bound to the applied generation C: %+v %+v", r, f.calls[n])
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// claude05 disposition (2): an unknown Lstat error on generation evidence is UNKNOWN (fail closed), never "absent".
func TestStandingEvidenceReadErrorIsUnknown(t *testing.T) {
	old := standingLstat
	t.Cleanup(func() { standingLstat = old })
	status := append([]string{"status"}, target(tRG)...)
	for _, c := range []struct {
		evidence string
		actions  [][]string // each must answer UNKNOWN with zero tool calls and no write
	}{
		{standingAttemptFile, [][]string{planArgs(""), tokArgs("apply"), tokArgs("destroy"), status}}, // the live-generation scan
		{standingIdentFile, [][]string{planArgs("")}},                                                 // plan's previous-identity check
		{standingReadyFile, [][]string{tokArgs("apply")}},                                             // apply eligibility
	} {
		standingLstat = old
		f, vars := setupStanding(t)
		standingRun(t, planArgs(vars)...)
		standingLstat = func(p string) (os.FileInfo, error) {
			if filepath.Base(p) == c.evidence {
				return nil, fs.ErrPermission
			}
			return os.Lstat(p)
		}
		before := snapshot(t, standingBox())
		n := len(f.calls)
		for _, a := range c.actions {
			if a[0] == "plan" {
				a = planArgs(vars)
			}
			if r := standingRun(t, a...); r.Code != "UNKNOWN" || len(f.calls) != n {
				t.Fatalf("%s read error: %s -> %+v, calls %d->%d", c.evidence, a[0], r, n, len(f.calls))
			}
		}
		sameSnapshot(t, c.evidence+" read error", before, snapshot(t, standingBox()))
	}
}

// CURRENT may only ever name a completed plan: a CURRENT naming a generation without READY is not eligible.
func TestStandingCurrentWithoutReadyIsNotEligible(t *testing.T) {
	f, vars := setupStanding(t)
	standingRun(t, planArgs(vars)...)
	box := standingBox()
	_ = os.Remove(filepath.Join(box, "g0001", standingReadyFile))
	n := len(f.calls)
	if r := standingRun(t, tokArgs("apply")...); r.Code != "REFUSED" || len(f.calls) != n {
		t.Fatalf("apply of a generation without READY: %+v calls %d->%d", r, n, len(f.calls))
	}
}

// Invariant 2: a missing receipt in a possibly-used generation is UNKNOWN: no create, no re-plan, no clean listing.
func TestStandingMissingReceiptAfterAttemptIsUnknown(t *testing.T) {
	f, vars := setupStanding(t)
	standingRun(t, planArgs(vars)...)
	f.failApply = true
	if r := standingRun(t, tokArgs("apply")...); r.Code != "UNRESOLVED" {
		t.Fatalf("failed apply: %+v", r)
	}
	f.failApply = false
	work := filepath.Join(standingBox(), "g0001")
	if err := os.Remove(filepath.Join(work, standingApplyFile)); err != nil {
		t.Fatal(err)
	}
	n := len(f.calls)
	if r := standingRun(t, tokArgs("apply")...); r.Code != "UNRESOLVED" || len(f.calls) != n {
		t.Fatalf("apply after a lost receipt: %+v calls %d->%d", r, n, len(f.calls))
	}
	if r := standingRun(t, planArgs(vars)...); r.Code != "UNRESOLVED" || len(f.calls) != n {
		t.Fatalf("plan after a lost receipt: %+v", r)
	}
	if r := standingRun(t, tokArgs("destroy")...); r.Code != "UNRESOLVED" {
		t.Fatalf("destroy + empty RG after a lost receipt must stay non-clean: %+v", r)
	}
	// Terraform state without any marker also counts as a used generation
	f2, vars2 := setupStanding(t)
	standingRun(t, planArgs(vars2)...)
	w2 := filepath.Join(standingBox(), "g0001")
	_ = os.WriteFile(filepath.Join(w2, "terraform.tfstate"), []byte(`{}`), 0o600)
	n = len(f2.calls)
	if r := standingRun(t, tokArgs("apply")...); r.Code != "UNRESOLVED" || len(f2.calls) != n {
		t.Fatalf("apply over leftover state: %+v", r)
	}
}

func TestStandingUnresolvedCreateIsNeverClosedByAnEmptyObservation(t *testing.T) {
	f, vars := setupStanding(t)
	standingRun(t, planArgs(vars)...)
	f.failApply = true
	if r := standingRun(t, tokArgs("apply")...); r.Code != "UNRESOLVED" {
		t.Fatalf("failed apply: %+v", r)
	}
	f.failApply = false
	if r := standingRun(t, tokArgs("destroy")...); r.Code != "UNRESOLVED" {
		t.Fatalf("destroy after unresolved create must stay non-clean: %+v", r)
	}
	n := len(f.calls)
	if r := standingRun(t, tokArgs("apply")...); r.Code != "UNRESOLVED" || len(f.calls) != n {
		t.Fatalf("apply after unresolved must refuse without a tool call (no blind retry): %+v", r)
	}
	if r := standingRun(t, planArgs(vars)...); r.Code != "UNRESOLVED" || len(f.calls) != n {
		t.Fatalf("plan after unresolved: %+v", r)
	}
}

// A second plan against an applied box must not touch anything, and the box stays destroyable.
func TestStandingReplanNeverOverwritesAnAppliedBox(t *testing.T) {
	f, vars := setupStanding(t)
	standingRun(t, planArgs(vars)...)
	if r := standingRun(t, tokArgs("apply")...); r.Code != "OK" {
		t.Fatalf("apply: %+v", r)
	}
	box := standingBox()
	before := snapshot(t, box)
	n := len(f.calls)
	if r := standingRun(t, planArgs(writeVars(t, `,"vm_size":"Standard_D2s_v5"`))...); r.Code != "REFUSED" || len(f.calls) != n {
		t.Fatalf("re-plan of an applied box: %+v, calls %d->%d", r, n, len(f.calls))
	}
	sameSnapshot(t, "re-plan of an applied box", before, snapshot(t, box))
	if r := standingRun(t, tokArgs("apply")...); r.Code != "REFUSED" || len(f.calls) != n {
		t.Fatalf("second apply of an applied box: %+v", r)
	}
	if r := standingRun(t, tokArgs("destroy")...); r.Code != "OK" {
		t.Fatalf("applied box must stay destroyable: %+v", r)
	}
}

// An unreadable or unknown receipt fails closed: never retry, never clean.
func TestStandingUnreadableReceiptFailsClosed(t *testing.T) {
	for _, receipt := range []string{"not json", `{"state":"weird"}`} {
		f, vars := setupStanding(t)
		standingRun(t, planArgs(vars)...)
		_ = os.WriteFile(filepath.Join(standingBox(), "g0001", standingApplyFile), []byte(receipt), 0o600)
		n := len(f.calls)
		if r := standingRun(t, tokArgs("apply")...); r.Code != "UNRESOLVED" || len(f.calls) != n {
			t.Fatalf("%q: apply %+v calls %d->%d", receipt, r, n, len(f.calls))
		}
		if r := standingRun(t, planArgs(vars)...); r.Code != "UNRESOLVED" || len(f.calls) != n {
			t.Fatalf("%q: plan %+v", receipt, r)
		}
		if r := standingRun(t, tokArgs("destroy")...); r.Code != "UNRESOLVED" {
			t.Fatalf("%q: destroy + empty RG must stay non-clean: %+v", receipt, r)
		}
	}
}

// codex01 P2 fixture: a viable module and a real read error on the newest generation's identity: the guard alone
// refuses, with zero tool calls and nothing written.
func TestStandingUnreadableIdentityRefusesAViablePlan(t *testing.T) {
	f, vars := setupStanding(t)
	standingRun(t, planArgs(vars)...)
	box := standingBox()
	ident := filepath.Join(box, "g0001", standingIdentFile)
	_ = os.Remove(ident)
	if err := os.Mkdir(ident, 0o700); err != nil { // reading a directory fails: a real read error
		t.Fatal(err)
	}
	before := snapshot(t, box)
	n := len(f.calls)
	if r := standingRun(t, planArgs(vars)...); r.Code != "REFUSED" || len(f.calls) != n {
		t.Fatalf("plan over an unreadable identity: %+v calls %d->%d", r, n, len(f.calls))
	}
	sameSnapshot(t, "plan over an unreadable identity", before, snapshot(t, box))
}

// The pinned tfvars must be the reviewed bytes naming the pinned identity before any mutation.
func TestStandingPinnedVarsDriftRefused(t *testing.T) {
	f, vars := setupStanding(t)
	standingRun(t, planArgs(vars)...)
	if r := standingRun(t, tokArgs("apply")...); r.Code != "OK" {
		t.Fatalf("apply: %+v", r)
	}
	_ = os.WriteFile(filepath.Join(standingBox(), "g0001", standingVarsFile), []byte(`{"subscription_id":"`+tSub+`","resource_group_name":"rg-claude04-standing-20261121","name":"`+tBox+`"}`), 0o600)
	n := len(f.calls)
	for _, a := range [][]string{tokArgs("destroy"), append([]string{"status"}, target(tRG)...)} {
		if r := standingRun(t, a...); r.Code != "REFUSED" || len(f.calls) != n {
			t.Fatalf("%v with drifted pinned vars: %+v calls %d->%d", a, r, n, len(f.calls))
		}
	}
}

func TestStandingModuleConfiguresProvider(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "provision", "standing", "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?s)provider "azurerm" \{\s*features \{\}\s*subscription_id\s*= var\.subscription_id\s*resource_provider_registrations = "none"\s*\}`)
	if !re.Match(b) {
		t.Fatal(`main.tf must configure provider "azurerm" { features {} subscription_id = var.subscription_id resource_provider_registrations = "none" }`)
	}
	if bytes.Contains(b, []byte("identity {")) {
		t.Fatal("the box must hold no identity")
	}
}

// The idle guard script from cloud-init, run with stubbed ss/find/systemctl/logger.
func TestStandingIdleGuardFailsClosed(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bash idle guard runs on Linux")
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "provision", "standing", "cloud-init.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)standing-idle-guard\n    permissions: "0755"\n    content: \|\n(.*?)\n  - path:`).FindSubmatch(b)
	if m == nil {
		t.Fatal("idle guard script not found")
	}
	script := strings.ReplaceAll(regexp.MustCompile(`(?m)^      `).ReplaceAllString(string(m[1]), ""), "${idle_minutes}", "60")
	script = strings.ReplaceAll(script, "$${", "${")
	dir := t.TempDir()
	guard := filepath.Join(dir, "guard")
	stubs := filepath.Join(dir, "bin")
	_ = os.MkdirAll(stubs, 0o755)
	_ = os.WriteFile(guard, []byte(script), 0o755)
	realFind, _ := exec.LookPath("find")
	for name, body := range map[string]string{
		"ss":        `[ -n "${SS_FAIL:-}" ] && exit 1; printf '%s' "${SS_OUT:-}"`,
		"find":      `[ -n "${FIND_FAIL:-}" ] && exit 1; exec ` + realFind + ` "$@"`,
		"systemctl": `echo "$*" >> "$STUB_LOG"`,
		"logger":    `echo "logger $*" >> "$STUB_LOG"`,
	} {
		_ = os.WriteFile(filepath.Join(stubs, name), []byte("#!/bin/bash\n"+body+"\n"), 0o755)
	}
	for _, c := range []struct {
		name     string
		stale    bool
		job      bool
		env      []string
		poweroff bool
	}{
		{"first run of a boot starts the clock", false, false, nil, false},
		{"stale clock, no activity", true, false, nil, true},
		{"stale clock, job marker", true, true, nil, false},
		{"stale clock, ssh session", true, false, []string{"SS_OUT=ESTAB 0 0 10.0.0.4:22 192.0.2.1:5000"}, false},
		{"stale clock, ss fails", true, false, []string{"SS_FAIL=1"}, false},
		{"stale clock, marker scan fails", true, false, []string{"FIND_FAIL=1"}, false},
	} {
		runDir := filepath.Join(t.TempDir(), "run")
		_ = os.MkdirAll(runDir, 0o755)
		if c.stale {
			st := filepath.Join(runDir, "last-active")
			_ = os.WriteFile(st, nil, 0o644)
			old := time.Now().Add(-2 * time.Hour)
			_ = os.Chtimes(st, old, old)
		}
		if c.job {
			_ = os.WriteFile(filepath.Join(runDir, "job-ci"), nil, 0o644)
		}
		log := filepath.Join(t.TempDir(), "log")
		cmd := exec.Command("bash", guard)
		cmd.Env = append(append(os.Environ(), "PATH="+stubs+":"+os.Getenv("PATH"), "STANDING_RUN_DIR="+runDir, "STUB_LOG="+log), c.env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: guard exit %v: %s", c.name, err, out)
		}
		got, _ := os.ReadFile(log)
		if strings.Contains(string(got), "poweroff") != c.poweroff {
			t.Fatalf("%s: poweroff=%v, want %v (log %q)", c.name, !c.poweroff, c.poweroff, got)
		}
	}
}

// The controller reaper deallocates exactly the boxes reported "stopped" (powered off by the idle guard, still billing).
func TestStandingReaperDeallocatesOnlyStoppedBoxes(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bash reaper runs on Linux")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	fake := filepath.Join(dir, "seaweed-cloud")
	_ = os.WriteFile(fake, []byte(`#!/bin/bash
echo "$*" >> "`+log+`"
case "$2:$4" in
  status:a) echo '{"power_state":"stopped","code":"OK"}' ;;
  status:b) echo '{"power_state":"running","code":"OK"}' ;;
  status:c) echo '{"code":"UNKNOWN"}' ;;
  status:d) [ "$6" = --shared-rg ] && echo '{"power_state":"stopped","code":"OK"}' || echo '{"code":"USAGE"}' ;;
  stop:a) echo '{"power_state":"deallocated","code":"OK"}' ;;
  stop:d) [ "$6" = --shared-rg ] && echo '{"power_state":"deallocated","code":"OK"}' ;;
esac
`), 0o755)
	cmd := exec.Command("bash", filepath.Join("..", "..", "provision", "standing", "reaper.sh"), fake, "a:rg-a-standing-20261121", "b:rg-b-standing-20261121", "c:rg-c-standing-20261121", "d:seaweedfs-lab:shared")
	cmd.Env = append(os.Environ(), "REAP_ONCE=1", "REAP_STATE="+filepath.Join(dir, "state"))
	out, err := cmd.CombinedOutput()
	if err != nil { // c is UNKNOWN once: logged, not yet an alert (REAP_ALERT_AFTER default 3)
		t.Fatalf("reaper: %v: %s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "state", "last")); len(b) == 0 {
		t.Fatal("reaper must stamp its last pass for the cost line")
	}
	calls, _ := os.ReadFile(log)
	var stops []string
	for _, l := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		if strings.HasPrefix(l, "standing stop") {
			stops = append(stops, l)
		}
	}
	if len(stops) != 2 || stops[0] != "standing stop --name a --resource-group rg-a-standing-20261121" || stops[1] != "standing stop --name d --resource-group seaweedfs-lab --shared-rg" {
		t.Fatalf("reaper must deallocate only the stopped boxes a and d (d in a shared RG, with --shared-rg): %q (output %s)", stops, out)
	}
}

// claude06 F2: repeated UNKNOWN status or a failing deallocate must not stay silent: ALERT and exit 3 after
// REAP_ALERT_AFTER consecutive passes; a later good pass resets the count.
func TestStandingReaperAlertsOnRepeatedFailure(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bash reaper runs on Linux")
	}
	dir := t.TempDir()
	mode := filepath.Join(dir, "mode")
	fake := filepath.Join(dir, "seaweed-cloud")
	_ = os.WriteFile(fake, []byte(`#!/bin/bash
m=$(cat "`+mode+`")
case "$2:$m" in
  status:fail) echo '{"power_state":"stopped","code":"OK"}' ;;
  stop:fail) echo '{"code":"FAILED","reason":"az vm deallocate: throttled"}'; exit 2 ;;
  status:good) echo '{"power_state":"deallocated","code":"OK"}' ;;
esac
`), 0o755)
	pass := func(m string) (string, int) {
		_ = os.WriteFile(mode, []byte(m), 0o644)
		cmd := exec.Command("bash", filepath.Join("..", "..", "provision", "standing", "reaper.sh"), fake, "a:rg-a-standing-20261121")
		cmd.Env = append(os.Environ(), "REAP_ONCE=1", "REAP_ALERT_AFTER=2", "REAP_STATE="+filepath.Join(dir, "state"))
		out, _ := cmd.CombinedOutput()
		return string(out), cmd.ProcessState.ExitCode()
	}
	if out, rc := pass("fail"); rc != 0 || strings.Contains(out, "ALERT") || !strings.Contains(out, "FAILED") {
		t.Fatalf("first failed stop: rc %d, want 0, logged FAILED, no ALERT yet: %s", rc, out)
	}
	if out, rc := pass("fail"); rc != 3 || !strings.Contains(out, "ALERT a: 2 consecutive") {
		t.Fatalf("second failed stop: rc %d, want 3 with ALERT: %s", rc, out)
	}
	if out, rc := pass("good"); rc != 0 || strings.Contains(out, "ALERT") {
		t.Fatalf("a good pass must reset the count: rc %d: %s", rc, out)
	}
}

// A shared, existing RG (--shared-rg): the box is the resources tagged standing_box=NAME. Plan refuses unless
// the module will not create the RG; actions refuse a flag that differs from the pinned identity; destroy verifies
// only the box's tagged resources and never lists, deletes or judges the RG's other resources. Control: an
// untagged resource of someone else stays in the RG, and a check of the whole RG would call that NOT_CLEAN.
func TestStandingSharedRGTouchesOnlyTheBoxsTaggedResources(t *testing.T) {
	f, _ := setupStanding(t)
	const shared = "seaweedfs-lab"
	vars := filepath.Join(t.TempDir(), "box.json")
	write := func(extra string) {
		if err := os.WriteFile(vars, []byte(`{"subscription_id":"`+tSub+`","resource_group_name":"`+shared+`","name":"`+tBox+`"`+extra+`}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	plan := func(flags ...string) standingResult {
		return standingRun(t, append([]string{"plan", "--name", tBox, "--resource-group", shared, "--module", tModule, "--vars", vars}, flags...)...)
	}
	write(`,"create_resource_group":false`)
	if r := plan(); r.Code != "USAGE" {
		t.Fatalf("a shared RG name without --shared-rg: %+v; want USAGE", r)
	}
	write(``)
	if r := plan("--shared-rg"); r.Code != "REFUSED" || !strings.Contains(r.Reason, "create_resource_group = false") {
		t.Fatalf("--shared-rg without create_resource_group=false: %+v", r)
	}
	write(`,"create_resource_group":true`)
	if r := plan("--shared-rg"); r.Code != "REFUSED" {
		t.Fatalf("--shared-rg with create_resource_group=true: %+v", r)
	}
	write(`,"create_resource_group":false`)
	if r := plan("--shared-rg"); r.Code != "OK" {
		t.Fatalf("shared plan: %+v", r)
	}
	act := func(action string, flags ...string) standingResult {
		args := []string{action, "--name", tBox, "--resource-group", shared}
		if action == "apply" || action == "destroy" {
			args = append(args, "--launch-token", tTok)
		}
		return standingRun(t, append(args, flags...)...)
	}
	if r := act("apply", "--shared-rg"); r.Code != "OK" {
		t.Fatalf("shared apply: %+v", r)
	}
	n := len(f.calls)
	if r := act("status"); r.Code != "USAGE" || len(f.calls) != n {
		t.Fatalf("status without --shared-rg on a shared box: %+v (calls %d->%d)", r, n, len(f.calls))
	}
	f.rgExists = "true" // the shared RG stays
	f.rgAll = `[{"name":"other-team-vm","tags":{}},{"name":"` + tBox + `","tags":{"standing_box":"` + tBox + `"}}]`
	f.taggedLeft = `[{"name":"` + tBox + `-nic","resourceGroup":"SEAWEEDFS-LAB","tags":{"standing_box":"` + tBox + `"}}]`
	if r := act("destroy", "--shared-rg"); r.Code != "NOT_CLEAN" || !strings.Contains(r.Reason, "standing_box="+tBox) {
		t.Fatalf("a tagged resource left after destroy: %+v; want NOT_CLEAN naming the tag", r)
	}
	// the box's resources are gone from the shared RG; other-team-vm (untagged) stays there, and a box of the
	// same name in another RG is not this box
	f.taggedLeft = `[{"name":"` + tBox + `","resourceGroup":"rg-other-20261129","tags":{"standing_box":"` + tBox + `"}}]`
	n = len(f.calls)
	r := act("destroy", "--shared-rg")
	if r.Code != "OK" {
		t.Fatalf("shared destroy with only an untagged resource of someone else left: %+v; want OK (a whole-RG check would say NOT_CLEAN)", r)
	}
	var azCalls []string
	for _, c := range f.calls[n:] {
		if c.tool == "az" {
			azCalls = append(azCalls, strings.Join(c.args, " "))
		}
	}
	if len(azCalls) != 1 || azCalls[0] != "resource list --tag standing_box="+tBox+" --subscription "+tSub+" --output json --only-show-errors" {
		t.Fatalf("shared destroy's az calls %q; want exactly the tag-filtered list", azCalls)
	}
	for _, c := range f.calls {
		if j := strings.Join(c.args, " "); c.tool == "az" && (strings.Contains(j, "delete") || strings.HasPrefix(j, "group ")) {
			t.Fatalf("an az call touched the shared RG itself: %q", j)
		}
	}
}

// The --shared-rg flag must match the pinned identity on every action. With an RG name valid in either mode (the
// dedicated pattern), the first parse check passes, so only the pinned-mode guard can refuse: a shared box asked
// without the flag, and a dedicated box asked with it, are refused before any tool call.
func TestStandingSharedRGFlagMustMatchThePinnedIdentity(t *testing.T) {
	f, _ := setupStanding(t)
	shared := writeVars(t, `,"create_resource_group":false`)
	if r := standingRun(t, append(planArgs(shared), "--shared-rg")...); r.Code != "OK" {
		t.Fatalf("shared plan on a dedicated-pattern RG: %+v", r)
	}
	if r := standingRun(t, append(tokArgs("apply"), "--shared-rg")...); r.Code != "OK" {
		t.Fatalf("shared apply: %+v", r)
	}
	n := len(f.calls)
	if r := standingRun(t, append([]string{"status"}, target(tRG)...)...); r.Code != "REFUSED" || !strings.Contains(r.Reason, "shared_rg=true") || len(f.calls) != n {
		t.Fatalf("status without --shared-rg on a shared box: %+v (calls %d->%d)", r, n, len(f.calls))
	}

	g, vars := setupStanding(t) // a dedicated box
	if r := standingRun(t, planArgs(vars)...); r.Code != "OK" {
		t.Fatalf("plan: %+v", r)
	}
	if r := standingRun(t, tokArgs("apply")...); r.Code != "OK" {
		t.Fatalf("apply: %+v", r)
	}
	n = len(g.calls)
	if r := standingRun(t, append(append([]string{"status"}, target(tRG)...), "--shared-rg")...); r.Code != "REFUSED" || !strings.Contains(r.Reason, "shared_rg=false") || len(g.calls) != n {
		t.Fatalf("status with --shared-rg on a dedicated box: %+v (calls %d->%d)", r, n, len(g.calls))
	}
}

// Any valid Azure RG name, one character included, is accepted with --shared-rg; a name ending in a period, or one
// over 90 characters, is not; without --shared-rg only the dedicated pattern is.
func TestStandingSharedRGNameBoundaries(t *testing.T) {
	for _, c := range []struct {
		rg     string
		shared bool
		want   bool
	}{
		{"a", true, true}, {"seaweedfs-lab", true, true}, {"Lab_(1).x", true, true}, {strings.Repeat("a", 90), true, true},
		{"a.", true, false}, {strings.Repeat("a", 91), true, false}, {"", true, false}, {"a b", true, false},
		{"seaweedfs-lab", false, false}, {tRG, false, true}, {tRG, true, true},
	} {
		if got := standingRGAllowed(c.rg, c.shared); got != c.want {
			t.Errorf("standingRGAllowed(%q, %v) = %v; want %v", c.rg, c.shared, got, c.want)
		}
	}
}

// az1-disks.sh decides where the test groups' roots go, and refuses rather than guess: a failed lsblk, more than
// two local NVMe disks, or (with none) a /mnt that is not a mounted disk separate from the OS disk all refuse, so
// the test store never lands on the OS disk. Stubs stand in for lsblk and findmnt; no disk is touched.
func TestStandingGroupDiskDecision(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bash disk decision runs on Linux")
	}
	bin := t.TempDir()
	// lsblk: the disk list (-dn), or one device's NAME and PKNAME by major:minor (-ndP) from a fixed table:
	// 8:1 sda1 and 8:2 sda2 are partitions of the OS disk sda, 8:17 sdb1 is the temporary disk's partition.
	_ = os.WriteFile(filepath.Join(bin, "lsblk"), []byte(`#!/bin/bash
[ -n "$LSBLK_FAIL" ] && exit 1
if [ "$1" = -ndP ]; then
  case "$4" in
    /dev/block/8:1) echo 'NAME="sda1" PKNAME="sda"';;
    /dev/block/8:2) echo 'NAME="sda2" PKNAME="sda"';;
    /dev/block/8:17) echo 'NAME="sdb1" PKNAME="sdb"';;
    *) exit 32;;
  esac
  exit 0
fi
printf '%b' "$LSBLK_OUT"
`), 0o755)
	// findmnt -n -o MAJ:MIN PATH: the device backing /mnt (MNT_MM; unmounted when empty) or / (ROOT_MM).
	_ = os.WriteFile(filepath.Join(bin, "findmnt"), []byte("#!/bin/bash\ncase \"$4\" in /mnt) [ -n \"$MNT_MM\" ] || exit 1; echo \"$MNT_MM\";; /) echo \"$ROOT_MM\";; esac\n"), 0o755)
	script := filepath.Join("..", "..", "provision", "standing", "az1-disks.sh")
	nvme := func(names ...string) string {
		var b strings.Builder
		b.WriteString("sda Virtual Disk\n")
		for _, n := range names {
			b.WriteString(n + " Microsoft NVMe Direct Disk\n")
		}
		return b.String()
	}
	for _, c := range []struct {
		name string
		env  []string
		ok   bool
		want string
	}{
		{"two disks, sorted", []string{"LSBLK_OUT=" + nvme("nvme1n1", "nvme0n1")}, true, "two /dev/nvme0n1 /dev/nvme1n1"},
		{"one disk", []string{"LSBLK_OUT=" + nvme("nvme0n1")}, true, "one /dev/nvme0n1"},
		{"temp disk on /mnt", []string{"LSBLK_OUT=" + nvme(), "MNT_MM=8:17", "ROOT_MM=8:1"}, true, "temp /dev/sdb1"},
		{"lsblk fails", []string{"LSBLK_FAIL=1"}, false, "lsblk failed"},
		{"three disks", []string{"LSBLK_OUT=" + nvme("nvme0n1", "nvme1n1", "nvme2n1")}, false, "expected at most 2"},
		{"no disk, /mnt not mounted", []string{"LSBLK_OUT=" + nvme(), "ROOT_MM=8:1"}, false, "not a mounted temporary disk"},
		{"no disk, /mnt a bind or alias of the OS filesystem", []string{"LSBLK_OUT=" + nvme(), "MNT_MM=8:1", "ROOT_MM=8:1"}, false, "OS filesystem's device"},
		{"no disk, /mnt another partition of the OS disk", []string{"LSBLK_OUT=" + nvme(), "MNT_MM=8:2", "ROOT_MM=8:1"}, false, "on the OS disk sda"},
		{"no disk, /mnt's disk unreadable", []string{"LSBLK_OUT=" + nvme(), "MNT_MM=9:9", "ROOT_MM=8:1"}, false, "cannot read /mnt's disk"},
	} {
		cmd := exec.Command("bash", script)
		cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin"}, c.env...)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		switch {
		case c.ok && (err != nil || strings.TrimSpace(out.String()) != c.want):
			t.Errorf("%s: %v %q %q; want %q", c.name, err, out.String(), errb.String(), c.want)
		case !c.ok && (err == nil || out.Len() != 0 || !strings.Contains(errb.String(), c.want)):
			t.Errorf("%s: err %v out %q stderr %q; want a refusal naming %q and nothing on stdout", c.name, err, out.String(), errb.String(), c.want)
		}
	}
}

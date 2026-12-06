package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The product side (the files with "//go:build ignore": product.go, the
// timing wrappers, the outcome typing, the key names, and their tests
// product_test.go and outcome_test.go) is compiled and tested inside the
// product checkout PRODUCT_SRC by scenarios/m1/build-m1filer.sh, never by
// the runner module. Its tests are the reds that need the product: the
// typed outcomes from the product's sentinels, the key layout by the
// product's functions, a stale-gen update refused by the product's
// conditional update, the resume through the product's listing, and the
// delete through the product's volume delete. The build records PRODUCT_SRC's
// commit in the binary.
func TestProductSide(t *testing.T) {
	src := os.Getenv("PRODUCT_SRC")
	if src == "" {
		t.Skip("PRODUCT_SRC is NOT SET: the driver's product side is NOT built or tested. Set PRODUCT_SRC to a seaweed-block checkout.")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	script, _ := filepath.Abs(filepath.Join("..", "..", "scenarios", "m1", "build-m1filer.sh"))
	runner, _ := filepath.Abs(filepath.Join("..", ".."))
	out := t.TempDir()
	tb := exec.Command(bash, filepath.ToSlash(script), filepath.ToSlash(src), filepath.ToSlash(runner), filepath.ToSlash(out), "test")
	tb.Env = append(os.Environ(), "TESTFLAGS=-test.v")
	b, err := tb.CombinedOutput()
	if err != nil || !strings.Contains(string(b), "\nPASS") {
		t.Fatalf("product-side tests: %v\n%s", err, b)
	}
	for _, name := range []string{"TestOutcomesAreTypedFromTheProductErrors", "TestDriverOperationsRecordTypedOutcomes", "TestCreatedEntryKeyIsTheProductLayout",
		"TestStaleGenUpdateIsRefused", "TestIngestIsResumable", "TestDeleteOneVolumeThenMeasureTheRest"} {
		if !strings.Contains(string(b), "--- PASS: "+name) {
			t.Errorf("product-side test %s did not pass:\n%s", name, b)
		}
	}
	t.Logf("product side:\n%s", b)

	bb, err := exec.Command(bash, filepath.ToSlash(script), filepath.ToSlash(src), filepath.ToSlash(runner), filepath.ToSlash(out), "build").CombinedOutput()
	if err != nil {
		t.Fatalf("product-side build: %v\n%s", err, bb)
	}
	head, err := exec.Command("git", "-C", src, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	sha, err := os.ReadFile(filepath.Join(out, "m1-filer.product.sha"))
	if err != nil || !strings.HasPrefix(string(sha), strings.TrimSpace(string(head))) {
		t.Fatalf("m1-filer.product.sha %q, PRODUCT_SRC HEAD %s: %v", sha, head, err)
	}
	hp := filepath.Join(out, "h.jsonl")
	bin := filepath.Join(out, "m1-filer")
	if _, err := os.Stat(bin); err != nil {
		bin += ".exe"
	}
	if o, err := exec.Command(bin, "--phase", "env", "--history", hp, "--seed", "s").CombinedOutput(); err != nil {
		t.Fatalf("the built driver: %v %s", err, o)
	}
	h, _ := os.ReadFile(hp)
	rs := records(t, h)
	if len(rs) == 0 || rs[0]["product_sha"] != strings.TrimSpace(string(sha)) {
		t.Fatalf("the built driver's run record names product_sha %v, the build %s", rs[0]["product_sha"], sha)
	}
}

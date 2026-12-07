package v3block

// The run header's lease fact (workspace_ttl, the expectation rows' fact
// lease) is the product's: core/authority/authority.go sets the workspace
// lease TTL in code (no flag sets it), and checks.json cites that line with
// its value. A scenario copy cannot decide: the soak's workspace_ttl must
// equal the cited value, and the cited value must equal the line at the
// product pin (CI runs this with PRODUCT_SRC).

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// workspaceTTLSource is where the product sets the workspace lease TTL.
const (
	workspaceTTLFile = "core/authority/authority.go"
	workspaceTTLLine = 270
)

// workspaceTTLField is the line's form: the struct field set to whole seconds.
var workspaceTTLField = regexp.MustCompile(`^\s*workspaceTTL:\s+(\d+) \* time\.Second,\s*$`)

// parseWorkspaceTTL reads the TTL from the source text at its line.
func parseWorkspaceTTL(src string) (time.Duration, error) {
	lines := strings.Split(src, "\n")
	if len(lines) < workspaceTTLLine {
		return 0, fmt.Errorf("%s has %d lines, the TTL is cited at :%d", workspaceTTLFile, len(lines), workspaceTTLLine)
	}
	m := workspaceTTLField.FindStringSubmatch(lines[workspaceTTLLine-1])
	if m == nil {
		return 0, fmt.Errorf("%s:%d is %q, not the workspaceTTL field", workspaceTTLFile, workspaceTTLLine, lines[workspaceTTLLine-1])
	}
	n, err := strconv.Atoi(m[1])
	return time.Duration(n) * time.Second, err
}

// citedWorkspaceTTL is checks.json's lease TTL (observation
// across_master_restart, cited to the product line) and its cite.
func citedWorkspaceTTL(t *testing.T) (time.Duration, string) {
	t.Helper()
	raw, err := os.ReadFile("product/checks.json")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Observation struct {
			AcrossMasterRestart []struct {
				TTLSeconds int    `json:"ttl_seconds"`
				Cite       string `json:"cite"`
			} `json:"across_master_restart"`
		} `json:"observation"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Observation.AcrossMasterRestart) == 0 || c.Observation.AcrossMasterRestart[0].TTLSeconds <= 0 {
		t.Fatal("checks.json observation.across_master_restart names no ttl_seconds")
	}
	r := c.Observation.AcrossMasterRestart[0]
	return time.Duration(r.TTLSeconds) * time.Second, r.Cite
}

// TestCitationsWorkspaceTTL: the soak's workspace_ttl is the cited product
// value, and (with PRODUCT_SRC) the cited value is the product's line at
// the pin. Named under TestCitations so the citations job runs it.
func TestCitationsWorkspaceTTL(t *testing.T) {
	cited, cite := citedWorkspaceTTL(t)
	if !strings.Contains(cite, fmt.Sprintf("%s:%d", workspaceTTLFile, workspaceTTLLine)) {
		t.Fatalf("checks.json's TTL cite %q does not name %s:%d", cite, workspaceTTLFile, workspaceTTLLine)
	}
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	got, err := time.ParseDuration(s.Env["workspace_ttl"])
	if err != nil || got != cited {
		t.Errorf("soak-24h.yaml workspace_ttl %q, want the product's %v (%s)", s.Env["workspace_ttl"], cited, cite)
	}

	// Red controls: a changed value and a moved line are caught.
	base := strings.Repeat("\n", workspaceTTLLine-1)
	if d, err := parseWorkspaceTTL(base + "\t\tworkspaceTTL:       45 * time.Second,\n"); err != nil || d == cited {
		t.Errorf("red control, a changed TTL: %v %v not caught", d, err)
	}
	if _, err := parseWorkspaceTTL(base + "\t\tleaseViews:         map[string]*leaseView{},\n"); err == nil {
		t.Error("red control, a moved line: not caught")
	}
	if d, err := parseWorkspaceTTL(base + "\t\tworkspaceTTL:       30 * time.Second,\n"); err != nil || d != 30*time.Second {
		t.Errorf("green control: %v %v", d, err)
	}

	src := os.Getenv("PRODUCT_SRC")
	if src == "" {
		t.Skip("PRODUCT_SRC is NOT SET: the TTL is NOT checked against the product line. " +
			"Set PRODUCT_SRC to a seaweed-block checkout that has the read_at commit (CI does).")
	}
	_, readAt := descriptionCites(t)
	pin := productPin(t, readAt)
	out, err := exec.Command("git", "-C", src, "show", pin+":"+workspaceTTLFile).Output()
	if err != nil {
		t.Fatalf("PRODUCT_SRC %s: %s at %s: %v", src, workspaceTTLFile, pin, err)
	}
	prod, err := parseWorkspaceTTL(string(out))
	if err != nil {
		t.Fatalf("at %s: %v", pin[:12], err)
	}
	if prod != cited {
		t.Errorf("the product's workspace TTL at %s is %v, checks.json cites %v", pin[:12], prod, cited)
	}
}

package v3block

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// stage2io's summary lines are the runner's contract: each WRITE, VERIFY and ZERO line the tool prints (its format
// string, rendered with sample values) must match the parser of its mode, or every load step is recorded unknown.
// The tool's source is read as text (it builds against the product tree, not here).
func TestStage2ioSummaryLinesMatchTheirParsers(t *testing.T) {
	src, err := os.ReadFile("stage2io/main.go")
	if err != nil {
		t.Fatal(err)
	}
	formats := regexp.MustCompile(`fmt\.Printf\("((WRITE|VERIFY|ZERO) [^"]*)\\n"`).FindAllStringSubmatch(string(src), -1)
	seen := map[string]bool{}
	render := strings.NewReplacer("%d", "7", "%.1f", "1.5", "%q", `"x"`)
	for _, f := range formats {
		mode := strings.ToLower(f[2])
		line := render.Replace(f[1])
		if strings.Contains(line, "%") {
			t.Fatalf("%s: a verb the test cannot render: %q", mode, f[1])
		}
		if !loadSummary[mode].MatchString(line) {
			t.Errorf("%s line %q does not match its parser %s", mode, line, loadSummary[mode])
		}
		seen[mode] = true
	}
	for _, mode := range []string{"write", "verify", "zero"} {
		if !seen[mode] {
			t.Errorf("no %s summary format found in stage2io/main.go", mode)
		}
	}
}

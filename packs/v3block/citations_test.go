package v3block

// The citations of the block description, checked by a machine. Every cite
// in product/*.json names a file by its FULL repository path and a line or
// line range ("core/host/master/services.go:89-91", several per field). A
// later ":N" or ", N" refers to the same file. The test parses every cite
// and checks that each file exists and each range lies within it at the
// pinned product commit (read_at, the same in every file), through `git -C
// $PRODUCT_SRC show <pin>:<path>`. Paths under the runner's own directories
// (packs/, scenarios/, ...) are checked in this repository.
//
// PRODUCT_SRC is a product checkout that has the pinned commit. Without it
// the check is SKIPPED, loudly; CI sets it.
//
// A cite that begins "read at product commit <sha>:" is checked at that
// commit instead: in PRODUCT_SRC when it has the commit, else in
// PRODUCT_MONO_SRC, a checkout of the seaweedfs repository, where the
// product lives under seaweed-block/ (CI sets both). A read point neither
// has fails the test.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// readPoint is a cite's own read point, at its start: the full commit id.
var readPoint = regexp.MustCompile(`^read at product commit ([0-9a-f]{40}):\s*`)

// readPointLead is how a cite begins declaring a read point, in any form.
var readPointLead = regexp.MustCompile(`(?i)^\s*read at product commit`)

// parseReadPoint splits a cite into its own read point ("" when it names
// none) and the rest of the cite. A cite that begins declaring one in any
// other form than "read at product commit <40-hex>:" is refused: read as a
// cite without one, it would be checked at the description's pin instead.
func parseReadPoint(s string) (string, string, error) {
	if m := readPoint.FindStringSubmatch(s); m != nil {
		return m[1], s[len(m[0]):], nil
	}
	if readPointLead.MatchString(s) {
		return "", s, fmt.Errorf("a read point declared as %q, not \"read at product commit <40-hex commit>:\"", firstWords(s, 8))
	}
	return "", s, nil
}

// firstWords is s's first n words, for a diagnostic.
func firstWords(s string, n int) string {
	f := strings.Fields(s)
	if len(f) > n {
		f = f[:n]
	}
	return strings.Join(f, " ")
}

// shortPin is a commit id for a diagnostic: its first 12 characters, or all
// of a shorter one.
func shortPin(pin string) string {
	if len(pin) > 12 {
		return pin[:12]
	}
	return pin
}

// isRunnerPath says a cite path names this repository's own file.
func isRunnerPath(path string) bool {
	for _, d := range runnerDirs {
		if strings.HasPrefix(path, d) {
			return true
		}
	}
	return false
}

// readPointCounter is the line counter of read point sha: in PRODUCT_SRC
// when it has the commit, else in the seaweedfs repository (mono) under
// seaweed-block/.
func readPointCounter(src, mono, root, sha string) (*lineCounter, error) {
	if exec.Command("git", "-C", src, "cat-file", "-e", sha+"^{commit}").Run() == nil {
		return &lineCounter{src: src, pin: sha, root: root, cache: map[string]int{}}, nil
	}
	if mono != "" && exec.Command("git", "-C", mono, "cat-file", "-e", sha+"^{commit}").Run() == nil {
		return &lineCounter{src: mono, pin: sha, prefix: "seaweed-block/", root: root, cache: map[string]int{}}, nil
	}
	return nil, fmt.Errorf("read point %s is in neither PRODUCT_SRC nor PRODUCT_MONO_SRC (%q)", sha, mono)
}

type citeRef struct {
	path   string
	lo, hi int
}

// citeFields are the keys whose values are citations.
var citeFields = map[string]bool{"cite": true, "side_effect_cite": true, "code_cite": true, "page_read": true,
	"pinned_by": true, "shared_source": true, "source": true, "page_cite": true, "no_emitter": true}

var (
	citeToken = regexp.MustCompile(`(?P<path>[A-Za-z0-9_.\-/]*[A-Za-z0-9_\-]\.(?:go|md|sh|yaml|yml|json|proto))(?::(?P<r1>\d+(?:-\d+)?))?` +
		`|(?:^|[\s(]):(?P<r2>\d+(?:-\d+)?)` +
		`|,\s*(?P<r3>\d+(?:-\d+)?)\b`)
	citeAbbrev = regexp.MustCompile(`\b[A-Z]{2,4}:\d`)
	productPR  = regexp.MustCompile(`#\d+`)
)

// runnerDirs are this repository's own top directories: a cite under one
// names a runner file, not a product one.
var runnerDirs = []string{"packs/", "scenarios/", "checkers/", "declared/", "randomrun/"}

func parseRange(s string) (int, int, error) {
	lo, hi, found := strings.Cut(s, "-")
	a, err := strconv.Atoi(lo)
	if err != nil {
		return 0, 0, err
	}
	b := a
	if found {
		if b, err = strconv.Atoi(hi); err != nil {
			return 0, 0, err
		}
	}
	if a < 1 || b < a {
		return 0, 0, fmt.Errorf("range %s", s)
	}
	return a, b, nil
}

// parseCite reads one cite field: its references, or why it is malformed.
func parseCite(s string) ([]citeRef, error) {
	if m := citeAbbrev.FindString(s); m != "" {
		return nil, fmt.Errorf("an abbreviated file %q: write the full repository path", m)
	}
	var refs []citeRef
	path, lastEnd, lastWasRange := "", -1, false
	pathHasLine := true
	names := citeToken.SubexpNames()
	for _, m := range citeToken.FindAllStringSubmatchIndex(s, -1) {
		g := map[string]string{}
		for i, n := range names {
			if n != "" && m[2*i] >= 0 {
				g[n] = s[m[2*i]:m[2*i+1]]
			}
		}
		var r string
		switch {
		case g["path"] != "":
			if !pathHasLine {
				return nil, fmt.Errorf("%s names no line", path)
			}
			path = g["path"]
			if !strings.Contains(path, "/") {
				return nil, fmt.Errorf("%q is not a full repository path", path)
			}
			r, pathHasLine = g["r1"], g["r1"] != ""
		case g["r2"] != "":
			r = g["r2"]
		case g["r3"] != "":
			if !lastWasRange || m[0] != lastEnd {
				lastWasRange = false
				continue // a comma in prose
			}
			r = g["r3"]
		}
		lastEnd, lastWasRange = m[1], r != ""
		if r == "" {
			continue
		}
		if path == "" {
			return nil, fmt.Errorf("line %s with no file before it", r)
		}
		lo, hi, err := parseRange(r)
		if err != nil {
			return nil, err
		}
		refs = append(refs, citeRef{path, lo, hi})
		pathHasLine = true
	}
	if !pathHasLine {
		return nil, fmt.Errorf("%s names no line", path)
	}
	if len(refs) == 0 && !productPR.MatchString(s) {
		return nil, fmt.Errorf("cites no file (and names no product change #n)")
	}
	return refs, nil
}

// descriptionCites reads every cite field of product/*.json, by file and
// JSON path, and each file's read_at.
func descriptionCites(t *testing.T) (map[string]string, map[string]string) {
	t.Helper()
	files, _ := filepath.Glob("product/*.json")
	cites, readAt := map[string]string{}, map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var d any
		if err := json.Unmarshal(b, &d); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		n := 0
		var walk func(o any, path string)
		walk = func(o any, path string) {
			switch o := o.(type) {
			case map[string]any:
				for k, v := range o {
					if s, ok := v.(string); ok && citeFields[k] && !strings.Contains(path, "/record/args") {
						cites[f+" "+path+"/"+k] = s
						n++
					}
					walk(v, path+"/"+k)
				}
			case []any:
				for i, v := range o {
					walk(v, fmt.Sprintf("%s/%d", path, i))
				}
			}
		}
		walk(d, "")
		if top, ok := d.(map[string]any); ok {
			if r, ok := top["read_at"].(string); ok {
				readAt[f] = r
			} else if n > 0 {
				t.Errorf("%s has %d cites and no read_at", f, n)
			}
		}
	}
	return cites, readAt
}

// productPin is the commit every read_at names.
func productPin(t *testing.T, readAt map[string]string) string {
	t.Helper()
	pins := map[string]bool{}
	for f, r := range readAt {
		sha, ok := strings.CutPrefix(r, "seaweed-block ")
		if !ok || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(sha) {
			t.Fatalf("%s: read_at %q is not \"seaweed-block <40-hex commit>\"", f, r)
		}
		pins[sha] = true
	}
	if len(pins) != 1 {
		t.Fatalf("the description files are read at different commits: %v", readAt)
	}
	for p := range pins {
		return p
	}
	return ""
}

func TestCitationsParse(t *testing.T) {
	refs, err := parseCite("core/host/master/services.go:89-91; services in prose, core/lifecycle/store.go:140-148, :175-176, 179 (before :182); docs/x.md:3,5")
	want := []citeRef{{"core/host/master/services.go", 89, 91}, {"core/lifecycle/store.go", 140, 148}, {"core/lifecycle/store.go", 175, 176},
		{"core/lifecycle/store.go", 179, 179}, {"core/lifecycle/store.go", 182, 182}, {"docs/x.md", 3, 3}, {"docs/x.md", 5, 5}}
	if err != nil || fmt.Sprint(refs) != fmt.Sprint(want) {
		t.Fatalf("%v %v", refs, err)
	}
	if refs, err := parseCite("a proposed page (product change #662)"); err != nil || len(refs) != 0 {
		t.Fatalf("a product change: %v %v", refs, err)
	}
	// Red controls.
	for name, s := range map[string]string{
		"a bare file name":           "delete.go:250",
		"an abbreviated page":        "VL:410",
		"a file without a line":      "docs/operator-guide.md, docs/volume-lifecycle.md:224",
		"a line before any file":     "see :12",
		"no file at all":             "the product says so",
		"a range that runs backward": "core/a/b.go:9-3",
	} {
		if _, err := parseCite(s); err == nil {
			t.Errorf("%s (%q): parsed", name, s)
		}
	}
	// Every cite of the description parses.
	cites, readAt := descriptionCites(t)
	if len(cites) < 50 {
		t.Fatalf("only %d cites found", len(cites))
	}
	productPin(t, readAt)
	keys := make([]string, 0, len(cites))
	for k := range cites {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, err := parseCite(cites[k]); err != nil {
			t.Errorf("%s: %v\n  %s", k, err, cites[k])
		}
	}
}

// lineCounter counts the lines of a file at the pin (product) or in this
// repository (runner paths); -1 when the file does not exist.
type lineCounter struct {
	src, pin, root string
	// prefix is the product's directory in src ("" in a product checkout,
	// "seaweed-block/" in the seaweedfs repository).
	prefix string
	cache  map[string]int
}

func (c *lineCounter) lines(path string) int {
	if n, ok := c.cache[path]; ok {
		return n
	}
	var b []byte
	var err error
	if isRunnerPath(path) {
		b, err = os.ReadFile(filepath.Join(c.root, filepath.FromSlash(path)))
	} else {
		b, err = exec.Command("git", "-C", c.src, "show", c.pin+":"+c.prefix+path).Output()
	}
	n := -1
	if err == nil {
		n = strings.Count(string(b), "\n")
		if len(b) > 0 && b[len(b)-1] != '\n' {
			n++
		}
	}
	c.cache[path] = n
	return n
}

func (c *lineCounter) check(refs []citeRef) error {
	for _, r := range refs {
		n := c.lines(r.path)
		switch {
		case n < 0:
			return fmt.Errorf("%s does not exist at %s", r.path, shortPin(c.pin))
		case r.hi > n:
			return fmt.Errorf("%s:%d-%d is past its end (%d lines at %s)", r.path, r.lo, r.hi, n, shortPin(c.pin))
		}
	}
	return nil
}

func TestCitationsAtThePin(t *testing.T) {
	src := os.Getenv("PRODUCT_SRC")
	if src == "" {
		t.Skip("PRODUCT_SRC is NOT SET: the description's citations are NOT checked against the product. " +
			"Set PRODUCT_SRC to a seaweed-block checkout that has the read_at commit (CI does).")
	}
	cites, readAt := descriptionCites(t)
	pin := productPin(t, readAt)
	if err := exec.Command("git", "-C", src, "cat-file", "-e", pin+"^{commit}").Run(); err != nil {
		t.Fatalf("PRODUCT_SRC %s does not have the pinned commit %s: %v", src, pin, err)
	}
	root, _ := filepath.Abs("../..")
	c := &lineCounter{src: src, pin: pin, root: root, cache: map[string]int{}}
	// at is the counter for a cite's own read point, made once per commit.
	points := map[string]*lineCounter{}
	at := func(sha string) (*lineCounter, error) {
		if pc, ok := points[sha]; ok {
			return pc, nil
		}
		pc, err := readPointCounter(src, os.Getenv("PRODUCT_MONO_SRC"), root, sha)
		if err != nil {
			return nil, err
		}
		points[sha] = pc
		return pc, nil
	}
	keys := make([]string, 0, len(cites))
	for k := range cites {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	checked := 0
	for _, k := range keys {
		cc, s := c, cites[k]
		sha, rest, err := parseReadPoint(s)
		if err == nil && sha != "" {
			s = rest
			cc, err = at(sha)
		}
		var refs []citeRef
		if err == nil {
			refs, err = parseCite(s)
		}
		if err == nil {
			err = cc.check(refs)
		}
		if err != nil {
			t.Errorf("%s: %v\n  %s", k, err, cites[k])
		}
		checked += len(refs)
	}
	t.Logf("%d references in %d cite fields checked at %s", checked, len(cites), pin)
	// Red control: a read point no checkout has is caught.
	if _, err := at("0000000000000000000000000000000000000000"); err == nil {
		t.Error("red control, an unknown read point: not caught")
	}
	// Red controls: a missing file and a line past a file's end are caught.
	for name, s := range map[string]string{
		"a missing file":         "core/host/master/no_such_file.go:1",
		"a line past the end":    "core/host/master/services.go:99999",
		"a missing runner file":  "packs/v3block/no_such_file.go:1",
		"a runner line past end": "packs/v3block/ops.go:99999",
	} {
		refs, err := parseCite(s)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c.check(refs) == nil {
			t.Errorf("red control %s (%q): not caught", name, s)
		}
	}
}

// A cite may name its own read point: "read at product commit <sha>: ..."
// is checked at that commit, not at the description's pin, so a row read
// at a later product commit (the product moved into the seaweedfs
// repository, under seaweed-block/) is verified where it was read. The
// commit is the full 40-hex id (CI fetches it by id); a cite that starts
// declaring a read point in any other form is refused, never read as a
// cite without one (that would check it at the description's pin).
func TestCitationsReadPointParse(t *testing.T) {
	full := "4e37567e568026957dba0d4f225ade9245158013"
	for s, want := range map[string]string{
		"read at product commit " + full + ": core/a.go:1":         full,
		"read at product commit " + full + ":core/a.go:1, :3":      full,
		"core/a.go:1 (read at product commit " + full + ": later)": "",
		"core/a.go:1": "",
	} {
		got, rest, err := parseReadPoint(s)
		if err != nil || got != want {
			t.Errorf("%q: read point %q (%v), want %q", s, got, err, want)
		}
		if want != "" && strings.HasPrefix(rest, "read at") {
			t.Errorf("%q: the rest %q keeps the prefix", s, rest)
		}
	}
	// Red controls: a malformed leading declaration is refused.
	for _, s := range []string{
		"read at product commit 4e37567e5: core/a.go:1",                                // short
		"read at product commit 4E37567E568026957DBA0D4F225ADE9245158013: core/a.go:1", // not lower hex
		"read at product commit " + full + " core/a.go:1",                              // no colon
		"read at product commit: core/a.go:1",                                          // no commit
		"read at product commit zz: core/a.go:1",
		"Read at product commit " + full + ": core/a.go:1", // another spelling
	} {
		if sha, _, err := parseReadPoint(s); err == nil {
			t.Errorf("red control %q: accepted (read point %q)", s, sha)
		}
	}
}

// no_emitter is source evidence: it is a citation field, and each value
// names the read point it was read at.
func TestCitationsNoEmitterIsChecked(t *testing.T) {
	if !citeFields["no_emitter"] {
		t.Fatal("no_emitter is not a citation field: its references escape the check")
	}
	cites, _ := descriptionCites(t)
	n := 0
	for k, s := range cites {
		if !strings.HasSuffix(k, "/no_emitter") {
			continue
		}
		n++
		if sha, _, err := parseReadPoint(s); err != nil || sha == "" {
			t.Errorf("%s: no_emitter names no read point (%v): %q", k, err, s)
		}
	}
	if n == 0 {
		t.Fatal("no no_emitter value found among the cites")
	}
}

// A short pin in a diagnostic does not panic.
func TestCitationsShortPinDiagnostics(t *testing.T) {
	if got := shortPin("4e37567e5"); got != "4e37567e5" {
		t.Errorf("shortPin of a 9-char id: %q", got)
	}
	if got := shortPin("4e37567e568026957dba0d4f225ade9245158013"); got != "4e37567e5680" {
		t.Errorf("shortPin of a full id: %q", got)
	}
	c := &lineCounter{src: t.TempDir(), pin: "4e37567e5", root: t.TempDir(), cache: map[string]int{"core/x.go": -1, "core/y.go": 3}}
	if err := c.check([]citeRef{{path: "core/x.go", lo: 1, hi: 1}}); err == nil || !strings.Contains(err.Error(), "4e37567e5") {
		t.Errorf("a missing file at a short pin: %v", err)
	}
	if err := c.check([]citeRef{{path: "core/y.go", lo: 9, hi: 9}}); err == nil {
		t.Error("a line past the end at a short pin: not caught")
	}
}

// CI fetches every read point the description names by its id (a read
// point may be a pull request's head that no branch keeps).
func TestCitationsCIFetchesTheReadPoints(t *testing.T) {
	ci, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	cites, _ := descriptionCites(t)
	for _, s := range cites {
		sha, _, err := parseReadPoint(s)
		if err != nil || sha == "" {
			continue
		}
		if !strings.Contains(string(ci), "read at product commit") || !strings.Contains(string(ci), "fetch --quiet origin \"$sha\"") {
			t.Fatalf("ci.yml does not fetch the read points by id (%s is one)", sha)
		}
	}
}

// The routing control: an override read point is resolved in the monorepo
// under seaweed-block/, and that matters: some override reference does not
// hold at the description's pin, and the same path at the monorepo's root
// (without the prefix) does not exist.
func TestCitationsReadPointRouting(t *testing.T) {
	src, mono := os.Getenv("PRODUCT_SRC"), os.Getenv("PRODUCT_MONO_SRC")
	if src == "" || mono == "" {
		t.Skip("PRODUCT_SRC or PRODUCT_MONO_SRC is NOT SET: the read point routing is NOT checked (CI sets both).")
	}
	cites, readAt := descriptionCites(t)
	pin := productPin(t, readAt)
	root, _ := filepath.Abs("../..")
	global := &lineCounter{src: src, pin: pin, root: root, cache: map[string]int{}}
	points := map[string]*lineCounter{}
	discriminating := 0
	for _, s := range cites {
		sha, rest, err := parseReadPoint(s)
		if err != nil || sha == "" {
			continue
		}
		pc, ok := points[sha]
		if !ok {
			pc, err = readPointCounter(src, mono, root, sha)
			if err != nil {
				t.Fatalf("read point %s: %v", sha, err)
			}
			points[sha] = pc
		}
		if pc.prefix != "seaweed-block/" || pc.src != mono {
			t.Errorf("read point %s resolved in %s with prefix %q, want the monorepo under seaweed-block/", sha, pc.src, pc.prefix)
		}
		refs, err := parseCite(rest)
		if err != nil {
			t.Fatal(err)
		}
		bare := &lineCounter{src: mono, pin: sha, root: root, cache: map[string]int{}}
		for _, r := range refs {
			if isRunnerPath(r.path) {
				continue
			}
			one := []citeRef{r}
			if pc.check(one) == nil && global.check(one) != nil && bare.check(one) != nil {
				discriminating++
			}
		}
	}
	// Red control: a no_emitter value naming a missing file or a line past
	// the end, at its read point, is caught.
	for _, bad := range []string{"core/nonexistent.go:999999", "core/frontend/chunkstore/layout/list_chain.go:999999"} {
		s := "read at product commit 4e37567e568026957dba0d4f225ade9245158013: " + bad
		sha, rest, err := parseReadPoint(s)
		if err != nil {
			t.Fatal(err)
		}
		pc, err := readPointCounter(src, mono, root, sha)
		if err != nil {
			t.Fatal(err)
		}
		refs, err := parseCite(rest)
		if err != nil {
			t.Fatal(err)
		}
		if pc.check(refs) == nil {
			t.Errorf("red control, a no_emitter reference %q: not caught", bad)
		}
	}
	if discriminating == 0 {
		t.Error("no override reference holds at its read point while failing at the pin and at the monorepo root: the routing is not shown to matter")
	}
	t.Logf("%d override references hold only through the read point and its prefix", discriminating)
}

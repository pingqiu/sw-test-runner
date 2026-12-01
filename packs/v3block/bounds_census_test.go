package v3block

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The bound census: every fixed total the v3block pack, its scenarios and its
// box scripts carry, each listed in product/bounds.json with its value and
// the basis it rests on (a measurement at the scale it guards, a no-progress
// window, a parameter the scenario sets, or "unmeasured"). A bound that is
// not listed, or whose value differs from the list, fails the census: a new
// fixed total must say what it rests on before it can land.
//
// BOUNDS_CENSUS_WRITE=1 rewrites the list from the sources, keeping each
// listed basis and marking a new bound "unmeasured".

const boundsFile = "product/bounds.json"

type boundEntry struct {
	ID    string `json:"id"`
	Value string `json:"value"`
	Basis string `json:"basis"`
}

// boundBasis is one of: measured: <value, run, scale>; progress: <signal>;
// param: <name>; unmeasured.
var boundBasis = regexp.MustCompile(`^(unmeasured|(measured|progress|param): \S.*)$`)

// boundKey says which keys of the product's actions hold a fixed total.
func boundKey(k string) bool {
	return k == "runner_deadline_seconds" || k == "within_seconds" || k == "every_seconds"
}

// boundParam says which parameter names (and scenario env names) hold a bound.
func boundParam(name string) bool {
	n := strings.ToLower(name)
	for _, w := range []string{"timeout", "_seconds", "_minutes", "deadline", "bound"} {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

func scalar(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case int:
		return strconv.Itoa(x), true
	}
	return "", false
}

// actionBounds lists the product actions' fixed totals by action and JSON path.
func actionBounds(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile("product/actions.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	acts, _ := doc["actions"].([]any)
	if len(acts) == 0 {
		t.Fatal("product/actions.json: no actions")
	}
	out := map[string]string{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if boundKey(k) {
					if s, ok := scalar(x[k]); ok {
						out[prefix+"/"+k] = s
						continue
					}
				}
				walk(prefix+"/"+k, x[k])
			}
		case []any:
			for i, e := range x {
				walk(fmt.Sprintf("%s[%d]", prefix, i), e)
			}
		}
	}
	for _, a := range acts {
		m, _ := a.(map[string]any)
		name, _ := m["action"].(string)
		params, _ := m["params"].([]any)
		for _, p := range params {
			pm, _ := p.(map[string]any)
			pn, _ := pm["name"].(string)
			if def, ok := scalar(pm["default"]); ok && boundParam(pn) {
				out["actions.json:"+name+" param "+pn] = def
			}
		}
		rest := map[string]any{}
		for k, v := range m {
			if k != "params" {
				rest[k] = v
			}
		}
		walk("actions.json:"+name, rest)
	}
	return out
}

// scenarioBounds lists each v3block scenario's total, its always total, every
// step's timeout (by phase and step index) and its bound-named env defaults.
func scenarioBounds(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("../../scenarios/v3block/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no v3block scenarios: %v", err)
	}
	out := map[string]string{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var s struct {
			Timeout       string            `yaml:"timeout"`
			AlwaysTimeout string            `yaml:"always_timeout"`
			Env           map[string]string `yaml:"env"`
			Phases        []struct {
				Name    string           `yaml:"name"`
				Actions []map[string]any `yaml:"actions"`
			} `yaml:"phases"`
		}
		if err := yaml.Unmarshal(raw, &s); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		base := filepath.Base(f)
		if s.Timeout != "" {
			out[base+": timeout"] = s.Timeout
		}
		if s.AlwaysTimeout != "" {
			out[base+": always_timeout"] = s.AlwaysTimeout
		}
		for k, v := range s.Env {
			if boundParam(k) && v != "" {
				out[base+": env "+k] = v
			}
		}
		for _, p := range s.Phases {
			for i, a := range p.Actions {
				if v, ok := a["timeout"]; ok {
					if s, ok := scalarYAML(v); ok {
						out[fmt.Sprintf("%s: %s[%d] %v timeout", base, p.Name, i, a["action"])] = s
					}
				}
			}
		}
	}
	return out
}

func scalarYAML(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case int:
		return strconv.Itoa(x), true
	}
	return "", false
}

// goBounds lists the pack's fixed time totals in its Go sources: every
// "N * time.Second|Minute|Hour" and "time.Second|Minute|Hour * N" outside
// tests, by file, enclosing declaration and expression, numbered when one
// declaration holds the same expression more than once.
func goBounds(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			owner := declName(d)
			seen := map[string]int{}
			ast.Inspect(d, func(n ast.Node) bool {
				b, ok := n.(*ast.BinaryExpr)
				if !ok || b.Op != token.MUL {
					return true
				}
				lit, unit := durationParts(b)
				if lit == "" {
					return true
				}
				expr := lit + " * time." + unit
				seen[expr]++
				id := fmt.Sprintf("%s: %s %s", f, owner, expr)
				if seen[expr] > 1 {
					id += fmt.Sprintf(" #%d", seen[expr])
				}
				out[id] = lit + strings.ToLower(unit[:1])
				return false
			})
		}
	}
	return out
}

func declName(d ast.Decl) string {
	switch x := d.(type) {
	case *ast.FuncDecl:
		if x.Recv != nil && len(x.Recv.List) == 1 {
			return fmt.Sprintf("(%s).%s", exprText(x.Recv.List[0].Type), x.Name.Name)
		}
		return x.Name.Name
	case *ast.GenDecl:
		for _, s := range x.Specs {
			if v, ok := s.(*ast.ValueSpec); ok && len(v.Names) > 0 {
				return v.Names[0].Name
			}
		}
	}
	return "decl"
}

func exprText(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return "*" + exprText(x.X)
	case *ast.Ident:
		return x.Name
	}
	return "?"
}

// durationParts is (the number literal, the unit) of a literal times a
// time.Second, Minute or Hour, either way round; empty otherwise.
func durationParts(b *ast.BinaryExpr) (string, string) {
	unit := func(e ast.Expr) string {
		s, ok := e.(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		if id, ok := s.X.(*ast.Ident); !ok || id.Name != "time" {
			return ""
		}
		switch s.Sel.Name {
		case "Second", "Minute", "Hour":
			return s.Sel.Name
		}
		return ""
	}
	lit := func(e ast.Expr) string {
		if l, ok := e.(*ast.BasicLit); ok && (l.Kind == token.INT || l.Kind == token.FLOAT) {
			return l.Value
		}
		return ""
	}
	if l, u := lit(b.X), unit(b.Y); l != "" && u != "" {
		return l, u
	}
	if u, l := unit(b.X), lit(b.Y); l != "" && u != "" {
		return l, u
	}
	return "", ""
}

var (
	shellTimeout = regexp.MustCompile(`(^|[^-\w])timeout\s+(\d+(\.\d+)?[smh]?)\b`)
	shellPoll    = regexp.MustCompile(`seq 1 (\d+)\)`)
	shellSleep   = regexp.MustCompile(`\bsleep\s+(\d+(\.\d+)?)\b`)
	pyTimeout    = regexp.MustCompile(`\btimeout=(\d+(\.\d+)?)\b`)
	pyDeadline   = regexp.MustCompile(`monotonic\(\)\s*\+\s*(\d+(\.\d+)?)\b`)
)

// scriptBounds lists the in-repo box and driver scripts' fixed totals: a
// shell "timeout N" (also inside a Python string), a shell polling loop
// ("seq 1 N" whose body sleeps S within three lines: N x S), a Python
// "timeout=N" and a Python "monotonic() + N" deadline. Each is named by its
// file and its trimmed line, numbered when a file holds the same line more
// than once.
func scriptBounds(t *testing.T) map[string]string {
	t.Helper()
	var files []string
	for _, g := range []string{"../../scenarios/v3block/*.sh", "scripts/*.py", "scripts/*.sh", "../../scripts/r4/*.py"} {
		m, err := filepath.Glob(g)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	if len(files) == 0 {
		t.Fatal("no box scripts found")
	}
	out := map[string]string{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
		seen := map[string]int{}
		add := func(kind, line, value string) {
			key := kind + " " + strings.Join(strings.Fields(line), " ")
			seen[key]++
			id := filepath.Base(f) + ": " + key
			if seen[key] > 1 {
				id += fmt.Sprintf(" #%d", seen[key])
			}
			out[id] = value
		}
		for i, line := range lines {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if strings.HasSuffix(f, ".py") {
				for _, m := range pyTimeout.FindAllStringSubmatch(line, -1) {
					add("timeout=", line, m[1])
				}
				for _, m := range pyDeadline.FindAllStringSubmatch(line, -1) {
					add("deadline", line, m[1])
				}
				for _, m := range shellTimeout.FindAllStringSubmatch(line, -1) {
					add("timeout", line, m[2])
				}
				continue
			}
			for _, m := range shellTimeout.FindAllStringSubmatch(line, -1) {
				add("timeout", line, m[2])
			}
			if m := shellPoll.FindStringSubmatch(line); m != nil {
				for j := i; j < len(lines) && j <= i+3; j++ {
					if s := shellSleep.FindStringSubmatch(lines[j]); s != nil {
						n, _ := strconv.Atoi(m[1])
						d, _ := strconv.ParseFloat(s[1], 64)
						add("poll", line, strconv.FormatFloat(float64(n)*d, 'f', -1, 64)+"s")
						break
					}
				}
			}
		}
	}
	return out
}

// sourceBounds is every fixed total the census covers, by id.
func sourceBounds(t *testing.T) map[string]string {
	t.Helper()
	all := map[string]string{}
	for _, part := range []map[string]string{actionBounds(t), scenarioBounds(t), goBounds(t), scriptBounds(t)} {
		for k, v := range part {
			if _, dup := all[k]; dup {
				t.Fatalf("bound id %q found twice", k)
			}
			all[k] = v
		}
	}
	return all
}

func readBounds(t *testing.T) []boundEntry {
	t.Helper()
	raw, err := os.ReadFile(boundsFile)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var list []boundEntry
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("%s: %v", boundsFile, err)
	}
	return list
}

// Every fixed total in the pack, its scenarios and its box scripts is listed in
// product/bounds.json with its value and a basis; nothing listed is stale.
func TestBoundCensusListsEveryFixedTotal(t *testing.T) {
	src := sourceBounds(t)
	listed := readBounds(t)
	if os.Getenv("BOUNDS_CENSUS_WRITE") == "1" {
		basis := map[string]string{}
		for _, e := range listed {
			basis[e.ID] = e.Basis
		}
		ids := make([]string, 0, len(src))
		for id := range src {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		out := make([]boundEntry, 0, len(ids))
		for _, id := range ids {
			b := basis[id]
			if b == "" {
				b = "unmeasured"
			}
			out = append(out, boundEntry{ID: id, Value: src[id], Basis: b})
		}
		raw, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(boundsFile, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d bounds to %s", len(out), boundsFile)
		return
	}
	if len(listed) == 0 {
		t.Fatalf("%s lists no bound (BOUNDS_CENSUS_WRITE=1 writes it)", boundsFile)
	}
	seen := map[string]bool{}
	for _, e := range listed {
		if seen[e.ID] {
			t.Errorf("%s lists %q twice", boundsFile, e.ID)
		}
		seen[e.ID] = true
		if !boundBasis.MatchString(e.Basis) {
			t.Errorf("%q: basis %q is not unmeasured, measured: ..., progress: ... or param: ...", e.ID, e.Basis)
		}
		v, ok := src[e.ID]
		switch {
		case !ok:
			t.Errorf("%q is listed but no longer in the sources: remove it", e.ID)
		case v != e.Value:
			t.Errorf("%q is %s in the sources but listed as %s: say what the new value rests on", e.ID, v, e.Value)
		}
	}
	var missing []string
	for id := range src {
		if !seen[id] {
			missing = append(missing, id+" = "+src[id])
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("a fixed total not in %s: %s (list it with its basis)", boundsFile, m)
	}
}

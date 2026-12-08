package v3block

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The bound census: every fixed total the v3block pack, its subpackages, its
// scenarios and its box and driver scripts carry, each listed in
// product/bounds.json with its value and the basis it rests on (a
// measurement at the scale it guards, a no-progress window, a parameter the
// scenario sets, or "unmeasured"). A bound that is not listed, or whose value
// differs from the list, fails the census: a new fixed total must say what it
// rests on before it can land.
//
// Fail closed: every entry's id carries its whole source line (text) or its
// whole expression (Go), so any edit of a bound-bearing line changes the
// census; a text line that looks like a duration (a duration keyword next to a
// number, or a number with a time unit) but holds no recognized form is listed
// as "unclassified" by its text; a polling loop whose sleep is not found is
// listed by its iteration count. Go constants are resolved across the files of
// a package, and a constant whose name says it is a bound is listed with its
// value. Every value carries its unit when its form or its name gives one (a
// shell timeout is seconds, timeout_minutes is minutes); a bare number's unit
// is unknown, and a measured basis cannot rest on it.
//
// What the census cannot see: a total computed at run time is listed as
// "derived" with the expression it comes from, not its value; a constant with
// a name that does not say it is a bound, used outside a time expression (in a
// format string, say), is not listed; a duration written with no duration
// keyword and no time unit; files outside the scanned carriers (see
// sourceBounds).
//
// BOUNDS_CENSUS_WRITE=1 rewrites the list from the sources, keeping a listed
// basis only while its value is unchanged and marking any other bound
// "unmeasured".

const boundsFile = "product/bounds.json"

type boundEntry struct {
	ID    string `json:"id"`
	Value string `json:"value"`
	Basis string `json:"basis"`
}

var (
	// measured: <duration> at <scale>, run <reference>
	basisMeasured = regexp.MustCompile(`^measured: (\d\S*) at [^,]+, run \S.*$`)
	basisProgress = regexp.MustCompile(`^progress: \S.*$`)
	basisParam    = regexp.MustCompile(`^param: [A-Za-z_][A-Za-z0-9_.]*$`)
)

// checkBasis is "" when basis is valid for value: unmeasured; progress:
// <signal>; param: <name>; or measured: <duration> at <scale>, run <ref>,
// whose value is at least twice the measurement.
func checkBasis(value, basis string) string {
	switch {
	case basis == "unmeasured", basisProgress.MatchString(basis), basisParam.MatchString(basis):
		return ""
	case basisMeasured.MatchString(basis):
		m, err := time.ParseDuration(basisMeasured.FindStringSubmatch(basis)[1])
		if err != nil {
			return "its measurement is not a duration"
		}
		if m <= 0 {
			return "its measurement is not positive"
		}
		v, ok := boundDuration(value)
		if !ok {
			return "its value " + value + " is not a duration with a unit"
		}
		if m > v/2 {
			return fmt.Sprintf("its value %s is under twice the measured %s", value, m)
		}
		return ""
	}
	return "not unmeasured, progress: <signal>, param: <name> or measured: <duration> at <scale>, run <ref>"
}

// boundDuration reads a bound's value: a duration with its unit ("30s", "5m",
// "2h"). A bare number has no known unit and is not read.
func boundDuration(v string) (time.Duration, bool) {
	d, err := time.ParseDuration(v)
	return d, err == nil
}

// nameUnit is the unit a bound's name gives its bare number (timeout_minutes:
// m, ready_seconds: s, cutCrashSampleMS: ms); "" when the name gives none.
func nameUnit(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "minutes"):
		return "m"
	case strings.Contains(n, "seconds"), strings.HasSuffix(n, "secs"):
		return "s"
	case strings.HasSuffix(n, "ms"), strings.Contains(n, "millis"):
		return "ms"
	case strings.Contains(n, "hours"):
		return "h"
	}
	return ""
}

// boundUnit gives a bare number its unit; any other value is kept.
func boundUnit(v, unit string) string {
	if unit == "" {
		return v
	}
	if _, err := strconv.ParseFloat(v, 64); err == nil {
		return v + unit
	}
	return v
}

// mergeBounds is the list BOUNDS_CENSUS_WRITE writes: every source bound,
// keeping a listed basis only while its value is unchanged (a new value's
// basis must be stated again).
func mergeBounds(src map[string]string, listed []boundEntry) []boundEntry {
	old := map[string]boundEntry{}
	for _, e := range listed {
		old[e.ID] = e
	}
	ids := make([]string, 0, len(src))
	for id := range src {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]boundEntry, 0, len(ids))
	for _, id := range ids {
		b := "unmeasured"
		if e, ok := old[id]; ok && e.Value == src[id] && e.Basis != "" {
			b = e.Basis
		}
		out = append(out, boundEntry{ID: id, Value: src[id], Basis: b})
	}
	return out
}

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

func merge(dst, src map[string]string) {
	for k, v := range src {
		dst[k] = v
	}
}

// actionBounds lists the product actions' fixed totals by action and JSON
// path, the bounds inside each command's words (joined in order) and inside
// every executable string (a "script").
func actionBounds(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile("product/actions.json")
	if err != nil {
		t.Fatal(err)
	}
	return actionDocBounds(t, raw)
}

func actionDocBounds(t *testing.T, raw []byte) map[string]string {
	t.Helper()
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
						out[prefix+"/"+k] = boundUnit(s, nameUnit(k))
						continue
					}
				}
				if k == "script" {
					if s, ok := x[k].(string); ok && strings.Contains(s, "\n") {
						merge(out, textBounds(prefix+"/script", s))
						continue
					}
				}
				walk(prefix+"/"+k, x[k])
			}
		case []any:
			var words []string
			for i, e := range x {
				if s, ok := e.(string); ok {
					words = append(words, s)
				}
				walk(fmt.Sprintf("%s[%d]", prefix, i), e)
			}
			if len(words) > 1 {
				merge(out, textBounds(prefix+" words", strings.Join(words, " ")))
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
				out["actions.json:"+name+" param "+pn] = boundUnit(def, nameUnit(pn))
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
// step's timeout (by phase and step index), its bound-named env defaults, and
// the bounds inside every step's string parameters (its command text, an
// embedded script).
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
			switch {
			case boundParam(k) && v != "":
				out[base+": env "+k] = boundUnit(v, nameUnit(k))
			default:
				merge(out, textBounds(base+": env "+k, v))
			}
		}
		for _, p := range s.Phases {
			for i, a := range p.Actions {
				step := fmt.Sprintf("%s: %s[%d] %v", base, p.Name, i, a["action"])
				keys := make([]string, 0, len(a))
				for k := range a {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					if k == "timeout" {
						if s, ok := scalarYAML(a[k]); ok {
							out[step+" timeout"] = s
						}
						continue
					}
					if v, ok := a[k].(string); ok {
						merge(out, textBounds(step+" "+k, v))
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

// goBounds lists the fixed time totals of every non-test Go source of the
// pack and its subpackages (testdata excluded), each package's constants
// resolved across its files.
func goBounds(t *testing.T) map[string]string {
	t.Helper()
	pkgs := map[string]map[string][]byte{}
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		dir := filepath.Dir(p)
		if pkgs[dir] == nil {
			pkgs[dir] = map[string][]byte{}
		}
		pkgs[dir][filepath.ToSlash(p)] = src
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, files := range pkgs {
		got, err := goPackageBounds(files)
		if err != nil {
			t.Fatal(err)
		}
		merge(out, got)
	}
	return out
}

// goSourceBounds is goPackageBounds of a package of one file.
func goSourceBounds(name string, src []byte) (map[string]string, error) {
	return goPackageBounds(map[string][]byte{name: src})
}

// goConsts is the value of each numeric constant of a package (its files'
// top-level and local const declarations), resolving constants that name
// other constants; a name declared twice with different values, or whose
// value is not constant (iota, a call), is not resolved.
func goConsts(files []*ast.File) map[string]float64 {
	type spec struct {
		name string
		expr ast.Expr
	}
	var specs []spec
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			g, ok := n.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				return true
			}
			for _, sp := range g.Specs {
				v := sp.(*ast.ValueSpec)
				if len(v.Values) != len(v.Names) {
					continue
				}
				for i, id := range v.Names {
					specs = append(specs, spec{id.Name, v.Values[i]})
				}
			}
			return true
		})
	}
	consts := map[string]float64{}
	ambiguous := map[string]bool{}
	for pass := 0; pass <= len(specs); pass++ {
		grew := false
		for _, sp := range specs {
			if ambiguous[sp.name] {
				continue
			}
			v, ok := constValue(sp.expr, consts)
			if !ok {
				continue
			}
			old, had := consts[sp.name]
			switch {
			case !had:
				consts[sp.name] = v
				grew = true
			case old != v:
				ambiguous[sp.name] = true
				delete(consts, sp.name)
			}
		}
		if !grew {
			break
		}
	}
	return consts
}

// goSourceBounds lists one Go file's time totals, by file, enclosing
// declaration and expression, numbered when one declaration holds the same
// expression more than once:
//   - every arithmetic expression (+ - * /) holding a time unit (Hour, Minute,
//     Second, Millisecond), and every bare unit, taken whole (5*(2*time.Second)
//     is one bound): its value when it is constant, "derived" otherwise (a
//     unit times a variable comes from that variable);
//   - every bound inside a string literal (an embedded shell or Python script,
//     a command line: see textBounds).
//   - every constant whose name says it is a bound (see boundParam, nameUnit)
//     and whose value holds no time unit: its value, in the unit its name
//     gives.
//
// A constant in an expression is resolved across the package's files.
func goPackageBounds(srcs map[string][]byte) (map[string]string, error) {
	fset := token.NewFileSet()
	names := make([]string, 0, len(srcs))
	for n := range srcs {
		names = append(names, n)
	}
	sort.Strings(names)
	files := make([]*ast.File, 0, len(names))
	for _, n := range names {
		f, err := parser.ParseFile(fset, n, srcs[n], 0)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	consts := goConsts(files)
	out := map[string]string{}
	for i, file := range files {
		goFileBounds(names[i], file, consts, out)
	}
	return out, nil
}

func goFileBounds(name string, file *ast.File, consts map[string]float64, out map[string]string) {
	for _, d := range file.Decls {
		owner := declName(d)
		seen := map[string]int{}
		add := func(expr, value string) {
			seen[expr]++
			id := fmt.Sprintf("%s: %s %s", name, owner, expr)
			if seen[expr] > 1 {
				id += fmt.Sprintf(" #%d", seen[expr])
			}
			out[id] = value
		}
		record := func(e ast.Expr) {
			value := "derived"
			if ns, ok := constValue(e, consts); ok {
				value = time.Duration(ns).String()
			}
			add(types.ExprString(e), value)
		}
		ast.Inspect(d, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.GenDecl:
				if x.Tok != token.CONST {
					return true
				}
				for _, sp := range x.Specs {
					v := sp.(*ast.ValueSpec)
					for i, id := range v.Names {
						if i >= len(v.Values) || hasUnit(v.Values[i]) || (!boundParam(id.Name) && nameUnit(id.Name) == "") {
							continue
						}
						if l, ok := v.Values[i].(*ast.BasicLit); ok && l.Kind == token.STRING {
							continue
						}
						value := "derived"
						if c, ok := constValue(v.Values[i], consts); ok {
							value = boundUnit(strconv.FormatFloat(c, 'f', -1, 64), nameUnit(id.Name))
						}
						add("const "+id.Name, value)
					}
				}
			case *ast.BinaryExpr:
				switch x.Op {
				case token.ADD, token.SUB, token.MUL, token.QUO:
					if hasUnit(x) {
						record(x)
						return false
					}
				}
			case *ast.ParenExpr:
				if hasUnit(x) {
					record(x)
					return false
				}
			case *ast.SelectorExpr:
				if timeUnit(x) != 0 {
					record(x)
					return false
				}
			case *ast.BasicLit:
				if x.Kind == token.STRING {
					s, err := strconv.Unquote(x.Value)
					if err != nil {
						return true
					}
					prefix := fmt.Sprintf("%s: %s ", name, owner)
					for k, v := range textBounds(prefix+"string", s) {
						add(strings.TrimPrefix(k, prefix), v)
					}
				}
			}
			return true
		})
	}
}

// hasUnit says whether e holds a time unit.
func hasUnit(e ast.Node) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok && timeUnit(s) != 0 {
			found = true
		}
		return !found
	})
	return found
}

// constValue is the value of a constant expression, a duration in
// nanoseconds: number literals, the package's constants, time units,
// time.Duration(...) of a constant, parentheses and + - * /.
func constValue(e ast.Expr, consts map[string]float64) (float64, bool) {
	switch x := e.(type) {
	case *ast.Ident:
		v, ok := consts[x.Name]
		return v, ok
	case *ast.BasicLit:
		if x.Kind == token.INT || x.Kind == token.FLOAT {
			f, err := strconv.ParseFloat(x.Value, 64)
			return f, err == nil
		}
	case *ast.SelectorExpr:
		if u := timeUnit(x); u != 0 {
			return float64(u), true
		}
	case *ast.ParenExpr:
		return constValue(x.X, consts)
	case *ast.CallExpr:
		if s, ok := x.Fun.(*ast.SelectorExpr); ok && len(x.Args) == 1 {
			if id, ok := s.X.(*ast.Ident); ok && id.Name == "time" && s.Sel.Name == "Duration" {
				return constValue(x.Args[0], consts)
			}
		}
	case *ast.BinaryExpr:
		a, ok1 := constValue(x.X, consts)
		b, ok2 := constValue(x.Y, consts)
		if !ok1 || !ok2 {
			return 0, false
		}
		switch x.Op {
		case token.ADD:
			return a + b, true
		case token.SUB:
			return a - b, true
		case token.MUL:
			return a * b, true
		case token.QUO:
			if b != 0 {
				return a / b, true
			}
		}
	}
	return 0, false
}

func declName(d ast.Decl) string {
	switch x := d.(type) {
	case *ast.FuncDecl:
		if x.Recv != nil && len(x.Recv.List) == 1 {
			return fmt.Sprintf("(%s).%s", types.ExprString(x.Recv.List[0].Type), x.Name.Name)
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

// timeUnit is the duration of time.Hour, Minute, Second or Millisecond; 0
// for anything else.
func timeUnit(e ast.Expr) time.Duration {
	s, ok := e.(*ast.SelectorExpr)
	if !ok {
		return 0
	}
	if id, ok := s.X.(*ast.Ident); !ok || id.Name != "time" {
		return 0
	}
	switch s.Sel.Name {
	case "Hour":
		return time.Hour
	case "Minute":
		return time.Minute
	case "Second":
		return time.Second
	case "Millisecond":
		return time.Millisecond
	}
	return 0
}

var (
	shellTimeout = regexp.MustCompile(`(^|[^-\w])timeout\s+(\d+(\.\d+)?[smh]?)\b`)
	curlTimeout  = regexp.MustCompile(`(^|\s)(-m|--max-time|--connect-timeout)\s+(\d+(\.\d+)?)\b`)
	flagTimeout  = regexp.MustCompile(`(^|\s)--timeout[ =](\d+(\.\d+)?(ms|s|m|h)?)\b`)
	shellPoll    = regexp.MustCompile(`seq 1 (\d+)\)`)
	pyPoll       = regexp.MustCompile(`^(\s*)for \w+ in range\((\d+)\)\s*:`)
	shellSleep   = regexp.MustCompile(`\bsleep\s*\(?\s*(\d*\.?\d+)\b`)
	pyTimeout    = regexp.MustCompile(`\btimeout\s*=\s*(\d+(\.\d+)?)\b`)
	pyDeadline   = regexp.MustCompile(`monotonic\(\)\s*\+\s*(\d+(\.\d+)?)\b`)
	// A line that looks like a duration: a duration keyword with a number on
	// the line, or a number with a time unit.
	durationLike = regexp.MustCompile(`(?i)(\b(timeout|deadline|sleep|max-time|connect-timeout|seconds|monotonic|alarm|wait_for)\b.*\d|\b\d+(\.\d+)?(ms|s|m|h)\b)`)
	numbers      = regexp.MustCompile(`\d+(\.\d+)?|\B\.\d+`)
)

// textBounds lists the bounds in a script's text (a file, a command, a script
// embedded in a string), each named by name, its kind and its trimmed line,
// numbered when the text holds the same line more than once:
//   - a shell "timeout N"; a curl "-m N", "--max-time N" or "--connect-timeout
//     N"; a "--timeout N" argument; a Python "timeout = N" and a
//     "monotonic() + N" deadline. A bare N is seconds in each form but
//     --timeout's, whose unit is the tool's and is left unknown;
//   - a polling loop: a shell "for ... in $(seq 1 N)" up to its "done", or a
//     Python "for ... in range(N):" block, whose body sleeps S: N x S; a loop
//     whose sleep is not found is listed as "loop", its value N iterations;
//   - any other line that looks like a duration (see durationLike):
//     "unclassified", its value the numbers on the line.
//
// A line whose first word is # is a comment.
func textBounds(name, text string) map[string]string {
	out := map[string]string{}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	seen := map[string]int{}
	add := func(kind, line, value string) {
		key := kind + " " + strings.Join(strings.Fields(line), " ")
		seen[key]++
		id := name + " " + key
		if seen[key] > 1 {
			id += fmt.Sprintf(" #%d", seen[key])
		}
		out[id] = value
	}
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		before := len(out)
		for _, m := range pyTimeout.FindAllStringSubmatch(line, -1) {
			add("timeout=", line, boundUnit(m[1], "s"))
		}
		for _, m := range pyDeadline.FindAllStringSubmatch(line, -1) {
			add("deadline", line, boundUnit(m[1], "s"))
		}
		for _, m := range shellTimeout.FindAllStringSubmatch(line, -1) {
			add("timeout", line, boundUnit(m[2], "s"))
		}
		if strings.Contains(line, "curl") {
			for _, m := range curlTimeout.FindAllStringSubmatch(line, -1) {
				add(m[2], line, boundUnit(m[3], "s"))
			}
		}
		for _, m := range flagTimeout.FindAllStringSubmatch(line, -1) {
			add("--timeout", line, m[2])
		}
		if m := shellPoll.FindStringSubmatch(line); m != nil {
			n, _ := strconv.Atoi(m[1])
			if s, ok := shellLoopSleep(lines, i); ok {
				add("poll", line, strconv.FormatFloat(float64(n)*s, 'f', -1, 64)+"s")
			} else {
				add("loop", line, m[1]+" iterations")
			}
		}
		if m := pyPoll.FindStringSubmatch(line); m != nil {
			indent := len(m[1])
			end := func(l string) bool {
				return strings.TrimSpace(l) != "" && len(l)-len(strings.TrimLeft(l, " \t")) <= indent
			}
			n, _ := strconv.Atoi(m[2])
			if s, ok := loopSleep(lines, i, end); ok {
				add("poll", line, strconv.FormatFloat(float64(n)*s, 'f', -1, 64)+"s")
			} else {
				add("loop", line, m[2]+" iterations")
			}
		}
		if len(out) == before && durationLike.MatchString(line) {
			add("unclassified", line, strings.Join(numbers.FindAllString(line, -1), ","))
		}
	}
	return out
}

var (
	shellDo   = regexp.MustCompile(`\bdo\b`)
	shellDone = regexp.MustCompile(`\bdone\b`)
)

// shellLoopSleep is the sleep in the body of the shell loop that starts at
// lines[i], at the loop's own depth (an inner loop's sleep is not it), up to
// the "done" that closes it.
func shellLoopSleep(lines []string, i int) (float64, bool) {
	count := func(re *regexp.Regexp, l string) int { return len(re.FindAllStringIndex(l, -1)) }
	sleep := func(l string) (float64, bool) {
		s := shellSleep.FindStringSubmatch(l)
		if s == nil {
			return 0, false
		}
		d, _ := strconv.ParseFloat(s[1], 64)
		return d, true
	}
	// The start line: a one-line loop holds its body there.
	if d, ok := sleep(lines[i]); ok {
		return d, true
	}
	depth := count(shellDo, lines[i]) - count(shellDone, lines[i])
	for j := i + 1; depth > 0 && j < len(lines); j++ {
		l := lines[j]
		if depth == 1 && count(shellDo, l) == 0 {
			if d, ok := sleep(l); ok {
				return d, true
			}
		}
		depth += count(shellDo, l) - count(shellDone, l)
	}
	return 0, false
}

// loopSleep is the sleep in the body of the loop that starts at lines[i]
// (the start line included), up to the line end reports.
func loopSleep(lines []string, i int, end func(string) bool) (float64, bool) {
	for j := i; j < len(lines); j++ {
		if j > i && end(lines[j]) && !strings.Contains(lines[j], "sleep") {
			return 0, false
		}
		if s := shellSleep.FindStringSubmatch(lines[j]); s != nil {
			d, _ := strconv.ParseFloat(s[1], 64)
			return d, true
		}
		if j > i && end(lines[j]) {
			return 0, false
		}
	}
	return 0, false
}

// scriptBounds lists the in-repo box and driver scripts' bounds (see
// textBounds), named by file.
func scriptBounds(t *testing.T) map[string]string {
	t.Helper()
	var files []string
	for _, g := range []string{"../../scenarios/v3block/*.sh", "../../scenarios/v3block/*.py", "scripts/*.py", "scripts/*.sh", "../../scripts/r4/*.py"} {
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
		merge(out, textBounds(filepath.Base(f)+":", string(raw)))
	}
	return out
}

// checkerConsts are the checkers' named time bounds the census covers: a
// module constant NAME = <number> in seconds (the checkers' text is not
// scanned as a whole: its messages and formulas are not bounds).
var checkerConsts = []struct{ file, name string }{
	// The runner's unit-emulation launch allowance: a relaunch begun later
	// than this after it was due is the runner's lateness (C6 coverage).
	{"history_check.py", "UNIT_LAUNCH_ALLOWANCE_S"},
	// The store-full cell's window after the first full answer: a cell not
	// finished by then is UNKNOWN (the filer's metadata stall on a full store).
	{"x5_judge.py", "X5_FULL_WINDOW_S"},
	// The soak verdict's slack after a master restart's completion within
	// which a holder's exit 75 is attributed to that master fault (V5).
	{"soak_verdict.py", "MASTER_EXIT_SLACK_S"},
	// The same after the master's answering probe (provisional).
	{"soak_verdict.py", "MASTER_ANSWERING_SLACK_S"},
	// The upper-bound error of a holder exit time read by the unit (provisional).
	{"soak_verdict.py", "EXIT_TS_UNCERTAINTY_S"},
}

// checkerBounds lists checkerConsts' values, as "<n>s", by file and name; a
// constant that is not found fails.
func checkerBounds(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, c := range checkerConsts {
		raw, err := os.ReadFile(filepath.Join("../../checkers", c.file))
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`(?m)^` + c.name + ` = ([0-9]+(?:\.[0-9]+)?)\s*(?:#.*)?$`).FindStringSubmatch(string(raw))
		if m == nil {
			t.Fatalf("checkers/%s: no constant %s = <seconds>", c.file, c.name)
		}
		out[c.file+": "+c.name] = m[1] + "s"
	}
	return out
}

// sourceBounds is every bound the census covers, by id: the product actions,
// the v3block scenarios, the pack's Go (with subpackages) and the box and
// driver scripts.
func sourceBounds(t *testing.T) map[string]string {
	t.Helper()
	all := map[string]string{}
	for _, part := range []map[string]string{actionBounds(t), scenarioBounds(t), goBounds(t), scriptBounds(t), checkerBounds(t)} {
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

// Every bound in the pack, its scenarios and its box scripts is listed in
// product/bounds.json with its value and a valid basis; nothing listed is stale.
func TestBoundCensusListsEveryFixedTotal(t *testing.T) {
	src := sourceBounds(t)
	listed := readBounds(t)
	if os.Getenv("BOUNDS_CENSUS_WRITE") == "1" {
		out := mergeBounds(src, listed)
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
		if why := checkBasis(e.Value, e.Basis); why != "" {
			t.Errorf("%q: basis %q: %s", e.ID, e.Basis, why)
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
		t.Errorf("a bound not in %s: %s (list it with its basis)", boundsFile, m)
	}
}

// The Go scanner takes each time expression whole (its constant value, or
// "derived"), each bare unit and milliseconds, and the bounds inside string
// literals; changing a factor of a nested product changes the value.
func TestBoundCensusGoForms(t *testing.T) {
	src := `package p
import ("context"; "time")
var stopBound = 10 * time.Second
func f(ctx context.Context, n int) {
	_, _ = context.WithTimeout(ctx, time.Minute)
	_ = time.NewTimer(5 * (2 * time.Second))
	_ = time.Duration(n) * time.Second
	_ = 250 * time.Millisecond
	_ = "r=json.load(urllib.request.urlopen(u,timeout=10))"
	_ = ` + "`" + `for i in $(seq 1 40); do
  echo x
  echo y
  echo z
  sleep 0.5
done; curl -s -m 2 x` + "`" + `
}`
	got, err := goSourceBounds("p.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"p.go: stopBound 10 * time.Second":                                          "10s",
		"p.go: f time.Minute":                                                       "1m0s",
		"p.go: f 5 * (2 * time.Second)":                                             "10s",
		"p.go: f time.Duration(n) * time.Second":                                    "derived",
		"p.go: f 250 * time.Millisecond":                                            "250ms",
		"p.go: f string timeout= r=json.load(urllib.request.urlopen(u,timeout=10))": "10s",
		"p.go: f string poll for i in $(seq 1 40); do":                              "20s",
		"p.go: f string -m done; curl -s -m 2 x":                                    "2s",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%q = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	changed, _ := goSourceBounds("p.go", []byte(strings.Replace(src, "5 * (2", "8 * (2", 1)))
	if changed["p.go: f 8 * (2 * time.Second)"] != "16s" {
		t.Errorf("a changed factor of a nested product was not seen: %v", changed)
	}
	changed, _ = goSourceBounds("p.go", []byte(strings.Replace(src, "timeout=10", "timeout=1", 1)))
	if changed["p.go: f string timeout= r=json.load(urllib.request.urlopen(u,timeout=1))"] != "1s" {
		t.Errorf("a changed embedded timeout was not seen: %v", changed)
	}
}

// A constant is resolved where a time expression uses it, across the files
// of its package, and a constant named as a bound is listed with its value
// in its name's unit: changing either constant changes the census.
func TestBoundCensusGoConstants(t *testing.T) {
	a := `package p
const waitSeconds = 17
const cutCrashSampleMS = 20
const retries = 3
`
	b := `package p
import ("fmt"; "time")
func f() {
	_ = time.Duration(waitSeconds) * time.Second
	_ = fmt.Sprintf("sleep %d", retries)
}`
	got, err := goPackageBounds(map[string][]byte{"a.go": []byte(a), "b.go": []byte(b)})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"b.go: f time.Duration(waitSeconds) * time.Second": "17s",
		"a.go: waitSeconds const waitSeconds":              "17s",
		"a.go: cutCrashSampleMS const cutCrashSampleMS":    "20ms",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%q = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	changed, _ := goPackageBounds(map[string][]byte{"a.go": []byte(strings.Replace(a, "17", "999", 1)), "b.go": []byte(b)})
	if changed["b.go: f time.Duration(waitSeconds) * time.Second"] != "16m39s" || changed["a.go: waitSeconds const waitSeconds"] != "999s" {
		t.Errorf("a changed constant was not seen: %v", changed)
	}
	// A name declared twice with different values is not resolved.
	twice := a + "func g() { const waitSeconds = 5; _ = waitSeconds }\n"
	amb, _ := goPackageBounds(map[string][]byte{"a.go": []byte(twice), "b.go": []byte(b)})
	if amb["b.go: f time.Duration(waitSeconds) * time.Second"] != "derived" {
		t.Errorf("an ambiguous constant was resolved: %v", amb)
	}
}

// A polling loop's sleep is found however far into its body it is, and a loop
// whose sleep is not found is listed by its iteration count: changing the
// count changes the census either way.
func TestBoundCensusLongAndSleeplessLoops(t *testing.T) {
	body := strings.Repeat("  echo x\n", 201)
	long := "for i in $(seq 1 8); do\n" + body + "  sleep 1\ndone\n"
	if got := textBounds("s:", long)["s: poll for i in $(seq 1 8); do"]; got != "8s" {
		t.Errorf("a sleep 201 lines into the body: poll = %q, want 8s", got)
	}
	if got := textBounds("s:", strings.Replace(long, "seq 1 8", "seq 1 80", 1))["s: poll for i in $(seq 1 80); do"]; got != "80s" {
		t.Errorf("a changed count with a far sleep: poll = %q, want 80s", got)
	}
	sleepless := "for i in $(seq 1 8); do\n  try || break\ndone\nfor i in range(4):\n    check()\n"
	got := textBounds("s:", sleepless)
	if got["s: loop for i in $(seq 1 8); do"] != "8 iterations" || got["s: loop for i in range(4):"] != "4 iterations" {
		t.Errorf("a loop with no sleep was not listed by its count: %v", got)
	}
	py := "for i in range(30):\n" + strings.Repeat("    x()\n", 250) + "    time.sleep(.5)\n"
	if got := textBounds("s:", py)["s: poll for i in range(30):"]; got != "15s" {
		t.Errorf("a Python sleep(.5) 250 lines into the body: poll = %q, want 15s", got)
	}
}

// Each form and name gives a bare number its unit: a minute-valued parameter
// is minutes, a shell timeout seconds; a --timeout's bare number and a name
// without a unit stay bare, and no measured basis rests on a bare number.
func TestBoundCensusUnits(t *testing.T) {
	doc := `{"actions":[{"action":"v","params":[{"name":"timeout_minutes","default":30},{"name":"cut_timeout","default":300}],"runner_deadline_seconds":100}]}`
	got := actionDocBounds(t, []byte(doc))
	for k, v := range map[string]string{
		"actions.json:v param timeout_minutes":   "30m",
		"actions.json:v param cut_timeout":       "300",
		"actions.json:v/runner_deadline_seconds": "100s",
	} {
		if got[k] != v {
			t.Errorf("%q = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	text := textBounds("s:", "timeout 30 x\ntool --timeout 30\nmkdir -m 700 d\n")
	if text["s: timeout timeout 30 x"] != "30s" || text["s: --timeout tool --timeout 30"] != "30" {
		t.Errorf("text units: %v", text)
	}
	for k := range text {
		if strings.Contains(k, "mkdir") && !strings.Contains(k, "unclassified") {
			t.Errorf("mkdir -m was read as a curl bound: %q", k)
		}
	}
	m := "measured: 12m at 256 GiB, run r"
	if why := checkBasis(got["actions.json:v param timeout_minutes"], m); why != "" {
		t.Errorf("a 30-minute bound over a 12-minute measurement was rejected: %s", why)
	}
	if checkBasis("30", m) == "" {
		t.Error("a measured basis was accepted for a bare number")
	}
	// No overflow: twice this measurement exceeds the largest duration.
	if checkBasis("2562047h", "measured: 2000000h at x, run r") == "" {
		t.Error("a bound under twice a huge measurement was accepted")
	}
}

// The text scanner finds each named form, scans a polling loop to its end,
// lists any other duration-like line as unclassified, and skips a comment.
func TestBoundCensusTextForms(t *testing.T) {
	text := strings.Join([]string{
		"# timeout 99 a comment",
		"timeout 45 systemctl stop u",
		"curl --max-time 5 u",
		"end=time.monotonic()+300",
		"p.wait(timeout = 7)",
		"sw-block ops chunk detach --timeout 120s",
		"local end=$(( SECONDS + 5 ))",
		"end = time.monotonic()+(240 if peers else 120)",
		"timeout --signal=KILL 19s cmd",
		"for i in $(seq 1 240); do",
		"  a", "  b", "  c", "  d",
		"  sleep 0.5",
		"done",
		"for i in range(30):",
		"    check()",
		"    time.sleep(2)",
		"echo after",
		"for j in $(seq 1 10); do",
		"  for p in a b; do x; done",
		"  for q in c; do",
		"    sleep 9",
		"  done",
		"  sleep 0.25",
		"done",
	}, "\n")
	got := textBounds("s:", text)
	want := map[string]string{
		"s: timeout timeout 45 systemctl stop u":                         "45s",
		"s: --max-time curl --max-time 5 u":                              "5s",
		"s: deadline end=time.monotonic()+300":                           "300s",
		"s: timeout= p.wait(timeout = 7)":                                "7s",
		"s: --timeout sw-block ops chunk detach --timeout 120s":          "120s",
		"s: unclassified local end=$(( SECONDS + 5 ))":                   "5",
		"s: unclassified end = time.monotonic()+(240 if peers else 120)": "240,120",
		"s: unclassified timeout --signal=KILL 19s cmd":                  "19",
		"s: poll for i in $(seq 1 240); do":                              "120s",
		"s: poll for i in range(30):":                                    "60s",
		"s: poll for j in $(seq 1 10); do":                               "2.5s", // its own sleep, not the inner loop's
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%q = %q, want %q", k, got[k], v)
		}
	}
	for k := range got {
		if strings.Contains(k, "99") {
			t.Errorf("a comment was listed: %q", k)
		}
	}
}

// A command's literal --timeout in the product actions is a bound, and
// changing it changes the census.
func TestBoundCensusActionCommandForms(t *testing.T) {
	doc := `{"actions":[{"action":"a","variants":[{"command":["sw-block","ops","chunk","detach","--timeout","77s"]}]}]}`
	got := actionDocBounds(t, []byte(doc))
	if got["actions.json:a/variants[0]/command words --timeout sw-block ops chunk detach --timeout 77s"] != "77s" {
		t.Errorf("a command's --timeout was not listed: %v", got)
	}
	changed := actionDocBounds(t, []byte(strings.Replace(doc, "77s", "999s", 1)))
	if _, ok := changed["actions.json:a/variants[0]/command words --timeout sw-block ops chunk detach --timeout 999s"]; !ok {
		t.Errorf("a changed --timeout was not seen: %v", changed)
	}
}

// A basis is unmeasured, a progress signal, a parameter, or a measurement with
// its scale and run, at most half the value; a rewrite keeps a basis only
// while the value it was stated for is unchanged.
func TestBoundCensusBasisAndRewrite(t *testing.T) {
	for _, c := range []struct {
		value, basis string
		ok           bool
	}{
		{"90", "unmeasured", true},
		{"5m", "progress: verify progress lines", true},
		{"{{ verify_minutes }}", "param: verify_minutes", true},
		{"30m", "measured: 12m29s at 256 GiB 7 snapshots, run open-gate-2", true},
		{"20m", "measured: 12m29s at 256 GiB 7 snapshots, run open-gate-2", false}, // under 2x
		{"30m", "measured: guess", false},
		{"30m", "measured: 12m29s", false}, // no scale or run
		{"90", "guess", false},
		{"90", "param: ", false},
	} {
		if got := checkBasis(c.value, c.basis) == ""; got != c.ok {
			t.Errorf("checkBasis(%q, %q) valid=%v, want %v", c.value, c.basis, got, c.ok)
		}
	}
	listed := []boundEntry{{ID: "a", Value: "30m", Basis: "measured: 12m at x, run r"}, {ID: "b", Value: "90", Basis: "progress: p"}}
	out := mergeBounds(map[string]string{"a": "60m", "b": "90", "c": "5s"}, listed)
	want := map[string]string{"a": "unmeasured", "b": "progress: p", "c": "unmeasured"}
	for _, e := range out {
		if e.Basis != want[e.ID] {
			t.Errorf("rewrite: %s basis %q, want %q", e.ID, e.Basis, want[e.ID])
		}
	}
}

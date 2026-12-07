package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

var hunk = regexp.MustCompile(`^@@ -[0-9]+(?:,[0-9]+)? \+([0-9]+)(?:,[0-9]+)? @@`)

func addedLines(diff []byte) map[int]bool {
	added := make(map[int]bool)
	line := 0
	for _, row := range strings.Split(string(diff), "\n") {
		if match := hunk.FindStringSubmatch(row); match != nil {
			line, _ = strconv.Atoi(match[1])
			continue
		}
		if line == 0 || row == "" {
			continue
		}
		switch row[0] {
		case '+':
			added[line] = true
			line++
		case ' ':
			line++
		}
	}
	return added
}

func rawAPI(pkg, name string) string {
	switch pkg {
	case "time":
		if name == "Sleep" || name == "After" || name == "AfterFunc" {
			return pkg + "." + name
		}
	case "context":
		if name == "WithTimeout" || name == "WithDeadline" || name == "WithTimeoutCause" || name == "WithDeadlineCause" {
			return pkg + "." + name
		}
	case "os/exec":
		if name == "Command" || name == "CommandContext" || name == "Cmd" {
			return pkg + "." + name
		}
	}
	if pkg == "" && name == "Wait" {
		return "raw Wait"
	}
	return ""
}

func violations(path string, src []byte, added map[int]bool) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}
	imports := map[string]string{}
	for _, spec := range file.Imports {
		pkg, _ := strconv.Unquote(spec.Path.Value)
		parts := strings.Split(pkg, "/")
		name := parts[len(parts)-1]
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = pkg
	}
	var findings []string
	report := func(n ast.Node, api string) {
		if api == "" {
			return
		}
		start, end := fset.Position(n.Pos()).Line, fset.Position(n.End()).Line
		for line := start; line <= end; line++ {
			if added[line] {
				findings = append(findings, fmt.Sprintf("%s:%d: %s", path, start, api))
				return
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			switch fun := v.Fun.(type) {
			case *ast.SelectorExpr:
				var pkg string
				if id, ok := fun.X.(*ast.Ident); ok && id.Obj == nil {
					pkg = imports[id.Name]
				}
				report(v, rawAPI(pkg, fun.Sel.Name))
			case *ast.Ident:
				if fun.Obj == nil {
					report(v, rawAPI(imports["."], fun.Name))
				}
			}
		case *ast.CompositeLit:
			if selector, ok := v.Type.(*ast.SelectorExpr); ok {
				if id, ok := selector.X.(*ast.Ident); ok && id.Obj == nil {
					report(v, rawAPI(imports[id.Name], selector.Sel.Name))
				}
			}
		case *ast.ImportSpec:
			if v.Name != nil && v.Name.Name == "." {
				pkg, _ := strconv.Unquote(v.Path.Value)
				if pkg == "time" || pkg == "context" || pkg == "os/exec" {
					report(v, "dot import of "+pkg)
				}
			}
		}
		return true
	})
	return findings, nil
}

func git(args ...string) ([]byte, error) {
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		var detail string
		if failure, ok := err.(*exec.ExitError); ok {
			detail = string(failure.Stderr)
		}
		return nil, fmt.Errorf("git %s: %w %s", strings.Join(args, " "), err, detail)
	}
	return out, nil
}

func check(base, head string) error {
	merge, err := git("merge-base", "--all", base, head)
	if err != nil {
		return err
	}
	bases := strings.Fields(string(merge))
	if len(bases) != 1 {
		return fmt.Errorf("expected one merge base, found %d", len(bases))
	}
	diffArgs := []string{"diff", "--no-renames", "--no-ext-diff", "--no-textconv"}
	names, err := git(append(diffArgs, "--name-only", "--diff-filter=AMT", "-z", bases[0], head, "--", "*_test.go")...)
	if err != nil {
		return err
	}
	failed := false
	for _, path := range strings.Split(string(names), "\x00") {
		if path == "" {
			continue
		}
		diff, err := git(append(diffArgs, "--text", "--unified=0", bases[0], head, "--", ":(literal)"+path)...)
		if err != nil {
			return err
		}
		added := addedLines(diff)
		if len(added) == 0 {
			continue
		}
		src, err := git("show", head+":"+path)
		if err != nil {
			return err
		}
		findings, err := violations(path, src, added)
		if err != nil {
			return err
		}
		for _, finding := range findings {
			fmt.Fprintln(os.Stderr, finding)
			failed = true
		}
	}
	if failed {
		return fmt.Errorf("new raw waits or subprocess launches in Go tests; use internal/testkit")
	}
	return nil
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: testrawwait <base> <head>")
		os.Exit(2)
	}
	if err := check(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

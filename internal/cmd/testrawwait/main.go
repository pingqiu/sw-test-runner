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
		switch name {
		case "Sleep", "After", "AfterFunc", "NewTimer", "NewTicker", "Tick":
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
	touchesAdded := func(start, end token.Pos) bool {
		for line := fset.Position(start).Line; line <= fset.Position(end).Line; line++ {
			if added[line] {
				return true
			}
		}
		return false
	}
	record := func(pos token.Pos, api string) {
		findings = append(findings, fmt.Sprintf("%s:%d: %s", path, fset.Position(pos).Line, api))
	}
	report := func(n ast.Node, api string) {
		if api != "" && touchesAdded(n.Pos(), n.End()) {
			record(n.Pos(), api)
		}
	}
	// A select bounds only its communication, not receives in its body
	// or in expressions evaluated before the select picks a case.
	selectReceives := make(map[*ast.UnaryExpr]bool)
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.SelectStmt:
			headerAdded := touchesAdded(v.Select, v.Body.Lbrace)
			if len(v.Body.List) == 0 {
				if headerAdded {
					record(v.Select, "empty select")
				}
				break
			}
			hasEscape := false
			for _, stmt := range v.Body.List {
				clause := stmt.(*ast.CommClause)
				headerAdded = headerAdded || touchesAdded(clause.Case, clause.Colon)
				if clause.Comm == nil {
					hasEscape = true
				}
				if recv := communicationReceive(clause.Comm); recv != nil {
					selectReceives[recv] = true
					hasEscape = hasEscape || isDoneCall(recv.X)
				}
			}
			if headerAdded && !hasEscape {
				record(v.Select, "select without default or Done() receive")
			}
		case *ast.UnaryExpr:
			if v.Op == token.ARROW && !selectReceives[v] {
				report(v, "channel receive outside select communication")
			}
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

func communicationReceive(stmt ast.Stmt) *ast.UnaryExpr {
	var expr ast.Expr
	switch comm := stmt.(type) {
	case *ast.ExprStmt:
		expr = comm.X
	case *ast.AssignStmt:
		if len(comm.Rhs) == 1 {
			expr = comm.Rhs[0]
		}
	}
	if recv, ok := ast.Unparen(expr).(*ast.UnaryExpr); ok && recv.Op == token.ARROW {
		return recv
	}
	return nil
}

func isDoneCall(expr ast.Expr) bool {
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	method, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	return ok && method.Sel.Name == "Done"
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

func isTestCode(path string) bool {
	if strings.HasSuffix(path, "_test.go") {
		return true
	}
	if !strings.HasSuffix(path, ".go") || strings.HasPrefix(path, "internal/testkit/") {
		return false
	}
	parts := strings.Split(path, "/")
	for _, part := range parts[:len(parts)-1] {
		switch part {
		case "fixtures", "testhelpers", "testutil", "testutils", "testkit":
			return true
		}
	}
	return false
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
	diffArgs := []string{"diff", "--no-ext-diff", "--no-textconv"}
	// Discover renames over the entire tree before filtering destination paths.
	names, err := git(append(diffArgs, "--find-renames", "--name-status", "--diff-filter=AMRT", "-z", bases[0], head)...)
	if err != nil {
		return err
	}
	failed := false
	paths := strings.Split(strings.TrimSuffix(string(names), "\x00"), "\x00")
	for len(paths) > 1 {
		status, path := paths[0], paths[1]
		paths = paths[2:]
		oldPath := ""
		if strings.HasPrefix(status, "R") {
			if len(paths) == 0 {
				return fmt.Errorf("missing destination for renamed file %q", path)
			}
			oldPath, path = path, paths[0]
			paths = paths[1:]
		}
		if !isTestCode(path) {
			continue
		}
		args := append(diffArgs, "--text", "--unified=0")
		var diff []byte
		if oldPath != "" {
			diff, err = git(append(args, bases[0]+":"+oldPath, head+":"+path)...)
		} else {
			diff, err = git(append(args, "--no-renames", bases[0], head, "--", ":(literal)"+path)...)
		}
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

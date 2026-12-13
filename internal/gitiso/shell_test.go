package gitiso

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Both hand-maintained policies must name the same exact variables and prefixes.
// rota:tree-scan
func TestShellVariablesMatchGo(t *testing.T) {
	goSource, err := os.ReadFile("gitiso.go")
	if err != nil {
		t.Fatal(err)
	}
	shellSource, err := os.ReadFile("../../test/lib/isolate.sh")
	if err != nil {
		t.Fatal(err)
	}
	if mismatch := gitIsolationMismatch(t, goSource, shellSource); mismatch != "" {
		t.Fatal(mismatch)
	}

	// Mutate the real sources, including both wildcard prefixes and pinned names.
	for _, name := range []string{
		"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_",
		"GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM",
	} {
		for _, side := range []string{"Go", "shell"} {
			t.Run(side+"/"+name, func(t *testing.T) {
				goMutation, shellMutation := goSource, shellSource
				if side == "Go" {
					goMutation = []byte(strings.ReplaceAll(string(goSource), name, "REMOVED_CONFIG"))
				} else {
					shellMutation = []byte(strings.ReplaceAll(string(shellSource), name, "REMOVED_CONFIG"))
				}
				got := gitIsolationMismatch(t, goMutation, shellMutation)
				if !strings.Contains(got, "missing from "+side+": "+name) {
					t.Fatalf("removing %s from %s: got %q; want missing-variable diagnostic", name, side, got)
				}
			})
		}
	}
}

func gitIsolationMismatch(t *testing.T, goSource, shellSource []byte) string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "gitiso.go", goSource, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Prefix literals represent shell wildcard patterns rather than exact names.
	prefixes := map[*ast.BasicLit]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if ok && selector.Sel.Name == "HasPrefix" {
			if literal, ok := call.Args[1].(*ast.BasicLit); ok {
				prefixes[literal] = true
			}
		}
		return true
	})
	names := regexp.MustCompile(`^GIT_[A-Z0-9_]+$`)
	goVars := map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Fatal(err)
		}
		name, _, _ := strings.Cut(value, "=")
		if names.MatchString(name) {
			if prefixes[literal] {
				name += "*"
			}
			goVars[name] = true
		}
		return true
	})
	shellVars := map[string]bool{}
	shellNames := regexp.MustCompile(`\bGIT_[A-Z0-9_]+\*?`)
	for _, line := range strings.Split(string(shellSource), "\n") {
		// Comments must not hide a missing policy entry on either side.
		code, _, _ := strings.Cut(line, "#")
		for _, name := range shellNames.FindAllString(code, -1) {
			shellVars[name] = true
		}
	}
	if len(goVars) == 0 || len(shellVars) == 0 {
		t.Fatal("git isolation check found an empty variable set")
	}
	var missing []string
	for name := range goVars {
		if !shellVars[name] {
			missing = append(missing, "missing from shell: "+name)
		}
	}
	for name := range shellVars {
		if !goVars[name] {
			missing = append(missing, "missing from Go: "+name)
		}
	}
	slices.Sort(missing)
	return strings.Join(missing, "\n")
}

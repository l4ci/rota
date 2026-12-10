package cli

import (
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/hook"
)

// The worker guard reads every rota flag value as data except those in
// hook.ExecutedFlags (#4725), so a verb that gains a flag it runs as shell
// must be listed there. Two tests find one: by what the flag's help says and
// by which functions reach a shell.

// commandWords marks flag help that talks about running something.
var commandWords = regexp.MustCompile(`(?i)\b(command|shell|script)\b`)

// notExecuted are the flags whose help matches commandWords and whose value
// rota never runs.
var notExecuted = map[string]string{
	"keepalive run --config-dir": "a directory the command after -- starts under",
}

func TestGuardKnowsEveryExecutedFlag(t *testing.T) {
	found := map[string]bool{}
	var walk func(c *Command, path string)
	walk = func(c *Command, path string) {
		if c.Verb != nil {
			fs := newFlagSet(path)
			c.Verb(fs)
			fs.VisitAll(func(f *flag.Flag) {
				if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
					return
				}
				key := path + " --" + f.Name
				executed := hook.ExecutedFlags[path] == f.Name
				if executed {
					found[path] = true
				}
				if !executed && commandWords.MatchString(f.Usage) {
					found[key] = true
					if notExecuted[key] == "" {
						t.Errorf("%s: its help (%q) speaks of a command: if rota runs the value, add it to hook.ExecutedFlags, else to notExecuted", key, f.Usage)
					}
				}
			})
		}
		for _, s := range c.Subs {
			walk(s, strings.TrimSpace(path+" "+s.Name))
		}
	}
	walk(Tree(), "")
	for path, name := range hook.ExecutedFlags {
		if !found[path] {
			t.Errorf("hook.ExecutedFlags names %q --%s, which the verb tree does not define", path, name)
		}
	}
	for key := range notExecuted {
		if !found[key] {
			t.Errorf("notExecuted names %q, which needs no entry", key)
		}
	}
}

// shellCallers are the functions in this package that run a shell, with what
// they run. A new one fails the test below: if the command comes from a flag,
// list the flag in hook.ExecutedFlags.
var shellCallers = map[string]string{
	"statuslineDump":  "statusline dump --then",
	"targetedProof":   "worker done --proof",
	"proofRecord":     "the words after -- of proof record",
	"runProofCommand": "its caller's command",
}

// rota:tree-scan
func TestGuardKnowsEveryShellCaller(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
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
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if runsShell(n) {
					found[fn.Name.Name] = true
				}
				return true
			})
		}
	}
	got, want := sortedKeys(found), sortedKeys(shellCallers)
	if !slices.Equal(got, want) {
		t.Errorf("functions that run a shell: %v, listed: %v: see shellCallers", got, want)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// runsShell: n calls a shell runner, or names a shell as a command.
func runsShell(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.CallExpr:
		switch fn := n.Fun.(type) {
		case *ast.Ident:
			return fn.Name == "runProofCommand"
		case *ast.SelectorExpr:
			return slices.Contains([]string{"Shell", "ShellEnv", "RunShell"}, fn.Sel.Name)
		}
	case *ast.KeyValueExpr:
		key, ok := n.Key.(*ast.Ident)
		lit, isLit := n.Value.(*ast.BasicLit)
		if !ok || !isLit || key.Name != "Name" {
			return false
		}
		s, err := strconv.Unquote(lit.Value)
		return err == nil && (s == "sh" || s == "bash")
	}
	return false
}

// treescan keeps tests that inspect other repository files in the fast tier.
// Tests declare scans by using sourceguard.Walk or a rota:tree-scan directive.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/l4ci/rota/internal/sourceguard"
)

// registry holds only what discovery cannot know: why a discovered test is
// exempt from the fast tier. The tier itself is derived by scans.
type registry struct {
	Fixtures map[string]string `json:"fixtures"`
}

type inventory struct {
	Tests      map[string]bool
	Candidates map[string]bool
}

type function struct {
	scans bool
	calls []string
	test  string
}

func main() {
	check := flag.Bool("check", false, "validate registry without running tests")
	list := flag.Bool("list", false, "validate registry and print the planned test command")
	flag.Parse()
	if flag.NArg() != 0 {
		fatal(fmt.Errorf("unexpected arguments: %v", flag.Args()))
	}
	root, err := os.Getwd()
	if err != nil {
		fatal(err)
	}
	r, err := readRegistry(filepath.Join(root, "test", "treescan", "registry.json"))
	if err != nil {
		fatal(err)
	}
	inv, err := discover(root)
	if err != nil {
		fatal(err)
	}
	if err := validate(r, inv); err != nil {
		fatal(err)
	}
	args := command(scans(r, inv))
	if *list && len(args) > 0 {
		fmt.Printf("go test -count=1 -run %s %s\n", strconv.Quote(args[3]), strings.Join(args[4:], " "))
		return
	}
	if *check || len(args) == 0 {
		return
	}
	cmd := exec.Command("go", args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = root, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fatal(err)
	}
}

func fatal(err error) { fmt.Fprintln(os.Stderr, "treescan:", err); os.Exit(1) }

func readRegistry(name string) (registry, error) {
	var r registry
	raw, err := os.ReadFile(name)
	if err != nil {
		return r, err
	}
	// encoding/json normally accepts duplicate object keys, hiding stale entries.
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := uniqueJSON(dec); err != nil {
		return r, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return r, fmt.Errorf("registry must contain one JSON value")
	}
	dec = json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return r, err
	}
	if r.Fixtures == nil {
		return r, fmt.Errorf("registry requires a fixtures object")
	}
	return r, nil
}

func uniqueJSON(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		if delim == '{' {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			s, ok := key.(string)
			if !ok {
				return fmt.Errorf("invalid object key")
			}
			if seen[s] {
				return fmt.Errorf("duplicate registry key %q", s)
			}
			seen[s] = true
		}
		if err := uniqueJSON(dec); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

func testName(name string) bool {
	if name == "TestMain" || !strings.HasPrefix(name, "Test") {
		return false
	}
	for _, r := range strings.TrimPrefix(name, "Test") {
		return !unicode.IsLower(r)
	}
	return true
}

// discover reads declarations, including build-tagged files. Local helper
// references propagate the declaration across files within one Go package.
// Disk operations, source path strings and external commands imply nothing.
func discover(root string) (inventory, error) {
	inv := inventory{Tests: map[string]bool{}, Candidates: map[string]bool{}}
	groups := map[string]map[string][]function{}
	err := sourceguard.Walk(root, func(name, rel string) error {
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		pkg := "./" + filepath.ToSlash(filepath.Dir(rel))
		if filepath.Dir(rel) == "." {
			pkg = "."
		}
		group := pkg + ":" + file.Name.Name
		if groups[group] == nil {
			groups[group] = map[string][]function{}
		}
		imports := map[string]bool{}
		for _, imp := range file.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			if p != "github.com/l4ci/rota/internal/sourceguard" {
				continue
			}
			alias := "sourceguard"
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			imports[alias] = true
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			f := function{}
			if fn.Doc != nil {
				for _, comment := range fn.Doc.List {
					if strings.TrimSpace(strings.TrimPrefix(comment.Text, "//")) == "rota:tree-scan" {
						f.scans = true
					}
				}
			}
			if strings.HasSuffix(name, "_test.go") && fn.Recv == nil && testName(fn.Name.Name) {
				f.test = pkg + "/" + fn.Name.Name
				inv.Tests[f.test] = true
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				// References include helpers passed to t.Run or assigned locally.
				if id, ok := n.(*ast.Ident); ok {
					f.calls = append(f.calls, id.Name)
					if imports["."] && id.Name == "Walk" {
						f.scans = true
					}
				}
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && imports[id.Name] && sel.Sel.Name == "Walk" {
						f.scans = true
					}
				}
				return true
			})
			groups[group][fn.Name.Name] = append(groups[group][fn.Name.Name], f)
		}
		return nil
	})
	if err != nil {
		return inv, err
	}
	for _, funcs := range groups {
		var reachesScan func(string, map[string]bool) bool
		reachesScan = func(name string, seen map[string]bool) bool {
			if seen[name] {
				return false
			}
			seen[name] = true
			for _, f := range funcs[name] {
				if f.scans {
					return true
				}
				for _, next := range f.calls {
					if reachesScan(next, seen) {
						return true
					}
				}
			}
			return false
		}
		for name, variants := range funcs {
			for _, f := range variants {
				if f.test != "" && reachesScan(name, map[string]bool{}) {
					inv.Candidates[f.test] = true
				}
			}
		}
	}
	return inv, nil
}

func validate(r registry, inv inventory) error {
	var problems []string
	for key, reason := range r.Fixtures {
		if strings.TrimSpace(reason) == "" {
			problems = append(problems, "fixture needs a reason: "+key)
		}
		if !inv.Tests[key] {
			problems = append(problems, "stale fixture "+key)
		} else if !inv.Candidates[key] {
			problems = append(problems, "fixture is not a declared scan: "+key)
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		return fmt.Errorf("registry validation failed:\n%s", strings.Join(problems, "\n"))
	}
	return nil
}

func command(tier map[string][]string) []string {
	if len(tier) == 0 {
		return nil
	}
	packages, names := []string{}, []string{}
	seen := map[string]bool{}
	for pkg, tests := range tier {
		packages = append(packages, pkg)
		for _, name := range tests {
			if !seen[name] {
				names = append(names, regexp.QuoteMeta(name))
				seen[name] = true
			}
		}
	}
	sort.Strings(packages)
	sort.Strings(names)
	return append([]string{"test", "-count=1", "-run", "^(" + strings.Join(names, "|") + ")$"}, packages...)
}

// scans is the fast tier: every discovered tree scan not exempted as a fixture,
// grouped by package. Adding a scan test needs no registry edit.
func scans(r registry, inv inventory) map[string][]string {
	tier := map[string][]string{}
	for key := range inv.Candidates {
		if _, exempt := r.Fixtures[key]; exempt {
			continue
		}
		slash := strings.LastIndex(key, "/")
		tier[key[:slash]] = append(tier[key[:slash]], key[slash+1:])
	}
	for _, names := range tier {
		sort.Strings(names)
	}
	return tier
}

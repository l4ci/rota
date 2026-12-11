package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeSource(t *testing.T, root, name, source string) {
	t.Helper()
	file := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestRegistry(t *testing.T) {
	root := filepath.Join("..", "..")
	r, err := readRegistry(filepath.Join(root, "test", "treescan", "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	inv, err := discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := validate(r, inv); err != nil {
		t.Fatal(err)
	}
	if len(scans(r, inv)) == 0 {
		t.Fatal("derived tier is empty")
	}
}

func TestStaleAndReasonlessFixtures(t *testing.T) {
	inv := inventory{Tests: map[string]bool{"./p/TestGuard": true, "./p/TestPlain": true}, Candidates: map[string]bool{"./p/TestGuard": true}}
	for name, r := range map[string]registry{
		"stale fixture": {Fixtures: map[string]string{"./p/TestMissing": "Temporary fixture."}},
		"empty reason":  {Fixtures: map[string]string{"./p/TestGuard": " "}},
		"not a scan":    {Fixtures: map[string]string{"./p/TestPlain": "Not declared as a scan."}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := validate(r, inv); err == nil {
				t.Fatal("invalid registry accepted")
			}
		})
	}
}

func TestRegistryRejectsDuplicateJSONKeys(t *testing.T) {
	file := filepath.Join(t.TempDir(), "registry.json")
	if err := os.WriteFile(file, []byte(`{"fixtures":{"./p/TestA":"a","./p/TestA":"b"}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readRegistry(file); err == nil || !strings.Contains(err.Error(), "duplicate registry key") {
		t.Fatalf("duplicate key accepted: %v", err)
	}
}

func TestCommandForcesFreshRunsAndExactNames(t *testing.T) {
	got := command(map[string][]string{"./z": {"TestZ"}, "./a": {"TestA"}})
	want := []string{"test", "-count=1", "-run", "^(TestA|TestZ)$", "./a", "./z"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("command = %q, want %q", got, want)
	}
}

func TestDeclaredScansAndWalkerHelpers(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "scan_test.go", `package scan
import ("os"; "testing")
// rota:tree-scan
func TestDeclared(t *testing.T) {}
func TestWalker(t *testing.T) { first(t) }
func TestFixture(t *testing.T) { second(t) }
func TestUndeclared(t *testing.T) { os.ReadDir(".") }
func TestReference(t *testing.T) { t.Run("walk", first) }
`)
	writeSource(t, root, "helper_test.go", `package scan
import (g "github.com/l4ci/rota/internal/sourceguard"; "testing")
func first(t *testing.T) { second(t) }
func second(t *testing.T) { first(t); g.Walk(".", nil) }
`)
	writeSource(t, root, "external_test.go", `package scan_test
import "testing"
func TestExternal(t *testing.T) { first() }
func first() {}
`)
	inv, err := discover(root)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"./TestDeclared": true, "./TestWalker": true, "./TestFixture": true, "./TestReference": true}
	if !reflect.DeepEqual(inv.Candidates, want) {
		t.Fatalf("declared scans = %v, want %v", inv.Candidates, want)
	}
	r := registry{Fixtures: map[string]string{"./TestFixture": "Runs the shared guard against planted files."}}
	if err := validate(r, inv); err != nil {
		t.Fatal(err)
	}
	wantTier := map[string][]string{".": {"TestDeclared", "TestReference", "TestWalker"}}
	if got := scans(r, inv); !reflect.DeepEqual(got, wantTier) {
		t.Fatalf("tier=%v, want %v", got, wantTier)
	}
}

package rotatree

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"testing"
)

func TestRoundScratchPrivateOwnership(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	owner := ScratchOwner{Round: 1, Slot: "ben", Attempt: "first", Issue: "12", Branch: "ben/12"}
	if err := MarkScratch(dir, "worker", []ScratchOwner{owner}); err != nil {
		t.Fatal(err)
	}
	if err := MarkScratch(dir, "worker", []ScratchOwner{owner}); err == nil {
		t.Fatal("replaced ownership")
	}
	if _, err := os.Stat(filepath.Join(dir, ScratchMarker)); err != nil {
		t.Fatal(err)
	}
	if err := MarkScratch(t.TempDir(), "worker", nil); err == nil {
		t.Fatal("accepted unknown owner")
	}
	public := t.TempDir()
	os.Chmod(public, 0755)
	if err := MarkScratch(public, "worker", []ScratchOwner{owner}); err == nil {
		t.Fatal("accepted shared directory")
	}
}

func TestNewScratchFailedRecordLeavesNothing(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := writeMarker
	t.Cleanup(func() { writeMarker = real })
	writeMarker = func(f *os.File, b []byte) (int, error) {
		n, err := real(f, b[:len(b)/2])
		if err != nil {
			return n, err
		}
		return n, syscall.ENOSPC
	}
	owner := ScratchOwner{Round: 1, Slot: "ben", Attempt: "first", Issue: "12", Branch: "ben/12"}
	dir, err := NewScratch(parent, "worker", []ScratchOwner{owner})
	if !errors.Is(err, syscall.ENOSPC) || dir != "" {
		t.Fatalf("got %q, %v", dir, err)
	}
	left, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// The gate script allocates on its own, under the documented protocol for
// custom gates. A prefix the landed cleanup does not know is never cleaned.
// rota:tree-scan
func TestGateScriptPrefixesAreGateScratch(t *testing.T) {
	for file, re := range map[string]*regexp.Regexp{
		"gate.sh":              regexp.MustCompile(`mktemp -d "\$\{?PROJECT_TMP\}?/([^"/]+?)X{6}"`),
		"lib/scratch-owner.py": regexp.MustCompile(`"(rota-gate-[a-z]+-)"`),
	} {
		b, err := os.ReadFile(filepath.Join("..", "..", "test", file))
		if err != nil {
			t.Fatal(err)
		}
		found := re.FindAllSubmatch(b, -1)
		if len(found) < 2 {
			t.Fatalf("test/%s: found %d gate prefixes, want at least 2", file, len(found))
		}
		for _, m := range found {
			if !ScratchName(ScratchGate, string(m[1])+"abc123") {
				t.Errorf("test/%s uses prefix %q, which the landed cleanup does not recognise", file, m[1])
			}
		}
	}
}

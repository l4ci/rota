package rotatree

import (
	"os"
	"path/filepath"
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

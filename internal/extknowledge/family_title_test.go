package extknowledge

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A title held anywhere in a split topic family (README, subtopic, stray flat
// file) makes add to the parent, a subtopic or a new subtopic a no-op.
func TestAddTitleTakenInSplitFamilyWritesNothing(t *testing.T) {
	for _, tc := range []struct {
		name, topic, title string
		stray              bool
	}{
		{"parent, held by a subtopic", "Godot", "RPC authority", false},
		{"subtopic, held by the README", "Godot: Networking", "signals", false},
		{"new subtopic, held by a subtopic", "Godot: Lobby", "RPC authority", false},
		{"parent, held by the stray file", "Godot", "Old write", true},
		{"subtopic, held by the stray file", "Godot: Networking", "Old write", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := splitFixture(t, "")
			if tc.stray {
				f = strayFixture(t)
			}
			n := commitCount(t, f)
			res, err := f.clone().Add(context.Background(), AddIn{Topic: tc.topic, Title: tc.title, Body: "again.", Date: "2026-10-25"})
			if err != nil || res.Changed {
				t.Fatalf("res = %+v err = %v, want unchanged", res, err)
			}
			if commitCount(t, f) != n {
				t.Fatal("a duplicate add wrote a commit")
			}
			if _, err := os.Stat(filepath.Join(f.a, "topics/godot/lobby.md")); err == nil {
				t.Fatal("a duplicate add created a subtopic file")
			}
		})
	}
}

func TestAddTitleFromAnUnrelatedTopicIsAccepted(t *testing.T) {
	f := splitFixture(t, "")
	res, err := f.clone().Add(context.Background(), AddIn{Topic: "Go", Title: "RPC authority", Body: "elsewhere.", Date: "2026-10-25"})
	if err != nil || !res.Changed {
		t.Fatalf("res = %+v err = %v, want added", res, err)
	}
}

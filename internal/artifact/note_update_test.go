package artifact_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/artifact/artifacttest"
)

// slowNotes reads every spelling of one issue as the same note, as the tracker
// does, and lets a read finish before a write starts: the window a lost update
// needs.
type slowNotes struct {
	mu sync.Mutex
	*artifacttest.Notes
}

func (n *slowNotes) NoteGet(ref, kind string) (string, bool, error) {
	n.mu.Lock()
	t, ok, err := n.Notes.NoteGet("7", kind)
	n.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	return t, ok, err
}

func (n *slowNotes) NotePut(ref, kind, text string) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.Notes.NotePut("7", kind, text)
}

// Overlapping updates on one item keep every edit, whatever spelling each was
// given and whichever checkout (one shared lockDir) it came from.
func TestUpdateNoteKeepsEveryConcurrentEdit(t *testing.T) {
	lockDir := t.TempDir()
	notes := &slowNotes{Notes: artifacttest.NewNotes()}
	open := func() (artifact.Notes, error) { return notes, nil }
	spellings := []string{"7", "#7", "F7", "7", "#7", "F7"}
	var wg sync.WaitGroup
	for i, id := range spellings {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			_, err := artifact.UpdateNote(lockDir, id, "design", open, func(old string, _ bool) (string, bool, error) {
				return old + fmt.Sprintf("edit %d\n", i), true, nil
			})
			if err != nil {
				t.Errorf("update %s: %v", id, err)
			}
		}(i, id)
	}
	wg.Wait()
	got, _, _ := notes.Notes.NoteGet("7", "design")
	if n := strings.Count(got, "edit "); n != len(spellings) {
		t.Errorf("edits kept = %d, want %d: %q", n, len(spellings), got)
	}
}

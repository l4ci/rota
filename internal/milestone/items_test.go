package milestone

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/fsio"
)

func itemsProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(detailPath(root, "M01")[:strings.LastIndex(detailPath(root, "M01"), "/")], 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(detailPath(root, "M01"), []byte(mustStub(t, "M01", "One", "s", nil, "2026-01-01")), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// syncItems drives SyncItemsWith with a fixed list.
func syncItems(root, id string, items []ItemRef) (bool, error) {
	return SyncItemsWith(root, id, func() ([]ItemRef, error) { return items, nil })
}

func TestSyncItems(t *testing.T) {
	items := []ItemRef{
		{ID: "F01", Title: "First [x]", Detail: ".rota/features/F01.md"},
		{ID: "B02", Title: "Second"},
	}
	t.Run("adds a linked list and is idempotent", func(t *testing.T) {
		root := itemsProject(t)
		changed, err := syncItems(root, "M01", items)
		if err != nil || !changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		got := read(t, detailPath(root, "M01"))
		if !strings.Contains(got, "## Items\n") || !strings.Contains(got, "- [[F01] First \\[x\\]](../features/F01.md)\n") || !strings.Contains(got, "- [B02] Second\n") {
			t.Fatalf("section missing:\n%s", got)
		}
		if changed, err = syncItems(root, "M01", items); err != nil || changed {
			t.Fatalf("second run changed=%v err=%v", changed, err)
		}
	})
	t.Run("keeps text outside the section", func(t *testing.T) {
		root := itemsProject(t)
		p := detailPath(root, "M01")
		if _, err := syncItems(root, "M01", items); err != nil {
			t.Fatal(err)
		}
		withTail := read(t, p) + "\n## After\n\nhand-written\n"
		if err := os.WriteFile(p, []byte(withTail), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := syncItems(root, "M01", items[:1]); err != nil {
			t.Fatal(err)
		}
		got := read(t, p)
		if strings.Contains(got, "Second") || !strings.Contains(got, "\n## After\n\nhand-written\n") || !strings.Contains(got, "## Goal") {
			t.Fatalf("outside text lost or stale item kept:\n%s", got)
		}
	})
	t.Run("no items and no section writes nothing", func(t *testing.T) {
		root := itemsProject(t)
		before := read(t, detailPath(root, "M01"))
		if changed, err := syncItems(root, "M01", nil); err != nil || changed || read(t, detailPath(root, "M01")) != before {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
	})
	t.Run("emptied list keeps the section", func(t *testing.T) {
		root := itemsProject(t)
		syncItems(root, "M01", items)
		if changed, err := syncItems(root, "M01", nil); err != nil || !changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		if got := read(t, detailPath(root, "M01")); !strings.Contains(got, "## Items") || strings.Contains(got, "F01") {
			t.Fatalf("got:\n%s", got)
		}
	})
	t.Run("unknown milestone", func(t *testing.T) {
		if _, err := syncItems(t.TempDir(), "M09", items); exitOf(err) != 3 {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestSyncItemsWithReadsUnderLock(t *testing.T) {
	root := itemsProject(t)
	var lockErr error
	_, err := SyncItemsWith(root, "M01", func() ([]ItemRef, error) {
		lockErr = fsio.Locked(detailPath(root, "M01"), 100*time.Millisecond, func() error { return nil })
		return []ItemRef{{ID: "B02", Title: "Second"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(lockErr, fsio.ErrLockTimeout) {
		t.Fatalf("items callback ran outside the milestone lock: %v", lockErr)
	}
}

func mustStub(t *testing.T, id, title, summary string, depends []string, today string) string {
	t.Helper()
	s, err := StubOn(id, title, summary, depends, today)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSyncItemsReadFailure(t *testing.T) {
	root := itemsProject(t)
	p := detailPath(root, "M01")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	changed, err := SyncItemsWith(root, "M01", func() ([]ItemRef, error) {
		t.Fatal("items read despite unreadable milestone")
		return nil, nil
	})
	var cause *os.PathError
	if changed || exitOf(err) != 5 || !errors.As(err, &cause) || cause.Path != p {
		t.Fatalf("changed=%v error=%v; want exit 5 with path cause", changed, err)
	}
}

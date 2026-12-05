package backlog

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/tracker"
)

func replaceWith(text string) func(string) (string, error) {
	return func(string) (string, error) { return text, nil }
}

func TestIssuesUpdateDetail(t *testing.T) {
	withBlock := Issue{Key: tracker.NumKey(2), Title: "T", State: "open", Body: "old text\n\n<!-- rota:fields\nRelated: #77\nRepos: web\n-->"}
	closed := Issue{Key: tracker.NumKey(3), Title: "T", State: "closed"}
	for _, c := range []struct {
		name, ref string
		err       error
		calls     string
	}{
		{"keeps the fields block", "2", nil, `get[2] edit[2,{"body":"new text\n\n<!-- rota:fields\nRelated: #77\nRepos: web\n-->"}]`},
		{"missing", "99", ErrNotFound, `get[99]`},
		{"closed", "3", ErrClosed, `get[3]`},
	} {
		b, tr := newIssues(t, `{}`, withBlock, closed)
		err := b.UpdateDetail(c.ref, replaceWith("new text\n"))
		if !errors.Is(err, c.err) || (c.err == nil && err != nil) {
			t.Errorf("%s: %v, want %v", c.name, err, c.err)
		}
		wantCalls(t, tr, c.calls)
	}
}

func TestUmbrellaUpdateDetailDelegatesToOwner(t *testing.T) {
	u, fakes := msUmbrella(t, nil, nil)
	fakes["api"].Issues = []Issue{{Key: tracker.NumKey(1), Title: "T", State: "open", Body: "old"}}
	if err := u.UpdateDetail("api:1", replaceWith("new text")); err != nil {
		t.Fatal(err)
	}
	if got := fakes["api"].Issues[0].Body; !strings.Contains(got, "new text") {
		t.Errorf("api body = %q", got)
	}
	if err := u.UpdateDetail("api:9", replaceWith("x")); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown item: %v, want ErrNotFound", err)
	}
}

// UpdateDetail holds the lock AddComment takes, so a concurrent comment waits
// and both writes survive. A missing detail file is not found and leaves no lock
// file behind.
func TestFileUpdateDetailHoldsTheCommentLock(t *testing.T) {
	f := fileBackend(t, "## Bugs\n- **[B01] [P1] a.** x\n- **[B02] [P1] b.** y\n")
	if err := os.MkdirAll(f.rota("bugs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.rota("bugs", "B01.md"), []byte("# B01\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	err := f.UpdateDetail("B01", func(old string) (string, error) {
		go func() {
			_, err := f.AddComment("B01", "finding", "from the worker")
			done <- err
		}()
		select {
		case err := <-done:
			done <- err
			t.Error("the comment was written during the rewrite")
		case <-time.After(300 * time.Millisecond):
		}
		return old + "\nappended\n", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	text, _, _ := f.Detail("B01")
	for _, want := range []string{"appended", "from the worker"} {
		if !strings.Contains(text, want) {
			t.Errorf("detail lacks %q:\n%s", want, text)
		}
	}
	if err := f.UpdateDetail("B02", replaceWith("x")); !errors.Is(err, ErrNotFound) {
		t.Errorf("no detail file: %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(f.rota("bugs", "B02.md.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("lock file for a missing detail file: %v", err)
	}
}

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

func TestIssuesSetBodyRefusesClosed(t *testing.T) {
	for _, body := range []string{"replacement", "original"} {
		t.Run(body, func(t *testing.T) {
			b, tr := newIssues(t, `{}`, Issue{Key: tracker.NumKey(3), State: "closed", Body: "original"})
			changed, err := b.SetBody("3", body)
			var refusal *RefusedError
			if changed || !errors.Is(err, ErrClosed) || !errors.As(err, &refusal) {
				t.Errorf("SetBody = %v, %v; want false, closed refusal", changed, err)
			}
			if tr.Issues[0].Body != "original" {
				t.Errorf("closed body changed to %q", tr.Issues[0].Body)
			}
		})
	}
}

func TestIssuesBodyEditLookupErrors(t *testing.T) {
	for name, edit := range map[string]func(*Issues, string) (bool, error){
		"field":   func(b *Issues, ref string) (bool, error) { return b.SetField(ref, "related", "x") },
		"body":    func(b *Issues, ref string) (bool, error) { return b.SetBody(ref, "replacement") },
		"section": func(b *Issues, ref string) (bool, error) { return b.SetSection(ref, "Problem", "x") },
		"detail": func(b *Issues, ref string) (bool, error) {
			return false, b.UpdateDetail(ref, replaceWith("replacement"))
		},
	} {
		for _, condition := range []string{"unknown", "closed", "read failure"} {
			t.Run(name+"/"+condition, func(t *testing.T) {
				b, tr := newIssues(t, `{}`, Issue{Key: tracker.NumKey(3), State: "closed", Body: "original"})
				ref, wantErr := "3", error(ErrClosed)
				if condition == "unknown" {
					ref, wantErr = "99", ErrNotFound
				} else if condition == "read failure" {
					wantErr = errors.New("tracker read failed")
					tr.Fail = map[string]error{"get": wantErr}
				}
				changed, err := edit(b, ref)
				if changed || !errors.Is(err, wantErr) {
					t.Fatalf("edit = %v, %v; want false, %v", changed, err, wantErr)
				}
				if condition == "unknown" && err.Error() != "[99] is not an open item on the issue tracker (unknown)" {
					t.Errorf("unknown message = %q", err)
				}
				if tr.Issues[0].Body != "original" {
					t.Error("failed lookup changed the body")
				}
			})
		}
	}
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

func TestUpdateDetailNewlineParity(t *testing.T) {
	for _, backend := range []string{"file", "issues"} {
		for _, tc := range []struct{ text, want string }{
			{"x\n\n", "x"},
			{"\n\nx\n\n", "x"},
			{"\nx\n\n y \n\n", "x\n\n y "},
			{"\n\n", ""},
			{"", ""},
			{"x", "x"},
		} {
			t.Run(backend+"/"+tc.text, func(t *testing.T) {
				var b Backend
				ref := "B01"
				if backend == "file" {
					b, _ = proj(t, map[string]string{
						".rota/BACKLOG.md":  "## Bugs\n- **[B01] [P1] Open.** x\n",
						".rota/bugs/B01.md": "old",
					})
				} else {
					b, _ = newIssues(t, `{}`, Issue{Key: tracker.NumKey(1), State: "open", Body: "old"})
					ref = "1"
				}
				if err := b.(DetailWriter).UpdateDetail(ref, replaceWith(tc.text)); err != nil {
					t.Fatal(err)
				}
				got, _, err := b.Detail(ref)
				if err != nil || got != tc.want {
					t.Fatalf("Detail = %q, %v; want %q", got, err, tc.want)
				}
			})
		}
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

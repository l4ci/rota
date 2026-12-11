package backlog

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/frontmatter"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/tracker"
)

// File mode and issue mode accept and refuse the same milestone id lines.
func TestMilestonePutReadsTheIDAlikeInBothModes(t *testing.T) {
	for _, c := range []struct {
		name, text string
		ok         bool
	}{
		{"plain", "---\nid: M03\n---\n\nbody\n", true},
		{"trailing comment", "---\nid: M03  # renamed\n---\n\nbody\n", true},
		{"CRLF", "---\r\nid: M03\r\n---\r\n\r\nbody\r\n", true},
		{"first id wins", "---\nid: M03\nid: M04\n---\n\nbody\n", true},
		{"later id ignored", "---\nid: M04\nid: M03\n---\n\nbody\n", false},
		{"other id", "---\nid: M04\n---\n\nbody\n", false},
		{"quoted", "---\nid: \"M03\"\n---\n\nbody\n", false},
		{"no id", "---\ntitle: x\n---\n\nbody\n", false},
		{"no frontmatter", "id: M03\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".rota", "milestones")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "M03.md"), []byte("---\nid: M03\n---\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, fileErr := ms.Put(root, "M03", c.text)
			b := msIssues(&trackertest.MS{Fake: &trackertest.Fake{Issues: []tracker.Issue{
				{Key: tracker.NumKey(3), Title: "M03 — x", Labels: []string{"milestone-tracker"}, State: "open"},
			}}})
			_, issueErr := b.MilestonePut("M03", c.text)
			if (fileErr == nil) != c.ok {
				t.Errorf("file mode: %v, want accepted = %v", fileErr, c.ok)
			}
			if (issueErr == nil) != c.ok {
				t.Errorf("issue mode: %v, want accepted = %v", issueErr, c.ok)
			}
		})
	}
}

// The same caller-visible text contract applies to files and tracking issues.
func TestMilestoneStoreTextContract(t *testing.T) {
	for _, backend := range []string{"file", "tracker"} {
		t.Run(backend, func(t *testing.T) {
			st := newMilestoneContractStore(t, backend)
			id, err := st.Add("Title", "Summary.", nil, "delivery")
			if err != nil {
				t.Fatal(err)
			}
			const want = "---\nid: M01\nstatus: planned\n---\n\nBody.\n"
			input := strings.ReplaceAll(want+"\n\n", "\n", "\r\n")
			if changed, err := st.Put(id, input); err != nil || !changed {
				t.Fatalf("put = %v %v", changed, err)
			}
			if got, err := st.Show(id); err != nil || got != want {
				t.Fatalf("show = %q %v, want %q", got, err, want)
			}
			if changed, err := st.Put(id, strings.TrimRight(want, "\n")); err != nil || changed {
				t.Fatalf("equivalent put = %v %v", changed, err)
			}
			if changed, err := st.Update(id, func(old string) (string, error) {
				if old != want {
					t.Errorf("callback = %q, want %q", old, want)
				}
				return old, nil
			}); err != nil || changed {
				t.Fatalf("identity update = %v %v", changed, err)
			}
			if changed, err := st.Update(id, func(old string) (string, error) {
				return strings.ReplaceAll(old+"More.\n\n", "\n", "\r\n"), nil
			}); err != nil || !changed {
				t.Fatalf("changed update = %v %v", changed, err)
			}
			if got, err := st.Show(id); err != nil || got != want+"More.\n" {
				t.Fatalf("updated show = %q %v", got, err)
			}
		})
	}
}

func TestMilestoneStoreStatusContract(t *testing.T) {
	for _, backend := range []string{"file", "tracker"} {
		for _, status := range []string{"planned", "active", "shipped", "archived"} {
			for _, field := range []string{"status: bogus\n", "status: shipped\n", "", "status: active\nstatus: shipped\n", "\tstatus : shipped\n", "status: active\n\u00a0status\u00a0: shipped\n"} {
				t.Run(backend+"/"+status+"/"+field, func(t *testing.T) {
					st := newMilestoneContractStore(t, backend)
					id, err := st.Add("Title", "Summary.", nil, "delivery")
					if err != nil {
						t.Fatal(err)
					}
					if _, err := st.SetStatus(id, status); err != nil {
						t.Fatal(err)
					}
					text := "---\nid: M01\n" + field + "---\n\nBody.\n"
					if _, err := st.Put(id, text); err != nil {
						t.Fatal(err)
					}
					assertStatus := func() {
						t.Helper()
						list, err := st.List()
						if err != nil || len(list) != 1 || list[0].Status != status {
							t.Fatalf("list = %+v %v, want status %q", list, err, status)
						}
						body, err := st.Show(id)
						fm, _, _ := frontmatter.Parse(body)
						if err != nil || frontmatter.Str(fm, "status") != status {
							t.Fatalf("show status = %q %v, want %q", body, err, status)
						}
					}
					assertStatus()
					if _, err := st.Update(id, func(string) (string, error) { return text + "Updated.\n", nil }); err != nil {
						t.Fatal(err)
					}
					assertStatus()
				})
			}
		}
	}
}

func newMilestoneContractStore(t *testing.T, backend string) ms.Store {
	t.Helper()
	if backend == "file" {
		return ms.FileStore{Root: t.TempDir()}
	}
	return msIssues(&trackertest.MS{Fake: &trackertest.Fake{}}).MilestoneStore()
}

func TestMilestoneStoreValidationContract(t *testing.T) {
	for _, backend := range []string{"file", "tracker"} {
		t.Run(backend, func(t *testing.T) {
			st := newMilestoneContractStore(t, backend)
			id, err := st.Add("Title", "Summary.", nil, "delivery")
			if err != nil {
				t.Fatal(err)
			}
			before, err := st.Show(id)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct {
				id, text string
				exit     int
			}{
				{"M1", "no id", 2},
				{"M99", "no id", 3},
				{id, "no id", 4},
				{id, "---\nid: M02\n---\n", 4},
			} {
				if changed, err := st.Put(c.id, c.text); changed || milestoneContractExit(err) != c.exit {
					t.Errorf("put %s = %v %v, want exit %d", c.id, changed, err, c.exit)
				}
				called := false
				changed, err := st.Update(c.id, func(string) (string, error) { called = true; return c.text, nil })
				if changed || milestoneContractExit(err) != c.exit || called != (c.id == id) {
					t.Errorf("update %s = %v %v, called %v, want exit %d", c.id, changed, err, called, c.exit)
				}
			}
			boom := errors.New("callback failed")
			if changed, err := st.Update(id, func(string) (string, error) { return "", boom }); changed || !errors.Is(err, boom) {
				t.Errorf("callback error = %v %v", changed, err)
			}
			if got, err := st.Show(id); err != nil || got != before {
				t.Errorf("refused write changed text = %q %v", got, err)
			}
			if text, err := st.Show("M1"); text != "" || milestoneContractExit(err) != 2 {
				t.Errorf("show invalid = %q %v", text, err)
			}
			if text, err := st.Show("M99"); text != "" || milestoneContractExit(err) != 3 {
				t.Errorf("show missing = %q %v", text, err)
			}
			if changed, err := st.SetStatus(id, "bogus"); changed || milestoneContractExit(err) != 2 {
				t.Errorf("status invalid = %v %v", changed, err)
			}
		})
	}
}

func milestoneContractExit(err error) int {
	var coded *exitcode.Error
	switch {
	case errors.As(err, &coded):
		return coded.Exit
	case errors.Is(err, ErrInvalid):
		return 2
	case errors.Is(err, ErrNotFound):
		return 3
	case errors.Is(err, ErrMilestoneText):
		return 4
	}
	return 0
}

// Reads and identity updates also normalise pre-existing documents, without
// requiring a put first or rewriting storage for an identity callback.
func TestMilestoneStoreLegacyTextContract(t *testing.T) {
	const want = "---\nid: M01\nstatus: planned\n---\n\nBody.\n"
	for _, backend := range []string{"file", "tracker"} {
		for _, text := range []string{strings.TrimRight(want, "\n"), want + "\n\n", strings.ReplaceAll(want+"\n", "\n", "\r\n")} {
			t.Run(backend, func(t *testing.T) {
				var st ms.Store
				if backend == "file" {
					root := t.TempDir()
					dir := filepath.Join(root, ".rota", "milestones")
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, "M01.md"), []byte(text), 0o644); err != nil {
						t.Fatal(err)
					}
					st = ms.FileStore{Root: root}
				} else {
					st = msIssues(&trackertest.MS{Fake: &trackertest.Fake{Issues: []tracker.Issue{
						{Key: tracker.NumKey(1), Title: "M01 — Title", Labels: []string{"milestone-tracker", "status:planned"}, State: "open", Body: text},
					}}}).MilestoneStore()
				}
				if got, err := st.Show("M01"); err != nil || got != want {
					t.Fatalf("legacy show = %q %v", got, err)
				}
				if changed, err := st.Update("M01", func(old string) (string, error) {
					if old != want {
						t.Errorf("legacy callback = %q, want %q", old, want)
					}
					return old, nil
				}); err != nil || changed {
					t.Fatalf("legacy identity update = %v %v", changed, err)
				}
			})
		}
	}
}

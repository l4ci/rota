package backlog

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// createBackend is one backend behind the shared Create rules: create runs a
// capture, body returns the stored body of the item it made ("" when none).
type createBackend struct {
	name   string
	create func(CreateInput) (CreateResult, error)
	body   func(CreateResult) string
}

func createBackends(t *testing.T) []createBackend {
	t.Helper()
	f, _ := proj(t, rotaFiles(nil))
	is, tr := newIssues(t, `{}`)
	u, fakes, _ := twoRepos(t)
	u.Scope = "web"
	last := func(tr *fakeTracker) string { return tr.Issues[len(tr.Issues)-1].Body }
	return []createBackend{
		{"file", f.Create, func(r CreateResult) string {
			if r.Detail == "" {
				return ""
			}
			b, err := os.ReadFile(f.Root + "/" + r.Detail)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}},
		{"issues", is.Create, func(CreateResult) string { return last(tr) }},
		{"umbrella", u.Create, func(CreateResult) string { return last(fakes["web"]) }},
	}
}

func TestCreateRulesAreShared(t *testing.T) {
	bad := map[string]CreateInput{
		"placeholder title": {Kind: "tasks", Title: "tbd"},
		"empty title":       {Kind: "tasks", Title: " "},
		"bad tag":           {Kind: "tasks", Title: "Fix the thing", Tag: "P1"},
		"bad kind":          {Kind: "nope", Title: "Fix the thing"},
	}
	for name, in := range bad {
		for _, be := range createBackends(t) {
			t.Run(name+"/"+be.name, func(t *testing.T) {
				if _, err := be.create(in); !errors.Is(err, ErrInvalid) {
					t.Fatalf("err = %v, want ErrInvalid", err)
				}
			})
		}
	}

	t.Run("blank body is skipped", func(t *testing.T) {
		for _, be := range createBackends(t) {
			res, err := be.create(CreateInput{Kind: "tasks", Title: "Fix the thing", Body: []byte("\n\n"), HasBody: true})
			if err != nil {
				t.Fatalf("%s: %v", be.name, err)
			}
			if res.Detail != "" {
				t.Errorf("%s: blank body written: %+v", be.name, res)
			}
			if be.name != "file" && strings.Contains(be.body(res), "\n\n\n") {
				t.Errorf("%s: body %q carries the blank body", be.name, be.body(res))
			}
		}
	})

	t.Run("acceptance numbering", func(t *testing.T) {
		const raw = "## Acceptance\n- [ ] x\n"
		for _, be := range createBackends(t) {
			res, err := be.create(CreateInput{Kind: "tasks", Title: "Fix the thing", Body: []byte(raw), HasBody: true})
			if err != nil {
				t.Fatalf("%s: %v", be.name, err)
			}
			got := be.body(res)
			if be.name == "file" {
				// File bodies stay verbatim: nothing on the file backend reads AC-n labels.
				if got != raw {
					t.Errorf("file body = %q, want verbatim", got)
				}
				continue
			}
			if !strings.Contains(got, "- [ ] AC-1: x") {
				t.Errorf("%s: body %q lacks AC-1", be.name, got)
			}
		}
	})
}

func TestUmbrellaInputErrorsPrecedeTarget(t *testing.T) {
	u, fakes, built := twoRepos(t) // no Scope, no CwdRepo: no target resolves
	for name, in := range map[string]CreateInput{
		"empty title":   {Kind: "tasks", Title: ""},
		"bad tag":       {Kind: "tasks", Title: "Fix the thing", Tag: "P1"},
		"several repos": {Kind: "tasks", Title: "Fix the thing", Fields: []Field{{"Repos", "web,api"}}},
	} {
		if _, err := u.Create(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if len(built) != 0 || len(fakes["web"].Calls)+len(fakes["api"].Calls) != 0 {
		t.Errorf("a tracker was touched: %v", built)
	}
}

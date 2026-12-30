package backlog

import (
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/tracker"
)

type appendSpy struct {
	FileOps
	sec, line string
}

func (a *appendSpy) Append(sec, line string) error { a.sec, a.line = sec, line; return nil }

func TestParseDependsRefs(t *testing.T) {
	file := tracker.Settings{Source: config.SourceFile}
	github := tracker.Settings{Source: config.SourceGitHub}
	jira := tracker.Settings{Source: config.SourceJira, JiraProject: "PROJ"}
	refs, err := ParseDependsRefs("#12, B07 F03", file)
	if err != nil || strings.Join(refs, "|") != "#12|B07|F03" {
		t.Fatalf("refs = %v, %v", refs, err)
	}
	for _, bad := range []string{"", " ", "nope", "#x", "PROJ-12", "7", "api:3"} {
		if _, err := ParseDependsRefs(bad, file); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: err = %v, want ErrInvalid", bad, err)
		}
	}
	refs, err = ParseDependsRefs("42, #12 7", github)
	if err != nil || strings.Join(refs, "|") != "#42|#12|#7" {
		t.Fatalf("numbered refs = %v, %v", refs, err)
	}
	refs, err = ParseDependsRefs("api:3 web#4,api:F5", github)
	if err != nil || strings.Join(refs, "|") != "api:3|web:4|api:5" {
		t.Fatalf("umbrella refs = %v, %v", refs, err)
	}
	for _, bad := range []string{"nope", "#x", "42x", "PROJ-12", "api:x", "api:PROJ-3"} {
		if _, err := ParseDependsRefs(bad, github); !errors.Is(err, ErrInvalid) {
			t.Errorf("numbered %q: err = %v, want ErrInvalid", bad, err)
		}
	}
	refs, err = ParseDependsRefs("PROJ-12, proj-7 #3 B07", jira)
	if err != nil || strings.Join(refs, "|") != "PROJ-12|PROJ-7|#3|B07" {
		t.Fatalf("keyed refs = %v, %v", refs, err)
	}
	for _, bad := range []string{"OTHER-3", "UTF-8", "PROJ", "PROJ-x", "7"} {
		if _, err := ParseDependsRefs(bad, jira); !errors.Is(err, ErrInvalid) {
			t.Errorf("keyed %q: err = %v, want ErrInvalid", bad, err)
		}
	}
}

func TestBuildCreateInput(t *testing.T) {
	in, err := BuildCreateInput(CaptureRequest{Kind: "bugs", Title: "T", Fields: map[string]string{"milestone": "M1"},
		Given: map[string]bool{"milestone": true}, DependsOn: "#3", DependsGiven: true})
	if err != nil || strings.Join(in.DependsOn, "|") != "#3" || len(in.Fields) != 1 {
		t.Fatalf("in = %+v, %v", in, err)
	}
	cases := map[string]CaptureRequest{
		"title":      {Kind: "bugs"},
		"empty flag": {Kind: "bugs", Title: "T", Fields: map[string]string{"related": " "}, Given: map[string]bool{"related": true}},
		"conflict": {Kind: "bugs", Title: "T", Body: []byte("## Depends on\n- #1\n"), HasBody: true,
			DependsOn: "#3", DependsGiven: true},
	}
	for name, r := range cases {
		if _, err := BuildCreateInput(r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

func TestAppendRaw(t *testing.T) {
	spy := &appendSpy{}
	res, err := AppendRaw(spy, "bugs", []byte("- **[B07] [P1] x.** y\r\n"))
	if err != nil || res.ID != "B07" || res.Type != "B" || spy.sec != "## Bugs" || strings.Contains(spy.line, "\r") {
		t.Fatalf("res = %+v err = %v spy = %+v", res, err, spy)
	}
	if _, err := AppendRaw(spy, "bugs", []byte("- no id")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

func TestBuildCreateInputRefusesWeakTitles(t *testing.T) {
	for _, title := range []string{"x", "TBD", "todo", "Title", "untitled"} {
		if _, err := BuildCreateInput(CaptureRequest{Kind: "tasks", Title: title}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: err = %v, want ErrInvalid", title, err)
		}
	}
	if _, err := BuildCreateInput(CaptureRequest{Kind: "tasks", Title: "Short"}); err != nil {
		t.Errorf("one real word is fine outside a batch: %v", err)
	}
	for _, title := range []string{"two words", "  fix   it  ", "tbd"} {
		if err := CheckTitleWords(title); !errors.Is(err, ErrInvalid) {
			t.Errorf("batch %q: err = %v, want ErrInvalid", title, err)
		}
	}
	if err := CheckTitleWords("Fix the thing"); err != nil {
		t.Errorf("three words: %v", err)
	}
}

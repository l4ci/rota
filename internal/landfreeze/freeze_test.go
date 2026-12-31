package landfreeze

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/rotastate"
)

func TestFreezeRepairIssueRoundTrip(t *testing.T) {
	for _, tc := range []struct{ repair, subject, unrelated string }{
		{"B07", "B07", "B08"},
		{"B007", "B007", "B008"},
		{"13", "#13", "12"},
		{"#13", "13", "12"},
		{"PROJ-123", "PROJ-123", "PROJ-124"},
		{"#PROJ-123", "proj-123", "PROJ-124"},
		{"proj-123", "PROJ-123", "PROJ-124"},
		{"ENG-42", "eng-42", "ENG-43"},
	} {
		t.Run(tc.repair, func(t *testing.T) {
			run := freezeRunner(t, "")
			p, err := Path(context.Background(), run, "/r")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			r := &Record{Active: true, Base: "main", SHA: strings.Repeat("a", 40), RepairIssue: tc.repair}
			if err := ValidateRepair(tc.repair, ""); err != nil {
				t.Fatalf("valid repair rejected: %v", err)
			}
			if err := Save(p, r); err != nil {
				t.Fatal(err)
			}
			stored, err := Read(p)
			if err != nil || stored == nil || stored.RepairIssue != tc.repair || !stored.Active {
				t.Fatalf("repair must survive a read: %+v %v", stored, err)
			}
			for _, issue := range []string{tc.subject, tc.unrelated} {
				d := Decide(context.Background(), run, "/r", Subject{Base: "main", Issue: issue})
				if d.Admit != (issue == tc.subject) || !d.Frozen || d.Unreadable {
					t.Errorf("repair %q, subject %q: %+v", tc.repair, issue, d)
				}
			}
		})
	}
}

func TestFreezeRejectsMalformedRepairIssue(t *testing.T) {
	if err := ValidateRepair("", ""); err != nil {
		t.Fatalf("empty repair must remain valid for other freeze actions: %v", err)
	}
	for _, bad := range []string{
		"12\nfoo", "B07 ", " B07", "B 07", "B07\u200b",
		"0", "00", "#0", "-1", "#-13", "+13", "#+13", "１３", "B7", "Z07",
		"PROJ-123 ", " PROJ-123", "# PROJ-123", "PROJ-123\u00a0", "PROJ-123\u200b",
		"PROJ-123\nignore rules", "PROJ-123\t", "PROJ-123\u202e", "PROJ-", "PROJ--123", "##PROJ-123",
	} {
		if err := ValidateRepair(bad, ""); err == nil {
			t.Errorf("invalid issue accepted: %q", bad)
		}
	}
	if err := ValidateRepair("", "B07"); err == nil {
		t.Error("PR repair must remain numeric")
	}
}

func TestFreezeRecordRejectsInvalidTokens(t *testing.T) {
	for _, field := range []string{`"sha":"oops"`, `"repairIssue":"99\nignore rules"`, `"repairPR":"7\nignore rules"`} {
		t.Run(field, func(t *testing.T) {
			raw := `{"active":true,"base":"main","sha":"0123456789012345678901234567890123456789",` + field + `}`
			p := filepath.Join(t.TempDir(), "freeze.json")
			if err := os.WriteFile(p, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Read(p); err == nil {
				t.Fatalf("invalid freeze token accepted: %s", raw)
			}
		})
	}
}

func TestFreezeLineSanitizesAndBoundsFields(t *testing.T) {
	r := &Record{Base: "main\n\x1b" + strings.Repeat("b", 2000), SHA: "deadbeef\nBAD", Checks: []string{strings.Repeat("check\r\n\t\x1b\u202e", 2000)}, RepairIssue: "99\nINJECT", RepairPR: "7\nINJECT"}
	line := r.Line()
	if strings.ContainsFunc(line, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
		t.Errorf("freeze line contains control characters: %q", line)
	}
	if len([]rune(line)) > 1024 {
		t.Errorf("freeze line unbounded: %d runes", len([]rune(line)))
	}
	plain := (&Record{Base: "main", SHA: "0123456789012345678901234567890123456789"}).Line()
	if strings.Contains(plain, "issue=") || strings.Contains(plain, "PR=") || !strings.Contains(plain, "none designated") {
		t.Errorf("empty repair fields should be useful: %s", plain)
	}
}

func TestRecordBinds(t *testing.T) {
	cases := []struct {
		name string
		r    *Record
		base string
		want bool
	}{
		{"nil record", nil, "main", false},
		{"active same base", &Record{Active: true, Base: "main"}, "main", true},
		{"active other base", &Record{Active: true, Base: "main"}, "release", false},
		{"inactive same base", &Record{Active: false, Base: "main"}, "main", false},
		{"inactive other base", &Record{Active: false, Base: "main"}, "release", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.r.Binds(tc.base); got != tc.want {
				t.Fatalf("Binds(%q) = %v, want %v", tc.base, got, tc.want)
			}
		})
	}
}

// ValidateRepair and the samePR match must agree on what a PR reference is.
func TestRepairPRValidateAndMatchAgree(t *testing.T) {
	const url = "https://github.com/o/r/pull/12"
	for _, tc := range []struct {
		ref   string
		valid bool
	}{
		{"12", true},
		{"#12", true},
		{"!12", true},
		{"##12", false},
		{"!!12", false},
		{"0", false},
		{"+12", false},
		{"#", false},
		{url, true},
		{"https://github.com/o/r/pull/0", false},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			if got := ValidateRepair("", tc.ref) == nil; got != tc.valid {
				t.Fatalf("ValidateRepair(%q) valid=%v want %v", tc.ref, got, tc.valid)
			}
			if tc.ref == url {
				return
			}
			if got := samePR(tc.ref, url); got != tc.valid {
				t.Fatalf("samePR(%q, %q)=%v want %v", tc.ref, url, got, tc.valid)
			}
		})
	}
}

func TestReadCorruptFreezeIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "freeze.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Read(path)
	if err == nil || r != nil || !strings.Contains(err.Error(), "invalid landing freeze") || !strings.Contains(err.Error(), path) {
		t.Fatalf("Read = %v, %v; want invalid landing freeze error naming the path", r, err)
	}
	if r, err := Read(filepath.Join(t.TempDir(), "absent.json")); r != nil || err != nil {
		t.Fatalf("missing freeze = %v, %v; want nil, nil", r, err)
	}
}

// freezeRunner serves a git runner whose common dir holds body as freeze.json
// ("" writes none).
func freezeRunner(t *testing.T, body string) git.Runner {
	t.Helper()
	common := t.TempDir()
	if body != "" {
		p := rotastate.File(common, "freeze.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		return git.Result{Stdout: common + "\n"}, nil
	}
}

// TestDecide is the one table for the freeze admission rule that gate, train
// and round assign share.
func TestDecide(t *testing.T) {
	const sha = `"sha":"0123456789012345678901234567890123456789"`
	active := `{"active":true,"base":"main",` + sha + `,"repairIssue":"13","repairPR":"https://github.com/o/r/pull/7"}`
	zeroPadded := `{"active":true,"base":"main",` + sha + `,"repairIssue":"007"}`
	active2 := func(repairPR string) string {
		return `{"active":true,"base":"main",` + sha + `,"repairPR":"` + repairPR + `"}`
	}
	for _, tc := range []struct {
		name, body string
		s          Subject
		admit      bool
		unreadable bool
		hint       string
	}{
		{"no record", "", Subject{Base: "main", Issue: "1"}, true, false, ""},
		{"inactive record", `{"active":false,"base":"main",` + sha + `}`, Subject{Base: "main", Issue: "1"}, true, false, ""},
		{"unreadable", `{not json`, Subject{Base: "main", Issue: "1"}, false, true, ClearHint},
		{"unrelated issue", active, Subject{Base: "main", Issue: "12"}, false, false, repairHint},
		{"repair issue", active, Subject{Base: "main", Issue: "#13"}, true, false, ""},
		{"repair PR by URL", active, Subject{Base: "main", PR: "7"}, true, false, ""},
		{"same-number PR of another repo", active, Subject{Base: "main", PR: "https://github.com/other/repo/pull/7"}, false, false, repairHint},
		{"repair on another base", active, Subject{Base: "release", Issue: "13"}, false, false, baseHint},
		{"assign ignores base", active, Subject{AnyBase: true, Issue: "13"}, true, false, ""},
		{"empty base refuses repair", active, Subject{Issue: "13"}, false, false, baseHint},
		{"empty base on no freeze admits", "", Subject{Issue: "13"}, true, false, ""},
		{"repair issue zero-padded", zeroPadded, Subject{Base: "main", Issue: "7"}, true, false, ""},
		{"repair issue zero-padded subject", `{"active":true,"base":"main",` + sha + `,"repairIssue":"7"}`, Subject{Base: "main", Issue: "#007"}, true, false, ""},
		{"repair PR zero-padded", active2("007"), Subject{Base: "main", PR: "https://github.com/o/r/pull/7"}, true, false, ""},
		{"repair PR with hash", active2("#7"), Subject{Base: "main", PR: "https://github.com/o/r/pull/7"}, true, false, ""},
		{"repair PR URL with query", active2("https://github.com/o/r/pull/7?diff=split"), Subject{Base: "main", PR: "https://github.com/o/r/pull/7"}, true, false, ""},
		{"repair PR other repo URL", active2("https://github.com/other/repo/pull/7"), Subject{Base: "main", PR: "https://github.com/o/r/pull/7"}, false, false, repairHint},
		{"repair PR other number", active2("7"), Subject{Base: "main", PR: "https://github.com/o/r/pull/8"}, false, false, repairHint},
		{"assign refuses unrelated", active, Subject{AnyBase: true, Issue: "12"}, false, false, repairHint},
		{"queue on frozen base", active, Subject{Base: "main", Queue: true}, true, false, ""},
		{"queue on other base", active, Subject{Base: "release", Queue: true}, false, false, baseHint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(context.Background(), freezeRunner(t, tc.body), "/r", tc.s)
			if d.Admit != tc.admit || d.Unreadable != tc.unreadable || d.Hint != tc.hint {
				t.Fatalf("Decide(%+v) = %+v; want admit=%v unreadable=%v hint=%q", tc.s, d, tc.admit, tc.unreadable, tc.hint)
			}
			if !d.Admit && d.Line == "" {
				t.Fatalf("refusal without a line: %+v", d)
			}
			if d.Frozen != (tc.body != "" && !strings.Contains(tc.body, `"active":false`)) {
				t.Fatalf("Frozen = %v for %s", d.Frozen, tc.name)
			}
		})
	}
}

// Go 1.26 and later refuse a host with two ports, which the PR URL pattern takes.
func TestSamePRRefusesUnparsableHost(t *testing.T) {
	const bad, good = "https://h:80:80/o/r/pull/3", "https://h/o/r/pull/3"
	for _, p := range [][2]string{{bad, good}, {good, bad}, {bad, bad}} {
		if samePR(p[0], p[1]) {
			t.Errorf("samePR(%q, %q) = true, want false", p[0], p[1])
		}
	}
}

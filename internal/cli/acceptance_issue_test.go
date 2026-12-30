package cli

import (
	"bytes"
	"context"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/jsonx"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog/trackertest"
)

func lastBody(fake *trackertest.Fake) string { return fake.Issues[len(fake.Issues)-1].Body }

func TestIssueCreateNumbersAcceptance(t *testing.T) {
	root := trackerProject(t, issuesConfig)
	fake := issueFixture()
	deps := withTracker(t, fake)
	body := "Why.\n\n## Acceptance\n\n- [ ] first\n- [ ] AC-4: kept\n- [ ] second\n"
	code, _, stderr := issueRunWith(t, deps, root, "item", "create", "--kind", "features", "--title", "T",
		"--tag", "Minor", "--body-file", bodyFile(t, body))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	got := lastBody(fake)
	for _, want := range []string{"- [ ] AC-5: first", "- [ ] AC-4: kept", "- [ ] AC-6: second"} {
		if !strings.Contains(got, want) {
			t.Errorf("body lacks %q:\n%s", want, got)
		}
	}
}

const acceptBody = "Export.\n\n## Acceptance\n\n- [ ] first\n- [ ] second\n"

func acceptFixture() *trackertest.Fake {
	fake := issueFixture()
	fake.Issues[0].Body = acceptBody
	return fake
}

func addProof(t *testing.T, deps *Deps, root, result, sha, check string) {
	t.Helper()
	if code, _, stderr := issueRunWith(t, deps, root, "proof", "add", "7", "--check", check,
		"--result", result, "--evidence", "e", "--sha", sha); code != 0 {
		t.Fatalf("proof add: %d %s", code, stderr)
	}
}

func TestPlanPass(t *testing.T) {
	root := trackerProject(t, issuesConfig)
	fake := acceptFixture()
	deps := withTracker(t, fake)
	pass := func(args ...string) (int, map[string]any) {
		t.Helper()
		code, env, _ := issueRunWith(t, deps, root, append([]string{"plan", "pass"}, args...)...)
		return code, env
	}

	// Refusals and usage errors leave the body alone.
	for _, c := range []struct {
		want int
		args []string
	}{
		{4, []string{"M02-F7", "AC-1", "--proof", "abc1234:go test: ./x"}}, // no proof rows
		{2, []string{"M02-F7", "AC-9", "--proof", "abc1234:go test: ./x"}}, // unknown criterion
		{2, []string{"M02-F7", "1", "--proof", "abc1234:go test: ./x"}},    // not an AC id
		{2, []string{"M02-F7", "AC-1", "--proof", "abc1234"}},              // no check
		{2, []string{"M02-F7", "AC-1", "--proof", ":check"}},               // no sha
		{2, []string{"M02-F7", "AC-1"}},                                    // no --proof
		{2, []string{"M02-S01", "AC-1", "--proof", "abc1234:c"}},           // slice key
		{2, []string{"nonsense", "AC-1", "--proof", "abc1234:c"}},          // bad key
		{3, []string{"M02-F99", "AC-1", "--proof", "abc1234:c"}},           // unknown item
	} {
		if code, _ := pass(c.args...); code != c.want {
			t.Errorf("%v: exit %d, want %d", c.args, code, c.want)
		}
	}
	if fake.Issues[0].Body != acceptBody {
		t.Fatalf("a refused pass edited the body:\n%s", fake.Issues[0].Body)
	}

	addProof(t, deps, root, "PASS", "abc1234", "go test: ./x")
	code, env := pass("M02-F7", "AC-2", "--proof", "abc1234:go test: ./x")
	d := ddata(t, env)
	if code != 0 || d["ac"] != "AC-2" || d["item"] != "7" || d["key"] != "M02-F7" || d["changed"] != true || d["proof"] != "abc1234:go test: ./x" {
		t.Fatalf("pass: %d %v", code, d)
	}
	if b := fake.Issues[0].Body; !strings.Contains(b, "- [ ] AC-1: first") || !strings.Contains(b, "- [ ] AC-2: second") {
		t.Errorf("legacy body not numbered:\n%s", b)
	}
	if strings.Contains(fake.Issues[0].Body, "[x]") {
		t.Error("pass must not tick the body")
	}
	_, env, _ = issueRunWith(t, deps, root, "item", "note", "show", "7", "--kind", "acceptance")
	if body, _ := ddata(t, env)["body"].(string); !strings.Contains(body, "- AC-2 [v1] · ") || !strings.Contains(body, " · abc1234 · go test: ./x · sha256:") || strings.Contains(body, "second") {
		t.Errorf("note: %q", body)
	}

	// Re-passing, by a longer sha and an item-only key, changes nothing.
	code, env = pass("#7", "AC-2", "--proof", "abc1234def:go test: ./x")
	if d := ddata(t, env); code != 0 || d["changed"] != false {
		t.Errorf("repeat: %d %v", code, d)
	}

	// The latest row wins: a FAIL after the PASS refuses a new pass.
	addProof(t, deps, root, "FAIL", "abc1234", "go test: ./x")
	if code, _ := pass("M02-F7", "AC-1", "--proof", "abc1234:go test: ./x"); code != 4 {
		t.Errorf("latest FAIL: exit %d, want 4", code)
	}

	// Only the verb writes the note.
	for _, verb := range []string{"add", "rm"} {
		args := []string{"item", "note", verb, "7", "--kind", "acceptance"}
		if verb == "add" {
			args = append(args, "--body-file", bodyFile(t, "- AC-1 · d · s · c · t\n"))
		}
		if code, _, _ := issueRunWith(t, deps, root, args...); code != 2 {
			t.Errorf("item note %s acceptance: exit %d, want 2", verb, code)
		}
	}
}

// The shell strips the quotes of a check pasted into '<sha>:<check>'.
func TestPlanPassCheckPastedInQuotes(t *testing.T) {
	root := trackerProject(t, issuesConfig)
	deps := withTracker(t, acceptFixture())
	addProof(t, deps, root, "PASS", "abc1234", "'rota' 'test' 'run' 'fast'")
	if code, _, stderr := issueRunWith(t, deps, root, "plan", "pass", "#7", "AC-1", "--proof", "abc1234:rota test run fast"); code != 0 {
		t.Fatalf("pasted check refused: %d %s", code, stderr)
	}
}

func TestPlanPassFileBackendRefused(t *testing.T) {
	root := trackerProject(t, "")
	code, env, _ := issueRunWith(t, testDeps(), root, "plan", "pass", "M02-B01", "AC-1", "--proof", "abc1234:c")
	if d := ddata(t, env); code != 4 || d["blockedBy"] != "backend" || d["changed"] != false {
		t.Fatalf("exit %d data %v", code, d)
	}
}

func TestItemShowAcceptance(t *testing.T) {
	root := trackerProject(t, issuesConfig)
	fake := acceptFixture()
	deps := withTracker(t, fake)
	crit := func() []any {
		t.Helper()
		code, env, stderr := issueRunWith(t, deps, root, "item", "show", "7")
		if code != 0 {
			t.Fatalf("show: %d %s", code, stderr)
		}
		list, _ := ddata(t, env)["acceptance"].([]any)
		return list
	}
	field := func(v any, k string) any { o := v.(*jsonx.Object); x, _ := o.Get(k); return x }

	// A legacy body shows the ids a first pass would give.
	list := crit()
	if len(list) != 2 || field(list[0], "id") != "AC-1" || field(list[1], "text") != "second" ||
		field(list[0], "met") != false || field(list[0], "proof") != nil || field(list[0], "flag") != nil {
		t.Fatalf("legacy: %v", list)
	}
	if code, env, _ := issueRunWith(t, deps, root, "item", "show", "9"); code != 0 {
		t.Fatalf("show 9: %d", code)
	} else if l, ok := ddata(t, env)["acceptance"].([]any); !ok || len(l) != 0 {
		t.Fatalf("no criteria: acceptance = %v", ddata(t, env)["acceptance"])
	}

	addProof(t, deps, root, "PASS", "abc1234", "go test")
	if code, _, stderr := issueRunWith(t, deps, root, "plan", "pass", "F7", "AC-2", "--proof", "abc1234:go test"); code != 0 {
		t.Fatalf("pass: %d %s", code, stderr)
	}
	list = crit()
	if field(list[1], "met") != true || field(list[1], "proof") != "abc1234:go test" || field(list[1], "flag") != nil {
		t.Fatalf("met: %v", list)
	}

	// Editing a met criterion's text is flagged on the next read.
	fake.Issues[0].Body = strings.Replace(fake.Issues[0].Body, "AC-2: second", "AC-2: second, reworded", 1)
	list = crit()
	if field(list[1], "met") != false || field(list[1], "flag") != "changed" {
		t.Fatalf("changed: %v", list)
	}
	// A FAIL recorded later makes the mark unproven; text mode names the flag.
	fake.Issues[0].Body = acceptBody2(fake.Issues[0].Body)
	addProof(t, deps, root, "FAIL", "abc1234", "go test")
	if list = crit(); field(list[1], "flag") != "unproven" {
		t.Fatalf("unproven: %v", list)
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	var out, errb bytes.Buffer
	if code := mainWith(deps, []string{"-C", root, "item", "show", "7"}, strings.NewReader(""), &out, &errb); code != 0 {
		t.Fatalf("text show: %d", code)
	}
	for _, want := range []string{"acceptance: 0/2 met", "AC-2", "unproven"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, out.String())
		}
	}
}

// acceptBody2 puts the second criterion's text back to what the mark saw.
func acceptBody2(body string) string {
	return strings.Replace(body, "AC-2: second, reworded", "AC-2: second", 1)
}

// writerFake is a tracker that reports who has write access (GitHub's CanPush).
type writerFake struct {
	*trackertest.Fake
	writers map[string]bool
}

func (w writerFake) CanPush(_ context.Context, login string) (bool, error) {
	return w.writers[login], nil
}

// A marker comment by someone without write access, or on a tracker that
// cannot report access, never marks a criterion.
func TestPlanPassDecisionNeedsAWriter(t *testing.T) {
	for name, mk := range map[string]func(*trackertest.Fake) backlog.Tracker{
		"non-writer":    func(f *trackertest.Fake) backlog.Tracker { return writerFake{f, map[string]bool{}} },
		"cannot report": func(f *trackertest.Fake) backlog.Tracker { return f },
	} {
		t.Run(name, func(t *testing.T) {
			root := trackerProject(t, issuesConfig)
			fake := acceptFixture()
			deps := withTracker(t, mk(fake))
			code, env, _ := issueRunWith(t, deps, root, "item", "comment", "add", "7", "--kind", "decision", "--body-file", bodyFile(t, "approved\n"))
			cid, _ := ddata(t, env)["commentId"].(string)
			if code != 0 || cid == "" {
				t.Fatalf("comment add: %d %v", code, env)
			}
			code, env, _ = issueRunWith(t, deps, root, "plan", "pass", "#7", "AC-1", "--decision", cid)
			if d := ddata(t, env); code != 4 || d["changed"] != false || d["blockedBy"] != "unmet acceptance" {
				t.Fatalf("exit %d data %v, want a refusal", code, d)
			}
			msg, _ := envObj(env, "error")["message"].(string)
			if got := strings.Contains(msg, "cannot report who has write access"); got != (name == "cannot report") {
				t.Errorf("%s: message %q, trust-source wording = %v", name, msg, got)
			}
		})
	}
}

func TestPlanPassDecision(t *testing.T) {
	root := trackerProject(t, issuesConfig)
	fake := acceptFixture()
	deps := withTracker(t, writerFake{fake, map[string]bool{"fake-user": true}})
	add := func(kind string) string {
		t.Helper()
		code, env, stderr := issueRunWith(t, deps, root, "item", "comment", "add", "7", "--kind", kind, "--body-file", bodyFile(t, "approved\n"))
		if code != 0 {
			t.Fatalf("comment add %s: %d %s", kind, code, stderr)
		}
		cid, _ := ddata(t, env)["commentId"].(string)
		if cid == "" {
			t.Fatalf("no commentId: %v", env)
		}
		return cid
	}
	pass := func(args ...string) (int, map[string]any) {
		t.Helper()
		code, env, _ := issueRunWith(t, deps, root, append([]string{"plan", "pass"}, args...)...)
		return code, env
	}
	feedback, decision := add("feedback"), add("decision")

	// A comment without the decision marker, an unknown id and a --proof beside
	// --decision all refuse, and the body stays as it was.
	if code, _ := pass("#7", "AC-1", "--decision", feedback); code != 4 {
		t.Errorf("non-decision comment: exit %d, want 4", code)
	}
	if code, _ := pass("#7", "AC-1", "--decision", "99999"); code != 4 {
		t.Errorf("unknown comment: exit %d, want 4", code)
	}
	if code, _ := pass("#7", "AC-1", "--decision", decision, "--proof", "abc1234:c"); code != 2 {
		t.Errorf("both flags: exit %d, want 2", code)
	}

	code, env := pass("#7", "AC-1", "--decision", decision)
	if d := ddata(t, env); code != 0 || d["ac"] != "AC-1" || d["changed"] != true {
		t.Fatalf("decision pass: %d %v", code, d)
	}
	_, env, _ = issueRunWith(t, deps, root, "item", "note", "show", "7", "--kind", "acceptance")
	if body, _ := ddata(t, env)["body"].(string); !strings.Contains(body, "- AC-1 [v1] · ") || !strings.Contains(body, " · decision · "+decision+" · sha256:") || strings.Contains(body, "first") {
		t.Errorf("note lacks the decision as evidence: %q", body)
	}
	// The criterion now reads as met in item show.
	_, env, _ = issueRunWith(t, deps, root, "item", "show", "7")
	acc, _ := ddata(t, env)["acceptance"].([]any)
	met := false
	if len(acc) > 0 {
		m, _ := acc[0].(*jsonx.Object).Get("met")
		met = m == true
	}
	if !met {
		t.Errorf("AC-1 not met after a decision pass: %v", acc)
	}
}

// In an umbrella the owning sub-repo's tracker judges the author: a writer's
// decision marks the criterion, a non-writer's refuses.
func TestPlanPassDecisionUmbrella(t *testing.T) {
	for _, tc := range []struct {
		name    string
		writers map[string]bool
		want    int
	}{{"writer", map[string]bool{"fake-user": true}, 0}, {"non-writer", map[string]bool{}, 4}} {
		t.Run(tc.name, func(t *testing.T) {
			root, deps, fakes, _ := umbrellaProject(t)
			fakes["web"].Issues[1].Body = acceptBody
			deps.NewTracker = func(_ context.Context, dir string, _ any) (backlog.Tracker, error) {
				return writerFake{fakes[filepath.Base(dir)], tc.writers}, nil
			}
			code, env, stderr := rotaRunWith(t, deps, "--json", "-C", root, "item", "comment", "add", "web:2", "--kind", "decision", "--body-file", bodyFile(t, "approved\n"))
			cid, _ := issueGet(issueData(t, env), "commentId").(string)
			if code != 0 || cid == "" {
				t.Fatalf("comment add: %d %s %v", code, stderr, env)
			}
			code, _, stderr = rotaRunWith(t, deps, "--json", "-C", root, "plan", "pass", "#2", "AC-1", "--decision", cid)
			if code != tc.want {
				t.Fatalf("exit %d, want %d: %s", code, tc.want, stderr)
			}
		})
	}
}

func TestItemShowAcceptanceMarkFormats(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		root := trackerProject(t, issuesConfig)
		fake := acceptFixture()
		fake.Issues[0].Body = "## Acceptance\n- [ ] AC-1: first\n"
		deps := withTracker(t, fake)
		addProof(t, deps, root, "PASS", "abc1234", "check")
		if code, _, stderr := issueRunWith(t, deps, root, "plan", "pass", "#7", "AC-1", "--proof", "abc1234:check"); code != 0 {
			t.Fatalf("pass: %d %s", code, stderr)
		}
		if legacy {
			for i := range fake.Issues[0].Comments {
				if strings.HasPrefix(fake.Issues[0].Comments[i].Body, "<!-- rota:acceptance") {
					fake.Issues[0].Comments[i].Body = "<!-- rota:acceptance -->\n- AC-1 · 2026-12-20 · abc1234 · check · first\n"
				}
			}
		}
		for _, tc := range []struct {
			text, flag string
			met        bool
		}{
			{"first", "", true}, {"edited", "changed", false}, {"", "missing", false},
		} {
			fake.Issues[0].Body = "## Acceptance\n"
			if tc.text != "" {
				fake.Issues[0].Body += "- [ ] AC-1: " + tc.text + "\n"
			}
			code, env, stderr := issueRunWith(t, deps, root, "item", "show", "7")
			if code != 0 {
				t.Fatalf("show: %d %s", code, stderr)
			}
			list, _ := ddata(t, env)["acceptance"].([]any)
			if len(list) != 1 {
				t.Fatalf("show: %+v", list)
			}
			field := func(k string) any { v, _ := list[0].(*jsonx.Object).Get(k); return v }
			flag := any(tc.flag)
			if tc.flag == "" {
				flag = nil
			}
			if field("met") != tc.met || field("flag") != flag {
				t.Fatalf("legacy=%v text=%q got %+v", legacy, tc.text, list)
			}
			wantText := tc.text
			if legacy && tc.flag == "missing" {
				wantText = "first"
			}
			if field("text") != wantText {
				t.Fatalf("displayed text: got %q want %q", field("text"), wantText)
			}
		}
	}
}

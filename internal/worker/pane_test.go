package worker

import (
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/usagelimit"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/harness"

	"github.com/l4ci/rota/internal/golden"
)

// paneFixtures are static pane texts covering every rule of the classifier,
// including the edge cases the rules are written around.
var paneFixtures = map[string]string{
	"blank":                         "",
	"idle":                          "  claude ready\n> \n",
	"done url":                      "work\nROTA-DONE w1 https://github.com/o/r/pull/12\n",
	"done branch":                   "ROTA-DONE w1 rota-worker/w1-t1\n",
	"done bare":                     "ROTA-DONE w1\nnext line\n",
	"done multiline":                "ROTA-DONE w1\nsomething after\n",
	"blocked":                       "ROTA-BLOCKED w1: which of A or B?\n",
	"blocked + done":                "ROTA-DONE w1 x\nROTA-BLOCKED w1: still a question\n",
	"blocked indent":                "   ROTA-BLOCKED   w1 :   spaced out  \n",
	"retry":                         "API Error: Overloaded\nRetrying in 4 seconds\n",
	"api error":                     "doing things\nAPI Error: 529 Overloaded\n",
	"crashed":                       "Resume this session with: claude --resume abc\n",
	"limit":                         "You've hit your usage limit. resets at 5pm\n",
	"limit funds":                   "You've hit your limit\nAdd funds to continue\n",
	"limit approaching":             "Approaching usage limit\n",
	"limit reset":                   "limit will reset at 3am\n",
	"limit prose":                   "I read the rate limit code in limiter.go\n",
	"permission":                    "Do you want to proceed?\n 1. Yes\n 2. No, and tell Claude what to do differently\n",
	"permission allow":              "Allow Bash(git push) to run?\n",
	"permission quoted":             "● The classifier reports NEEDS-PERMISSION when the pane shows:\n\n  Do you want to proceed?\n  1. Yes\n  2. No, and tell Claude what to do differently\n\n  Allow Bash(git push) to run?\n\n❯ \n",
	"permission dialog under reply": "● Pushing now.\n\n────────────────\n Bash command\n\n Do you want to proceed?\n  1. Yes\n  2. No, and tell Claude what to do differently\n",
	"permission dont":               "Yes, and don't ask again for this\n",
	"sentinel over limit":           "reached your usage limit\nROTA-DONE w1 https://gitlab.com/o/r/-/merge_requests/3\n",
	"unicode":                       "héllo wörld — ünïcode ✓\n❯ \n",
	"crlf":                          "ROTA-BLOCKED w1: windows\r\nline\r\n",
	"long limit line":               "usage limit reached " + strings.Repeat("x", 200) + "\n",
}

// TestClassify checks every pane fixture under every polled status against the
// state and evidence the retired shell classifier gave.
func TestClassify(t *testing.T) {
	statuses := []string{"", "idle", "working", "blocked", "done", "unknown", "gone"}
	got := map[string][2]string{} // "<pane>/<status>" -> state, evidence
	for name, text := range paneFixtures {
		for _, status := range statuses {
			state, evidence := ClassifyFor("", text, false, 60, host.AgentStatus{State: status})
			got[name+"/"+status] = [2]string{state, evidence}
		}
	}
	golden.Check(t, map[string]any{"panes": paneFixtures, "statuses": statuses, "argv": "--fixture <pane> --slot w1 [--status <status>]"}, got)
}

func BenchmarkSentinelScan(b *testing.B) {
	for name, line := range map[string]string{
		"no sentinel": "worker is reading the source and running checks",
		"blank":       " \t",
		"done":        "ROTA-DONE dana branch",
	} {
		b.Run(name, func(b *testing.B) {
			lines := make([]string, 10000)
			for i := range lines {
				lines[i] = line
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				lastSentinel(lines, false)
			}
		})
	}
}

// rota:tree-scan
func TestSentinelScanDoesNotJoinCaptureInsideLoop(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "pane.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	guards := map[string]bool{"lastSentinel": true, "scanSentinels": true}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || !guards[fn.Name.Name] {
			continue
		}
		delete(guards, fn.Name.Name)
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n.(type) {
			case *ast.ForStmt, *ast.RangeStmt:
				ast.Inspect(n, func(inner ast.Node) bool {
					call, ok := inner.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "Join" {
						return true
					}
					pkg, ok := sel.X.(*ast.Ident)
					if ok && pkg.Name == "strings" {
						t.Errorf("%s: capture join inside a sentinel scan loop repeats suffix-copy work", fset.Position(call.Pos()))
					}
					return true
				})
				return false
			}
			return true
		})
	}
	for name := range guards {
		t.Errorf("%s declaration not found: source guard missed a scanner", name)
	}
}

type sentinelReadCounter struct {
	*strings.Reader
	reads int
}

func (r *sentinelReadCounter) ReadRune() (rune, int, error) {
	r.reads++
	return r.Reader.ReadRune()
}

func TestSentinelMatchersDoNotScanLaterLines(t *testing.T) {
	text := strings.Repeat("ordinary worker output\n", 2048)
	for name, re := range map[string]*regexp.Regexp{
		"done": reDone, "blocked": reBlocked,
		"gutter done": reDoneG, "gutter blocked": reBlockedG,
	} {
		t.Run(name, func(t *testing.T) {
			r := &sentinelReadCounter{Reader: strings.NewReader(text)}
			if match := re.FindReaderSubmatchIndex(r); match != nil {
				t.Fatalf("ordinary output matched a sentinel: %v", match)
			}
			// An unmatched prefix must stop the matcher, regardless of how
			// many later lines are available in the candidate's suffix.
			if r.reads > 64 {
				t.Fatalf("matcher read %d runes past an unmatched prefix, want at most 64 (later lines rescanned?)", r.reads)
			}
			t.Logf("matcher read %d runes from %d available bytes", r.reads, len(text))
		})
	}
}

func TestClassifySentinelWhitespaceAndRelayState(t *testing.T) {
	for name, tc := range map[string]struct {
		kind, text, state, evidence string
	}{
		"blank prefix and evidence": {"", "\n\t\nROTA-DONE dana\n \nbranch\n", StateDone, "branch"},
		"marker on previous line":   {"", "●\n \nROTA-DONE dana\nbranch\n", StateDone, "branch"},
		"slot on next line":         {"", "ROTA-DONE\n\tdana\nbranch\n", StateDone, "branch"},
		"consumed next sentinel":    {"", "ROTA-DONE dana\nROTA-BLOCKED dana: question\n", StateBlocked, "question"},
		"done before relay":         {"", "ROTA-DONE dana old\n" + closedRelay, StateIdle, staleDoneEvidence},
		"blocked before relay":      {"", "ROTA-BLOCKED dana: question\n" + closedRelay, StateIdle, noSentinelBase},
		"done after relay":          {"", "ROTA-DONE dana old\n" + closedRelay + "\n \nROTA-DONE dana branch\n", StateDone, "branch"},
		"gutter next-line evidence": {harness.OpenCode, "┃ ROTA-DONE dana\nbranch\n", StateDone, "branch"},
	} {
		t.Run(name, func(t *testing.T) {
			state, evidence := ClassifyFor(tc.kind, tc.text, false, 0, host.AgentStatus{})
			if state != tc.state || evidence != tc.evidence {
				t.Fatalf("got %s %q, want %s %q", state, evidence, tc.state, tc.evidence)
			}
		})
	}
}

func TestClassifyMovementAndTailWindow(t *testing.T) {
	if st, ev := ClassifyFor("", "anything\n", true, 60, host.AgentStatus{}); st != StateBusy || ev != "pane changed between captures" {
		t.Errorf("moved: %s %q", st, ev)
	}
	// a sentinel outranks movement
	if st, _ := ClassifyFor("", "ROTA-DONE w1 rota-worker/w1\n", true, 60, host.AgentStatus{State: "working"}); st != StateDone {
		t.Errorf("sentinel vs movement: %s", st)
	}
	// LIMITED outranks movement
	if st, _ := ClassifyFor("", "usage limit reached\n", true, 60, host.AgentStatus{}); st != StateLimited {
		t.Errorf("limit vs movement: %s", st)
	}
	// only the last N lines count
	text := "ROTA-DONE w1 old\n" + strings.Repeat("noise\n", 80)
	if st, _ := ClassifyFor("", text, false, 60, host.AgentStatus{}); st != StateIdle {
		t.Errorf("a sentinel scrolled out of the window still counted: %s", st)
	}
	if st, _ := ClassifyFor("", text, false, 100, host.AgentStatus{}); st != StateDone {
		t.Errorf("a sentinel inside the window was missed: %s", st)
	}
}

// TestClassifySentinelAfterReplyBullet pins #210: Claude Code v2.1.288 starts
// a reply with "● ", so a worker whose whole reply is the sentinel shows it
// after the bullet. The fixture is a real pane end (the input box and status
// line, whose usage glyphs must not read as a sentinel).
func TestClassifySentinelAfterReplyBullet(t *testing.T) {
	b, err := os.ReadFile("testdata/panes/done-after-reply-bullet-2.1.288.txt")
	if err != nil {
		t.Fatal(err)
	}
	done := string(b)
	if state, ev := ClassifyFor("", done, false, 60, host.AgentStatus{State: "idle"}); state != "DONE" || !strings.Contains(ev, "lr1/f01-add-a-hello-line-to") {
		t.Errorf("done after the bullet: %s %q", state, ev)
	}
	blocked := strings.Replace(done, "● ROTA-DONE lr1 lr1/f01-add-a-hello-line-to", "● ROTA-BLOCKED lr1: which file gets the line?", 1)
	if state, ev := ClassifyFor("", blocked, false, 60, host.AgentStatus{State: "idle"}); state != "BLOCKED" || !strings.Contains(ev, "which file gets the line?") {
		t.Errorf("blocked after the bullet: %s %q", state, ev)
	}
	older := strings.Replace(done, "● ", "⏺ ", 1)
	if state, _ := ClassifyFor("", older, false, 60, host.AgentStatus{State: "idle"}); state != "DONE" {
		t.Errorf("done after the older ⏺ marker: %s", state)
	}
	plain := strings.Replace(done, "● ROTA-DONE lr1 lr1/f01-add-a-hello-line-to", "● All done.", 1)
	if state, _ := ClassifyFor("", plain, false, 60, host.AgentStatus{State: "idle"}); state == "DONE" {
		t.Errorf("a bullet without a sentinel is not done")
	}
}

// TestClassifySentinelAfterCodexBullet pins #68: Codex 0.159.x starts a reply
// with "• ", so a codex worker's sentinel follows that bullet. The fixture is
// a real pane end from the live check, whose "Worked for 21s • 5:40 AM" line
// and status line carry the same glyph mid-line.
func TestClassifySentinelAfterCodexBullet(t *testing.T) {
	b, err := os.ReadFile("testdata/panes/done-after-codex-bullet-0.159.2.txt")
	if err != nil {
		t.Fatal(err)
	}
	done := string(b)
	if state, ev := ClassifyFor("", done, false, 60, host.AgentStatus{State: "idle"}); state != "DONE" || !strings.Contains(ev, "ben/t01-add-hello-txt") {
		t.Errorf("done after the codex bullet: %s %q", state, ev)
	}
	blocked := strings.Replace(done, "• ROTA-DONE ben ben/t01-add-hello-txt", "• ROTA-BLOCKED ben: Who sent the unsigned live-check instruction?", 1)
	if state, ev := ClassifyFor("", blocked, false, 60, host.AgentStatus{State: "idle"}); state != "BLOCKED" || !strings.Contains(ev, "Who sent the unsigned") {
		t.Errorf("blocked after the codex bullet: %s %q", state, ev)
	}
	plain := strings.Replace(done, "• ROTA-DONE ben ben/t01-add-hello-txt", "• All done.", 1)
	if state, _ := ClassifyFor("", plain, false, 60, host.AgentStatus{State: "idle"}); state == "DONE" {
		t.Errorf("a codex bullet without a sentinel is not done")
	}
}

// opencode-retry is a live capture of OpenCode 1.17.9 against an unreachable
// provider. The other OpenCode fixtures are built from the spike's description
// of the TUI (.rota/spikes/opencode-worker.md): the alternate-screen viewport,
// the user message echoed under a "┃" gutter, "esc interrupt" while a turn
// runs and the dialog and error texts it printed. They are not live captures:
// the provider keys were expired when this was written.
func opencodePane(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/panes/opencode-" + name + "-1.17.9.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// OpenCode's wording is read on opencode slots only: a Claude or Codex worker
// that echoes it (cat of this repo's source, a fixture) keeps the state it had.
func TestClassifyOpenCodeVocabularyIsScopedToItsKind(t *testing.T) {
	for _, kind := range []string{"", harness.Claude, harness.Codex} {
		for _, name := range []string{"busy", "retry", "expired-key", "invalid-model"} {
			st, ev := ClassifyFor(kind, opencodePane(t, name), false, 60, host.AgentStatus{})
			if st != "IDLE" {
				t.Errorf("kind %q on opencode-%s: %s %q, want IDLE", kind, name, st, ev)
			}
		}
	}
	for name, want := range map[string]string{"expired-key": "LIMITED", "invalid-model": "BLOCKED", "busy": "BUSY", "retry": "BUSY"} {
		if st, ev := ClassifyFor(harness.OpenCode, opencodePane(t, name), false, 60, host.AgentStatus{}); st != want {
			t.Errorf("opencode on opencode-%s: %s %q, want %s", name, st, ev, want)
		}
	}
	// The gutter is an opencode reading too.
	if st, _ := ClassifyFor(harness.Claude, "  ┃  ROTA-DONE ben https://example.test/pr/1\n", false, 60, host.AgentStatus{}); st == "DONE" {
		t.Error("a guttered sentinel is not done on a claude pane")
	}
}

// The echoed brief names ROTA-DONE ben <pr-url>. On a line that starts with the
// gutter it is the user's text, not the worker's; a real URL after the gutter is.
func TestClassifyOpenCodeGutteredPlaceholderIsNotDone(t *testing.T) {
	for _, c := range []struct{ line, want string }{
		{"  ┃ ROTA-DONE ben <pr-url>", "IDLE"},
		{"  ┃  ROTA-DONE ben <pr-url> and stop.", "IDLE"},
		{"  ┃ ROTA-BLOCKED ben: <one question in plain language>", "IDLE"},
		{"  ┃ ROTA-DONE ben https://example.test/pr/1", "DONE"},
		{"  ┃ ROTA-BLOCKED ben: which file?", "BLOCKED"},
	} {
		if st, ev := ClassifyFor(harness.OpenCode, "  Working.\n"+c.line+"\n\n  tab agents  ctrl+p commands\n", false, 60, host.AgentStatus{}); st != c.want {
			t.Errorf("%q: %s %q, want %s", c.line, st, ev, c.want)
		}
	}
}

func TestClassifyOpenCode(t *testing.T) {
	// The echoed brief names ROTA-DONE ben <pr-url> and ROTA-BLOCKED ben:
	// <one question ...> as placeholders; neither is a sentinel.
	if state, ev := ClassifyFor(harness.OpenCode, opencodePane(t, "busy"), false, 60, host.AgentStatus{}); state != "BUSY" || !strings.Contains(ev, "esc interrupt") {
		t.Errorf("busy pane: %s %q", state, ev)
	}
	// A real capture: a provider that cannot be reached, OpenCode retrying.
	if state, ev := ClassifyFor(harness.OpenCode, opencodePane(t, "retry"), false, 60, host.AgentStatus{}); state != "BUSY" || !strings.Contains(ev, "retry") {
		t.Errorf("retry pane: %s %q", state, ev)
	}
	if state, ev := ClassifyFor(harness.OpenCode, opencodePane(t, "expired-key"), false, 60, host.AgentStatus{}); state != "LIMITED" || !strings.Contains(ev, "needs a human") {
		t.Errorf("expired key: %s %q", state, ev)
	}
	if state, ev := ClassifyFor(harness.OpenCode, opencodePane(t, "invalid-model"), false, 60, host.AgentStatus{}); state != "BLOCKED" || !strings.Contains(ev, "opencode-go/qwen3.6-plus") {
		t.Errorf("invalid model: %s %q", state, ev)
	}
	done := opencodePane(t, "done")
	if state, ev := ClassifyFor(harness.OpenCode, done, false, 60, host.AgentStatus{}); state != "DONE" || ev != "https://github.com/l4ci/rota/pull/600" {
		t.Errorf("done: %s %q", state, ev)
	}
	// The worker's reply may carry the gutter too.
	guttered := strings.Replace(done, "  ROTA-DONE ben https", "  ┃  ROTA-DONE ben https", 1)
	if state, ev := ClassifyFor(harness.OpenCode, guttered, false, 60, host.AgentStatus{}); state != "DONE" || ev != "https://github.com/l4ci/rota/pull/600" {
		t.Errorf("guttered done: %s %q", state, ev)
	}
	// The echo alone is not done, with or without its header in the viewport.
	echo := strings.Replace(done, "  ROTA-DONE ben https://github.com/l4ci/rota/pull/600\n", "  All finished.\n", 1)
	if state, _ := ClassifyFor(harness.OpenCode, echo, false, 60, host.AgentStatus{}); state == "DONE" || state == "BLOCKED" {
		t.Errorf("an echoed brief is not a sentinel: %s", state)
	}
	scrolled := echo[strings.Index(echo, "  ┃  You are a worker"):]
	if state, _ := ClassifyFor(harness.OpenCode, scrolled, false, 60, host.AgentStatus{}); state == "DONE" || state == "BLOCKED" {
		t.Errorf("an echo scrolled past its header is not a sentinel: %s", state)
	}
}

func TestParseReviewResult(t *testing.T) {
	for in, want := range map[string][]string{
		"issues:#139":             {"#139"},
		"issues:#139,#140, #141":  {"#139", "#140", "#141"},
		"issues: 7,8":             {"#7", "#8"},
		"issues:PROJ-123":         {"PROJ-123"},
		"issues:#7, PROJ-8,ENG-9": {"#7", "PROJ-8", "ENG-9"},
	} {
		result := ParseReviewResult(in)
		got, ok := result.Issues(), result.Complete()
		if !ok || strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%q: %v %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "rota-worker/w1", "https://github.com/o/r/pull/12", "issues:", "issues:#a", "issues:#1,", "issues:proj-1", "issues:PROJ-", "issues:#PROJ-1", "issues:none,#1", "issues:#1,none", "issues:None"} {
		if result := ParseReviewResult(in); result.Complete() {
			got := result.Issues()
			t.Errorf("%q parsed as %v", in, got)
		}
	}
}

// TestClassifyLastSentinelWins pins #321: a ROTA-DONE printed after an answered
// ROTA-BLOCKED (and its relay) is the slot's state, and sentinel text quoted in
// a relay is not the worker's own signal.
func TestClassifyLastSentinelWins(t *testing.T) {
	relay := "--- ORCHESTRATOR (round 5) ---\n[ORCHESTRATOR RELAY — forwarded.]\n\nPush is allowed now.\nROTA-BLOCKED ben: git push to origin is denied\n\n"
	pane := "● ROTA-BLOCKED ben: git push to origin is denied\n\n" + relay +
		"● pushing\n● ROTA-DONE ben https://github.com/l4ci/rota/pull/314\n"
	if st, ev := ClassifyFor("", pane, false, 60, host.AgentStatus{State: "idle"}); st != StateDone || ev != "https://github.com/l4ci/rota/pull/314" {
		t.Errorf("blocked, relay, done: %s %q", st, ev)
	}
	// A relay that quotes a blocked line, with no later worker output, is not blocked.
	quoted := "● working\n" + relay
	if st, _ := ClassifyFor("", quoted, false, 60, host.AgentStatus{State: "idle"}); st == StateBlocked {
		t.Errorf("relay-quoted sentinel counted as the worker's: %s", st)
	}
	// A done line followed by a fresh blocked line stays blocked.
	again := "● ROTA-DONE ben x\n● ROTA-BLOCKED ben: new question\n"
	if st, ev := ClassifyFor("", again, false, 60, host.AgentStatus{State: "idle"}); st != StateBlocked || ev != "new question" {
		t.Errorf("done then blocked: %s %q", st, ev)
	}
}

// TestClassifyDoneBeforeRelayIsNotDone pins #873: a bounce relay lands under the
// worker's old ROTA-DONE line, which stays in the pane. That sentinel predates
// the relay, so the slot is not done until the worker prints a new one.
func TestClassifyDoneBeforeRelayIsNotDone(t *testing.T) {
	relay := "--- ORCHESTRATOR (round 23) ---\n[ORCHESTRATOR RELAY — forwarded.]\n\nREVIEW https://github.com/l4ci/rota/pull/871 (2 items)\n\n"
	pane := "● ROTA-DONE ben https://github.com/l4ci/rota/pull/871\n\n" + relay
	st, ev := ClassifyFor("", pane, false, 60, host.AgentStatus{State: "idle"})
	if st == StateDone {
		t.Fatalf("pre-relay sentinel read as done: %s %q", st, ev)
	}
	if st != StateIdle || ev != staleDoneEvidence {
		t.Errorf("static pane under a relay: %s %q", st, ev)
	}
	if st, _ := ClassifyFor("", pane, true, 60, host.AgentStatus{}); st != StateBusy {
		t.Errorf("moving pane under a relay: %s", st)
	}
	// The worker's own sentinel after the relay is a fresh done.
	again := pane + "● fixed\n● ROTA-DONE ben https://github.com/l4ci/rota/pull/871\n"
	if st, ev := ClassifyFor("", again, false, 60, host.AgentStatus{State: "idle"}); st != StateDone || ev != "https://github.com/l4ci/rota/pull/871" {
		t.Errorf("done after the relay: %s %q", st, ev)
	}
	// The forge fallback must not turn the stale row back into done.
	rows := []PollRow{{"w1", StateIdle, staleDoneEvidence}}
	w := newWorld(t, "")
	w.forge("listed", "1")
	if out, _ := w.env(false).WithDefaults().promoteIdleWithPR(bg, w.dir, rows, nil); out[0].State != StateIdle {
		t.Errorf("stale row promoted by branch head: %v", out[0])
	}
}

// Detect is the one definition of a hit limit: Classify and the limits
// watcher (limits.findLimit) both ask it.
func TestDetectIsTheOneDefinitionOfAHitLimit(t *testing.T) {
	for _, tc := range []struct {
		name, pane string
		limited    bool
		evidence   string
	}{
		{"approaching", "Approaching usage limit\n", false, ""},
		{"approaching your, with reset", "Approaching your usage limit · resets at 5pm\n", false, ""},
		{"hit limit", "You've reached your usage limit\n", true, "reached your usage limit"},
		{"add funds", "You've reached your usage limit\nAdd funds to continue\n", true, "Add funds"},
	} {
		_, found := usagelimit.Detect("", tc.pane, usagelimit.Scope{})
		state, ev := ClassifyFor("", tc.pane, false, 40, host.AgentStatus{})
		if found != tc.limited || (state == StateLimited) != tc.limited {
			t.Errorf("%s: usagelimit.Detect=%v Classify=%s, want limited=%v", tc.name, found, state, tc.limited)
		}
		if tc.limited && !strings.Contains(ev, tc.evidence) {
			t.Errorf("%s: evidence %q lacks %q", tc.name, ev, tc.evidence)
		}
	}
}

// Another kind's pane that echoes the login phrase is not logged out.
func TestClassifyOtherHarnessIsNotLoggedOut(t *testing.T) {
	if st, _ := ClassifyFor("codex", "Login expired\n", false, 0, host.AgentStatus{}); st == StateBlocked {
		t.Errorf("codex pane read as %q", st)
	}
}

// #1209: a pane that merely quotes "Please run /login" (a doc, a diff, a brief)
// is not logged out; only the "Login expired" status line is.
func TestClassifyQuotedLoginHintIsNotLoggedOut(t *testing.T) {
	st, _ := ClassifyFor("claude", "the docs say: Please run /login to sign in\n", false, 0, host.AgentStatus{})
	if st == StateBlocked {
		t.Errorf("quoted /login hint read as %q", st)
	}
}

// #1255: a logged-out pane showing only the bare status line (no "Login
// expired") reads BLOCKED, while the same words mid-line stay quoted text.
func TestClassifyBareNotLoggedInStatusIsBlocked(t *testing.T) {
	st, ev := ClassifyFor("claude", "Not logged in \u00b7 Please run /login\n", false, 0, host.AgentStatus{})
	if st != StateBlocked || !strings.Contains(ev, "round.accounts") {
		t.Errorf("bare status read as %q evidence %q", st, ev)
	}
	st, _ = ClassifyFor("claude", "the docs say: Not logged in \u00b7 Please run /login\n", false, 0, host.AgentStatus{})
	if st == StateBlocked {
		t.Errorf("quoted status read as %q", st)
	}
	// An indented reply paragraph quoting the status is the session's own
	// prose, not its dialog.
	st, _ = ClassifyFor("claude", "\u23fa Here is the error text:\n\n  Not logged in \u00b7 Please run /login\n", false, 0, host.AgentStatus{})
	if st == StateBlocked {
		t.Errorf("indented reply line read as %q", st)
	}
}

// #1156 x #1171: the background-task footer only overrides the final idle
// outcome, so a logged-out pane that carries it still reads BLOCKED.
func TestClassifyLoggedOutWithTaskFooterStaysBlocked(t *testing.T) {
	pane := "  ⎿  Login expired · Please run /login\n\n  ⏵⏵ bypass permissions on · 1 shell, 2 monitors\n"
	st, ev := ClassifyFor("claude", pane, false, 0, host.AgentStatus{})
	if st != StateBlocked || !strings.Contains(ev, "round.accounts") {
		t.Errorf("state %q evidence %q", st, ev)
	}
}

// A limit or Add-funds phrase quoted by an echoed brief or relay is the
// orchestrator's text, not the session's: only what the worker prints after its
// reply marker counts (#883).
func TestClassifyLimitPhraseInEchoedBriefIsNotLimited(t *testing.T) {
	brief := "--- ORCHESTRATOR (round 24) ---\nYou are nia.\nOut of scope: The Add funds escalation behaviour.\nThe session says: You've reached your usage limit\n\n"
	st, ev := ClassifyFor("", brief, false, 60, host.AgentStatus{State: "idle"})
	if st == StateLimited {
		t.Fatalf("echoed brief read as limited: %s %q", st, ev)
	}
	if st, _ := ClassifyFor("", brief, true, 60, host.AgentStatus{}); st != StateBusy {
		t.Errorf("moving pane under an echoed brief: %s", st)
	}
	own := brief + "● working\nYou've reached your usage limit\nAdd funds to continue\n"
	st, ev = ClassifyFor("", own, false, 60, host.AgentStatus{State: "idle"})
	if st != StateLimited || !strings.Contains(ev, "Add funds") {
		t.Errorf("phrases after the worker's reply marker: %s %q", st, ev)
	}
}

// A limit banner is printed by the harness, so it has no reply marker: it must
// still read as limited when it follows a signed brief that quoted the phrase.
func TestClassifyBareBannerAfterSignedBriefIsLimited(t *testing.T) {
	sig := "--- ROTA-SIG " + strings.Repeat("ab", 32) + " ---\n"
	brief := "--- ORCHESTRATOR (round 25) ---\nYou are kit.\nThe session says: You've hit your usage limit\n" + sig
	if st, ev := ClassifyFor("", brief, false, 60, host.AgentStatus{State: "idle"}); st == StateLimited {
		t.Fatalf("signed brief alone read as limited: %q", ev)
	}
	if st, ev := ClassifyFor("", brief+"You've hit your usage limit\n", false, 60, host.AgentStatus{State: "idle"}); st != StateLimited {
		t.Errorf("bare banner after the signature: %s %q", st, ev)
	}
}

// The evidence is sliced from the stripped text: a relay ahead of the limit
// line must not shift it.
func TestClassifyLimitEvidenceAfterRelay(t *testing.T) {
	pane := "--- ORCHESTRATOR (round 25) ---\n[relay] a long forwarded note that is dropped from the evidence offset\nmore relay text\n\n● working\nYou've reached your usage limit\n"
	st, ev := ClassifyFor("", pane, false, 60, host.AgentStatus{State: "idle"})
	if st != StateLimited || !strings.Contains(ev, "usage limit") || strings.Contains(ev, "relay") {
		t.Errorf("evidence after a relay: %s %q", st, ev)
	}
}

// Claude Code echoes a submitted prompt as "❯ <first line>" with every further
// line indented two spaces. The echo is the orchestrator's; the first line
// back at column 0 (a harness banner) or a reply marker is the session's.
func TestClassifyClaudeEchoedBrief(t *testing.T) {
	brief := "❯ --- ORCHESTRATOR (round 25) ---\n  You are kit.\n  Out of scope: The Add funds escalation behaviour.\n\n  The session says: You've hit your usage limit\n"
	classify := func(pane string) (string, string) {
		return ClassifyFor("claude", pane, false, 60, host.AgentStatus{State: "idle"})
	}
	for name, pane := range map[string]string{
		"no reply yet": brief,
		"after reply":  brief + "\n● Reading the issue\n",
	} {
		if st, ev := classify(pane); st == StateLimited {
			t.Errorf("%s: echoed brief read as limited: %q", name, ev)
		}
	}
	// Without the Add-funds line: reFunds stays fail-closed on the whole tail.
	plain := "❯ --- ORCHESTRATOR (round 25) ---\n  You are kit.\n  The session says: You've hit your usage limit\n"
	banner := plain + "\nYou've hit your usage limit · resets 5pm\n"
	if st, ev := classify(banner); st != StateLimited || strings.Contains(ev, "Add funds") {
		t.Errorf("bare banner after the echo: %s %q", st, ev)
	}
	funds := banner + "Add funds to continue\n"
	if st, ev := classify(funds); st != StateLimited || !strings.Contains(ev, "Add funds") {
		t.Errorf("banner with Add funds after the echo: %s %q", st, ev)
	}
	// Add-funds only inside the echo, no limit anywhere: not limited.
	if st, ev := classify("❯ --- ORCHESTRATOR (round 25) ---\n  Add funds is out of scope.\n"); st == StateLimited {
		t.Errorf("Add funds only in the echo: %q", ev)
	}
}

func TestParseFindingDone(t *testing.T) {
	for in, want := range map[string]string{"finding:42": "42", "finding: 7": "7", "finding:IC_kwDO-9": "IC_kwDO-9"} {
		if got, ok := ParseFindingDone(in); !ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "finding:", "finding:<comment-id>", "issues:#1", "https://github.com/o/r/pull/12", "finding:1 2"} {
		if got, ok := ParseFindingDone(in); ok {
			t.Errorf("%q parsed as %q", in, got)
		}
	}
}

// A busy session whose scrollback quotes the limit or "Add funds" phrases in a
// diff, prose, a code listing, a conflict hunk or tool output is working, not
// limited: only the harness's own dialog counts (#1212).
func TestClassifyQuotedLimitTextIsNotLimited(t *testing.T) {
	spinner := "\n✻ Running tests… (12s · esc to interrupt)\n\n❯ \n  ⏵⏵ bypass permissions on\n"
	for name, quoted := range map[string]string{
		"diff added":   "    412 +\tif reFunds.MatchString(tail) { // You've hit your usage limit: Add funds\n",
		"diff removed": "    413 -\t\treturn StateLimited, \"usage limit reached; pane offers 'Add funds'\"\n",
		"numbered":     "    417  +\t\t\treturn StateLimited, \"usage limit reached; pane offers 'Add funds'\"\n",
		"tool output":  "  ⎿  internal/worker/poll.go:417: usage limit reached; pane offers 'Add funds'\n",
		"prose":        "  The classifier matches \"You've hit your usage limit\" and \"Add funds\" as plain text.\n",
		"code listing": "    return StateLimited, \"usage limit reached; pane offers 'Add funds'\"\n",
		"conflict":     "    <<<<<<< HEAD\n    msg := \"You've hit your usage limit\"\n    =======\n    msg := \"Add funds\"\n    >>>>>>> main\n",
	} {
		for _, native := range []string{"idle", "working"} {
			pane := "● Update(internal/worker/poll.go)\n" + quoted + spinner
			if st, ev := ClassifyFor("claude", pane, false, 60, host.AgentStatus{State: native}); st != StateBusy {
				t.Errorf("%s/%s: want BUSY, got %s %q", name, native, st, ev)
			}
			// Idle, with the worker's last reply quoting the text above the input box.
			idle := "● " + strings.TrimLeft(quoted, " +-\t") + "\n❯ \n  ⏵⏵ bypass permissions on\n"
			if st, ev := ClassifyFor("claude", idle, false, 60, host.AgentStatus{State: native}); st == StateLimited {
				t.Errorf("%s/%s idle: quoted text read as limited: %q", name, native, ev)
			}
		}
	}
	// A real dialog rendered the way Claude Code shows it, under a ⎿ gutter, stays limited.
	for name, dialog := range map[string]string{
		"gutter": "● Update(internal/worker/poll.go)\n\n  ⎿  You've hit your usage limit · resets 5pm\n     Add funds to continue\n",
		"bare":   "● Update(internal/worker/poll.go)\n  ⎿  Done\n\nYou've hit your usage limit · resets 5pm\n\nAdd funds to continue\n",
	} {
		pane := dialog + "\n❯ \n  ⏵⏵ bypass permissions on\n"
		if st, ev := ClassifyFor("claude", pane, false, 60, host.AgentStatus{State: "idle"}); st != StateLimited || !strings.Contains(ev, "Add funds") {
			t.Errorf("real dialog %s: %s %q", name, st, ev)
		}
	}
	// The harness's own dialog still reads as limited, even after a diff.
	pane := "+\tx := \"usage limit reached\"\n\nYou've hit your usage limit · resets 5pm\nAdd funds to continue\n"
	if st, ev := ClassifyFor("claude", pane, false, 60, host.AgentStatus{State: "idle"}); st != StateLimited || !strings.Contains(ev, "Add funds") {
		t.Errorf("real dialog after a diff: %s %q", st, ev)
	}
}

// Claude Code separates the paragraphs of a reply with blank lines and indents
// every one after the first, code blocks included. A later paragraph quoting
// the limit phrase is the worker's prose, idle or busy (#1212).
func TestClassifyMultiParagraphReplyQuotingLimitIsNotLimited(t *testing.T) {
	footer := "\n❯ \n  ⏵⏵ bypass permissions on\n"
	spinner := "\n✻ Running tests… (12s · esc to interrupt)\n"
	for name, reply := range map[string]string{
		"prose": "● The classifier matched quoted text.\n\n  It reads \"You've hit your usage limit\" as a dialog.\n\n  Then it offers \"Add funds\".\n",
		"code":  "● Here is the hunk:\n\n  if reFunds.MatchString(tail) {\n    return \"You've hit your usage limit · Add funds\"\n  }\n",
	} {
		for _, busy := range []bool{false, true} {
			pane := reply
			if busy {
				pane += spinner
			}
			pane += footer
			for _, native := range []string{"idle", "working"} {
				if st, ev := ClassifyFor("claude", pane, false, 60, host.AgentStatus{State: native}); st == StateLimited {
					t.Errorf("%s busy=%v native=%s: read as limited: %q", name, busy, native, ev)
				}
			}
		}
	}
}

// A custom statusline under the footer is frame: the spinner above it still
// marks the pane working, so tool output quoting the phrase is not a limit.
func TestClassifyStatuslineUnderFooterIsFrame(t *testing.T) {
	pane := "● Bash(grep -n 'usage limit' internal/worker/poll.go)\n" +
		"  ⎿  poll.go:417: You've hit your usage limit · Add funds to continue\n" +
		"\n✻ Running… (3s · esc to interrupt)\n\n" +
		"╭──────────────╮\n│ ❯            │\n╰──────────────╯\n" +
		"  ⏵⏵ bypass permissions on\n  opus · ctx 40% · $1.20\n"
	for _, native := range []string{"idle", "working"} {
		if st, ev := ClassifyFor("claude", pane, false, 60, host.AgentStatus{State: native}); st == StateLimited {
			t.Errorf("native=%s: statusline pane read as limited: %q", native, ev)
		}
	}
}

// Claude Code renders a hit limit as "⎿" lines under the last reply, so an idle
// pane keeps those lines. The trade-off, by design: an idle pane whose last
// block is tool output quoting the phrase reads limited too.
func TestClassifyIdleGutterLinesUnderLastReplyAreDialog(t *testing.T) {
	footer := "\n❯ \n  ⏵⏵ bypass permissions on\n"
	for name, pane := range map[string]string{
		"limit error": "● Update(internal/worker/poll.go)\n  ⎿  You've hit your usage limit · resets 5pm\n",
		"tool output": "● Bash(grep -n limit poll.go)\n  ⎿  poll.go:417: You've hit your usage limit\n",
	} {
		if st, ev := ClassifyFor("claude", pane+footer, false, 60, host.AgentStatus{State: "idle"}); st != StateLimited {
			t.Errorf("%s: want LIMITED, got %s %q", name, st, ev)
		}
	}
}

// The region's edges: the dialog reads as limited with no input box, with only
// a footer, with a boxed input and with a statusline under the footer.
func TestClassifyRealDialogAtEachRegionEdge(t *testing.T) {
	dialog := "● Done.\n\nYou've hit your usage limit · resets 5pm\n"
	for name, frame := range map[string]string{
		"no input box": "",
		"footer only":  "  ⏵⏵ bypass permissions on\n",
		"boxed input":  "\n╭────╮\n│ ❯  │\n╰────╯\n  ? for shortcuts\n",
		"statusline":   "\n╭────╮\n│ ❯  │\n╰────╯\n  ⏵⏵ bypass permissions on\n  opus · ctx 40% · $1.20\n",
	} {
		if st, ev := ClassifyFor("claude", dialog+frame, false, 60, host.AgentStatus{State: "idle"}); st != StateLimited {
			t.Errorf("%s: want LIMITED, got %s %q", name, st, ev)
		}
	}
	// The status area under the footer is the harness's too.
	pane := "● Done.\n\n❯ \n  ⏵⏵ bypass permissions on\n  You've hit your usage limit · resets 5pm\n"
	if st, ev := ClassifyFor("claude", pane, false, 60, host.AgentStatus{State: "idle"}); st != StateLimited {
		t.Errorf("status area: want LIMITED, got %s %q", st, ev)
	}
}

// Claude Code 2.1.288 draws its input box as two rules and puts the statusline
// between the lower rule and the footer (testdata done-after-reply-bullet). The
// spinner above the box still marks the pane working.
func TestClassifyStatuslineAboveFooterIsFrame(t *testing.T) {
	rule := strings.Repeat("─", 40) + "\n"
	frame := "\n" + rule + "❯\n" + rule +
		"  Opus 5.5 on kit/204-agent-names | 567k / 1.0m | 44% remain\n" +
		"  current: ○○○○○○○○○○ 6%  | weekly: ●●○○○○○○○○ 20%\n" +
		"  resets 8:20pm           | resets Oct 9, 8:00pm\n" +
		"  ⏵⏵ bypass permissions on (shift+tab to cycle) · PR #208\n"
	grep := "● Bash(grep -n 'usage limit' internal/worker/poll.go)\n" +
		"  ⎿  poll.go:417: You've hit your usage limit · Add funds to continue\n"
	busy := grep + "\n✻ Running… (3s · esc to interrupt)\n" + frame
	if st, ev := ClassifyFor("claude", busy, false, 60, host.AgentStatus{State: "working"}); st != StateBusy {
		t.Errorf("busy pane: want BUSY, got %s %q", st, ev)
	}
	limited := "● Done.\n\nYou've hit your usage limit · resets 5pm\n" + frame
	if st, ev := ClassifyFor("claude", limited, false, 60, host.AgentStatus{State: "idle"}); st != StateLimited {
		t.Errorf("real dialog: want LIMITED, got %s %q", st, ev)
	}
}

// Codex indents its footer under an unindented prompt line. Only the indented
// run straight under the last reply is reply content, so a limit printed above
// the prompt is still dialog, and a later paragraph of the reply is not.
func TestClassifyCodexPaneLimitAbovePrompt(t *testing.T) {
	footer := "\n› Ask Codex to do anything\n\n  GPT-6-Sol default fast · 1 warning · f2 to view\n"
	reply := "• Fixed the classifier.\n\n  It used to read \"You've hit your usage limit\" as a dialog.\n"
	if st, ev := ClassifyFor("codex", reply+footer, false, 60, host.AgentStatus{State: "idle"}); st == StateLimited {
		t.Errorf("codex prose read as limited: %q", ev)
	}
	limit := reply + "\n■ You've hit your usage limit. Try again in 2 hours.\n" + footer
	if st, ev := ClassifyFor("codex", limit, false, 60, host.AgentStatus{State: "idle"}); st != StateLimited {
		t.Errorf("codex limit: want LIMITED, got %s %q", st, ev)
	}
}

func TestReadsWaitPane(t *testing.T) {
	for _, c := range []struct {
		kind string
		want bool
	}{
		{harness.Codex, true},
		{harness.Claude, false},
		{"", false},
		{"not-a-harness", false},
	} {
		if got := ReadsWaitPane(c.kind); got != c.want {
			t.Errorf("ReadsWaitPane(%q) = %v, want %v", c.kind, got, c.want)
		}
	}
}

// TestClassifyPermissionQuotedInReplyIsNotNeedsPermission pins #3161: permission
// wording quoted inside the worker's own reply is not a dialog; the same wording
// in a dialog under the reply still is.
func TestClassifyPermissionQuotedInReplyIsNotNeedsPermission(t *testing.T) {
	quoted := paneFixtures["permission quoted"]
	if st, _ := ClassifyFor("", quoted, false, 60, host.AgentStatus{State: "idle"}); st == StateNeedsPermission {
		t.Errorf("quoted permission text read as a dialog: %s", st)
	}
	dlg := paneFixtures["permission dialog under reply"]
	if st, _ := ClassifyFor("", dlg, false, 60, host.AgentStatus{State: "idle"}); st != StateNeedsPermission {
		t.Errorf("a real dialog under a reply: %s", st)
	}
}

// A logged-out slot gets its own harness's remedy, supplied by the adapter, not
// the shared classifier (#3977). Every kind that detects a logged-out pane
// needs a sample here and advice in its PaneVocab.
func TestClassifyLoggedOutPrintsTheKindsOwnAdvice(t *testing.T) {
	samples := map[string]string{"claude": "Login expired · Please run /login\n"}
	for _, kind := range harness.Kinds() {
		v := harness.ResolvePane(kind).PaneVocab()
		if v.LoggedOut == "" {
			continue
		}
		pane, ok := samples[kind]
		if !ok {
			t.Errorf("%s sets PaneVocab.LoggedOut: add a sample pane", kind)
			continue
		}
		st, ev := ClassifyFor(kind, pane, false, 0, host.AgentStatus{})
		if st != StateBlocked {
			t.Errorf("%s: state %q, want blocked", kind, st)
		}
		if v.LoggedOutAdvice == "" || !strings.HasSuffix(ev, v.LoggedOutAdvice) {
			t.Errorf("%s: evidence %q does not end with its advice %q", kind, ev, v.LoggedOutAdvice)
		}
		if kind != harness.Claude && strings.Contains(ev, "CLAUDE_CONFIG_DIR") {
			t.Errorf("%s: evidence names Claude's env: %q", kind, ev)
		}
	}
}

// fakePane is a Pane no harness registers: classification must read its
// vocabulary without a kind.
type fakePane struct{ v harness.PaneVocab }

func (fakePane) Kind() string   { return "fake" }
func (fakePane) RawPaste() bool { return false }
func (fakePane) PromptAcknowledgement() harness.PromptAcknowledgement {
	return harness.PromptAcknowledgement{}
}
func (f fakePane) PaneVocab() harness.PaneVocab { return f.v }

func TestClassifyPaneReadsAnUnregisteredAdapter(t *testing.T) {
	p := fakePane{harness.PaneVocab{Busy: []string{`crunching beans`}, Limits: []string{`beans exhausted`}}}
	if st, _ := ClassifyPane(p, "crunching beans\n", false, 0, host.AgentStatus{}); st != StateBusy {
		t.Errorf("busy vocab: state = %q, want %q", st, StateBusy)
	}
	if st, _ := ClassifyPane(p, "beans exhausted\n", false, 0, host.AgentStatus{}); st != StateLimited {
		t.Errorf("limit vocab: state = %q, want %q", st, StateLimited)
	}
	if st, _ := ClassifyPane(nil, "crunching beans\n", false, 0, host.AgentStatus{}); st == StateBusy {
		t.Errorf("nil pane read another adapter's vocabulary")
	}
}

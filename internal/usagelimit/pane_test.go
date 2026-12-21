package usagelimit

import (
	"regexp"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/harness"
)

func TestLimitRegexIsTheAlternationOfTheClassifierPhrases(t *testing.T) {
	re := regexp.MustCompile(LimitRegex())
	if len(limitPatterns) != len(limitPhrases) {
		t.Fatalf("%d patterns for %d phrases", len(limitPatterns), len(limitPhrases))
	}
	for _, msg := range []string{"You've reached your usage limit", "Claude USAGE LIMIT REACHED", "Youve hit your usage limit", "Your limit will reset at 3pm"} {
		if !re.MatchString(msg) {
			t.Errorf("%q not matched", msg)
		}
		if _, ok := Detect("", msg, Scope{}); !ok {
			t.Errorf("%q: Detect ok=%v", msg, ok)
		}
	}
	if re.MatchString("Approaching your usage limit") {
		t.Error("an approaching warning is not a limit")
	}
	if re.MatchString("the limit of the buffer") {
		t.Error("matched a bare limit")
	}
}

// Detect reads a kind's own phrases on top of the shared ones, for that kind only.
func TestDetectReadsTheKindsOwnPhrases(t *testing.T) {
	const quota = "Error: insufficient quota\n"
	if _, ok := Detect(harness.OpenCode, quota, Scope{}); !ok {
		t.Error("opencode quota text is not a limit for an opencode slot")
	}
	for _, kind := range []string{"", harness.Claude, harness.Codex} {
		if _, ok := Detect(kind, quota, Scope{}); ok {
			t.Errorf("opencode quota text is a limit for kind %q", kind)
		}
	}
}

// The herdr prefilter must let a kind's own limit text through, or the
// watcher's per-kind reading never sees it.
func TestLimitRegexIncludesKindPhrases(t *testing.T) {
	if !regexp.MustCompile(LimitRegex()).MatchString("Error: insufficient quota") {
		t.Error("LimitRegex drops opencode quota text")
	}
}

// A reply-marker block's gutter lines are dialog only when no indented
// paragraph of the same reply follows it: the paragraph proves the "⎿" output
// belongs to the reply, so the limit phrase under it is not a hit limit.
func TestDetectGutterBeforeIndentedParagraphIsReply(t *testing.T) {
	footer := "\n❯ \n  ⏵⏵ bypass permissions on\n"
	const phrase = "You've hit your usage limit"
	with := "● Update(x)\n  ⎿  " + phrase + "\n\n  The edit is done.\n" + footer
	if h, ok := Detect("", with, Scope{}); ok {
		t.Errorf("gutter line before a reply paragraph kept as dialog: %q", h.Dialog)
	}
	without := "● Update(x)\n  ⎿  " + phrase + "\n" + footer
	if h, ok := Detect("", without, Scope{}); !ok {
		t.Errorf("idle gutter line with no paragraph after it dropped: %q", h.Dialog)
	}
}

// The working flag is seeded from the status area under the input box's edge:
// a spinner or busy footer only there still marks the pane working, so "⎿"
// tool output quoting the phrase above the box is not a hit limit.
func TestDetectWorkingFromStatusAreaOnly(t *testing.T) {
	const phrase = "You've hit your usage limit"
	reply := "● Bash(grep limit poll.go)\n  ⎿  poll.go:417: " + phrase + "\n"
	box := "\n╭────╮\n│ ❯  │\n╰────╯\n"
	if h, ok := Detect("", reply+box+"✻ Running… (3s · esc to interrupt)\n", Scope{}); ok {
		t.Errorf("spinner below the box edge not read as working: %q", h.Dialog)
	}
	if h, ok := Detect("", reply+box+"  opus · ctx 40%\n", Scope{}); !ok {
		t.Errorf("idle pane dropped its gutter line: %q", h.Dialog)
	}
}

// A tag-opened span ends at its closing line (#2658): what follows the closing
// line is the session's own, however the worker's reply is marked, and a reply
// marker inside the span is the orchestrator's own text.
func TestDetectDropsARelayThroughItsClosingTag(t *testing.T) {
	open := harness.RelayOpen(27, 3)
	sig := "--- ROTA-SIG " + strings.Repeat("a", 64) + " ---"
	for name, tc := range map[string]struct {
		kind, pane, want string
	}{
		"bare": {"claude",
			open + "\nYou've hit your usage limit (quoted)\n" + harness.RelayClose + "\nAPI Error: 529 Overloaded\n",
			"API Error: 529 Overloaded"},
		"claude echo": {"claude",
			"❯ " + open + "\n  quoted usage limit text\n  " + harness.RelayClose + "\n\nAPI Error: 529 Overloaded\n",
			"\nAPI Error: 529 Overloaded"},
		"bullet inside the span is the orchestrator's": {"claude",
			"❯ " + open + "\n  • step one\n  ● step two, You've hit your usage limit\n  " + harness.RelayClose + "\nthe session's own line\n",
			"the session's own line"},
		"opencode gutter": {"opencode",
			"┃  " + open + "\n┃  quoted\n┃  " + harness.RelayClose + "\nreply text\n",
			"reply text"},
		"signed trailer is masked with the span": {"codex",
			"› " + open + "\n  body\n  " + harness.RelayClose + "\n  " + sig + "\nlimit banner outside\n",
			"limit banner outside"},
	} {
		if h, _ := Detect(tc.kind, tc.pane, Scope{}); h.Own != tc.want {
			t.Errorf("%s: Own = %q, want %q", name, h.Own, tc.want)
		}
	}
	// The earlier format has no end marker: the worker's reply ends the span.
	old := "--- ORCHESTRATOR (round 27) ---\n[relay 1]\nquoted\n● reply\nAPI Error\n"
	if h, _ := Detect("claude", old, Scope{}); h.Own != "● reply\nAPI Error" {
		t.Errorf("legacy header: Own = %q", h.Own)
	}
}

func TestDetect(t *testing.T) {
	const msg = "You've reached your usage limit · resets at 5pm"
	for _, tc := range []struct {
		name, pane string
		sc         Scope
		want       bool
		line       string
	}{
		{"bare phrase", msg + "\n", Scope{}, true, msg},
		{"approaching", "Approaching your usage limit\n", Scope{}, false, ""},
		{"echoed brief", "--- ORCHESTRATOR (round 24) ---\nThe session says: " + msg + "\n\n", Scope{}, false, ""},
		{"after reply marker", "--- ORCHESTRATOR (round 24) ---\nquote " + msg + "\n\n● working\n" + msg + "\n", Scope{}, true, msg},
		{"quoted in reply", "● Here is the change:\n\n  - old: \"" + msg + "\"\n\n❯ \n", Scope{}, false, ""},
		{"dialog below reply", "● done\n\n" + msg + "\n❯ \n", Scope{}, true, msg},
		{"answered before prompt", msg + "\ncontinue please\nidle\n", Scope{Prompt: "continue please"}, false, ""},
		{"prompt wrapped", msg + "\ncontinue\nplease\n" + msg + "\n", Scope{Prompt: "continue please"}, true, msg},
		{"scrolled out of tail", msg + "\n" + strings.Repeat("x\n", 30), Scope{TailLines: 25}, false, ""},
		{"inside tail", msg + "\n" + strings.Repeat("x\n", 10), Scope{TailLines: 25}, true, msg},
	} {
		h, ok := Detect("", tc.pane, tc.sc)
		if ok != tc.want || h.Line != tc.line {
			t.Errorf("%s: ok=%v line=%q, want %v %q", tc.name, ok, h.Line, tc.want, tc.line)
		}
	}
	h, ok := Detect("", "● done\n\nplain dialog\n❯ \n", Scope{})
	if ok || !strings.Contains(h.Dialog, "plain dialog") {
		t.Errorf("dialog not returned without a limit: ok=%v %q", ok, h.Dialog)
	}
}

type testPane struct{ v harness.PaneVocab }

func (testPane) Kind() string   { return "test" }
func (testPane) RawPaste() bool { return false }
func (testPane) PromptAcknowledgement() harness.PromptAcknowledgement {
	return harness.PromptAcknowledgement{}
}
func (p testPane) PaneVocab() harness.PaneVocab { return p.v }

func TestDetectPaneReadsAnUnregisteredAdapter(t *testing.T) {
	p := testPane{harness.PaneVocab{Limits: []string{`beans exhausted`}}}
	if _, ok := DetectPane(p, "beans exhausted\n", Scope{}); !ok {
		t.Error("adapter's own limit phrase not detected")
	}
	if _, ok := DetectPane(nil, "beans exhausted\n", Scope{}); ok {
		t.Error("nil pane detected another adapter's phrase")
	}
}

// Compare both the selected phrase and its byte span with a full regexp
// search. Pattern priority wins over an earlier match of a later phrase.
func TestLimitSearchMatchesFullScan(t *testing.T) {
	rules := RulesFor(harness.OpenCode)
	patterns := append(append([]*regexp.Regexp{}, limitPatterns...), rules.Limits...)
	for _, pre := range []string{"", "❯ \xff\n", "you said limit one, then ", "K\t", strings.Repeat("ordinary output\n", 100)} {
		for _, msg := range []string{
			"usage limit reached", "uſage limit reached", "USAGE LIMIT REACHED",
			"quota exceeded\nYou've hit your limit\nreached your usage limit",
			"Youve hit your usage limit", "YoU'Ve HiT YoUr LiMiT", "limit will reset at 2pm",
			"limit resets at 4pm", "limit resetting", "insufficient balance", "",
		} {
			text := pre + msg
			var want []int
			for _, re := range patterns {
				if want = re.FindStringIndex(text); want != nil {
					break
				}
			}
			start, end, ok := findLimit(rules, text)
			if ok != (want != nil) || ok && (start != want[0] || end != want[1]) {
				t.Errorf("prefix length %d, %q: (%d,%d,%t), want %v", len(pre), msg, start, end, ok, want)
			}
		}
	}
}

func TestLimitPrefixRequiresUnconditionalStart(t *testing.T) {
	for _, expr := range []string{`^abc`, `\babc`, `abc|xyz`, `(?:abc)?xyz`, `[a-z]bc`, `éclair`} {
		if got := limitPrefix(regexp.MustCompile(expr)); got != "" {
			t.Errorf("%q cannot safely start at %q", expr, got)
		}
	}
	if got := prefixStart("output YOU", limitPrefix(regexp.MustCompile("(?i)you'?ve"))); got != 7 {
		t.Errorf("did not skip plain output, offset %d", got)
	}
}

func TestDialogNormalizesLineBreaksAndKeepsInternalBlanks(t *testing.T) {
	for text, want := range map[string]string{
		"hello": "hello", "hello\n": "hello", "hello\n\n": "hello",
		"hello\n\n\n": "hello", "\nhello\nworld\n": "hello\nworld",
		"hello\n\nworld\n\n":      "hello\n\nworld",
		"hello\r\nworld\u2028end": "hello\nworld\nend",
		"hello\u0085world\n\n":    "hello\nworld",
		"hello\x85world\n\n":      "hello\x85world", // A lone 0x85 byte is invalid UTF-8.
	} {
		hit, _ := Detect(harness.Claude, text, Scope{})
		if hit.Dialog != want {
			t.Errorf("dialog for %q is %q, want %q", text, hit.Dialog, want)
		}
	}
}

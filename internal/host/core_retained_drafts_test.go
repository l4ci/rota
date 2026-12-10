package host

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/l4ci/rota/internal/harness"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type coreRetainedCapture struct{ Name, State, Plain, Paint string }
type coreRetainedFixture struct {
	Cols, Rows int
	Cases      []coreRetainedCapture
}

func loadCoreRetained(t *testing.T) coreRetainedFixture {
	t.Helper()
	b, e := os.ReadFile("testdata/core-retained-drafts.json")
	if e != nil {
		t.Fatal(e)
	}
	var fixture coreRetainedFixture
	if e = json.Unmarshal(b, &fixture); e != nil {
		t.Fatal(e)
	}
	return fixture
}
func (f coreRetainedFixture) capture(t *testing.T, name string) coreRetainedCapture {
	t.Helper()
	for _, c := range f.Cases {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("missing captured case %s", name)
	return coreRetainedCapture{}
}
func setCoreRetained(f *coreFake, fixture coreRetainedFixture, capture coreRetainedCapture) {
	f.cols, f.rows = fixture.Cols, fixture.Rows
	f.screen, f.styled, f.status = capture.Plain, capture.Paint, capture.State
}

// These are real retained-input captures, not a hand-written one-line prompt
// approximation. Native idle never authorizes pasting into a human composer.
func TestCoreRetainedDraftAdapterRefusesBeforeMutation(t *testing.T) {
	fixture := loadCoreRetained(t)
	for _, name := range []string{"leading-newline-draft", "trailing-glyph-draft", "leading-newline-cursor-on-first-row"} {
		t.Run(name, func(t *testing.T) {
			h, f := coreFixture(t)
			setCoreRetained(f, fixture, fixture.capture(t, "before"))
			handle := coreSpawn(t, h)
			draft := fixture.capture(t, name)
			setCoreRetained(f, fixture, draft)
			if f.status != "idle" {
				t.Fatal("retained draft must exercise positive native idle")
			}
			e := h.Send(context.Background(), "dana", handle, coreBrief(t, "--- ORCHESTRATOR ---\nsynthetic signed assignment\n--- ROTA-SIG "+strings.Repeat("f", 64)+" ---"))
			if !errors.Is(e, ErrDraftOnPrompt) {
				t.Errorf("real retained draft did not refuse input: %v", e)
			}
			if f.sends != 0 {
				t.Errorf("terminal.send mutated retained input %d times", f.sends)
			}
		})
	}
}
func TestCoreRetainedDraftPlainGuard(t *testing.T) {
	fixture := loadCoreRetained(t)
	for _, name := range []string{"leading-newline-draft", "trailing-glyph-draft"} {
		t.Run(name, func(t *testing.T) {
			if e := coreComposer(harness.Codex, fixture.capture(t, name).Plain); !errors.Is(e, ErrDraftOnPrompt) {
				t.Fatalf("plain retained composer accepted: %v", e)
			}
		})
	}
}
func TestCoreRetainedDraftStyledGuard(t *testing.T) {
	fixture := loadCoreRetained(t)
	for _, name := range []string{"leading-newline-draft", "trailing-glyph-draft", "leading-newline-cursor-on-first-row"} {
		t.Run(name, func(t *testing.T) {
			capture := fixture.capture(t, name)
			if e := coreStyledComposer(harness.Codex, []byte(capture.Paint), fixture.Cols, fixture.Rows, capture.Plain); !errors.Is(e, ErrDraftOnPrompt) {
				t.Fatalf("styled retained composer accepted: %v", e)
			}
		})
	}
}
func TestCoreRetainedCapturedEmptyAndBusyReadiness(t *testing.T) {
	fixture := loadCoreRetained(t)
	for _, name := range []string{"before", "leading-newline-cleared", "trailing-glyph-cleared"} {
		t.Run(name, func(t *testing.T) {
			capture := fixture.capture(t, name)
			if e := coreStyledComposer(harness.Codex, []byte(capture.Paint), fixture.Cols, fixture.Rows, capture.Plain); e != nil {
				t.Fatalf("actual empty/placeholder composer refused: %v", e)
			}
			h, f := coreFixture(t)
			setCoreRetained(f, fixture, capture)
			handle := coreSpawn(t, h)
			f.status = "working"
			f.styled = strings.ReplaceAll(strings.ReplaceAll(f.styled, "state=done:app=codex", "state=working:app=codex"), "state=idle:app=codex", "state=working:app=codex")
			e := h.Send(context.Background(), "dana", handle, coreBrief(t, "--- ORCHESTRATOR ---\n[relay 73]\nsynthetic busy relay\n--- ROTA-SIG "+strings.Repeat("e", 64)+" ---"))
			if !errors.Is(e, ErrSubmitted) || f.sends != 1 {
				t.Fatalf("empty busy composer could not accept a relay: sends=%d error=%v", f.sends, e)
			}
		})
	}
}

var (
	oscSeq    = regexp.MustCompile("\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")
	nonSGRCSI = regexp.MustCompile("\x1b\\[[0-9;?=!]*[A-HJ-ZabcdfghijklnpqrstuvwxyzH@`]")
)

// linearCapture is the shape tmux capture-pane -pJe and the herdr ANSI read
// return for a Core first paint: rows joined by newlines, SGR kept, cursor
// moves, modes and titles gone.
func linearCapture(paint string) string {
	s := oscSeq.ReplaceAllString(paint, "")
	s = nonSGRCSI.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\x18", "")
	return strings.ReplaceAll(s, "\r\n", "\n")
}

// Each host reads the retained-draft captures through the path it really
// uses: tmux and herdr send a styled linear capture, Orca a screen read. The
// verdict must match what Core gives for the same fixture.
func TestRetainedDraftsEveryHost(t *testing.T) {
	fixture := loadCoreRetained(t)
	file := filepath.Join(t.TempDir(), "p.md")
	os.WriteFile(file, []byte("sig\nthe last line of the brief\n"), 0o644)
	for name, draft := range map[string]bool{
		"before": false, "leading-newline-cleared": false, "trailing-glyph-cleared": false,
		"leading-newline-draft": true, "trailing-glyph-draft": true, "leading-newline-cursor-on-first-row": true,
	} {
		capture := linearCapture(fixture.capture(t, name).Paint)
		for _, hostName := range []Kind{Tmux, Herdr} {
			handle := map[Kind]string{Tmux: "rota:w1", Herdr: "w9:t7"}[hostName]
			err := New(hostName, deps(ghostPaneFake(capture, nil), herdrEnv, &clock{})).Send(bg, "w1", handle, file)
			if got := errors.Is(err, ErrDraftOnPrompt); got != draft {
				t.Errorf("%s/%s: refused = %v (%v), want %v", hostName, name, got, err, draft)
			}
		}
		f := newOrcaFake(t)
		f.screens = []string{capture}
		err := New(Orca, f.deps()).Send(bg, "ben", f.handle(t), file)
		if got := errors.Is(err, ErrDraftOnPrompt); got != draft {
			t.Errorf("orca/%s: refused = %v (%v), want %v", name, got, err, draft)
		}
	}
}

// A footer under an empty composer is on no background: it is not a draft.
func TestComposerClassFooterIsNotADraft(t *testing.T) {
	for _, pane := range []string{
		"› \n  ? for shortcuts · 70% context left\n\n",
		"› \x1b[48;2;65;69;76m \x1b[0m\n  ? for shortcuts\n\n",
	} {
		if got, text := composerClass(pane, ""); got != ComposerEmpty {
			t.Errorf("footer under an empty composer: class %d (%q) for %q", got, text, pane)
		}
	}
	draft := "›\n\x1b[48;2;65;69;76m  half a draft\x1b[0m\n\n  ? for shortcuts\n"
	if got, _ := composerClass(draft, ""); got != ComposerHumanDraft {
		t.Errorf("a draft on the composer background was missed: class %d", got)
	}
}

// A placeholder counts only under its own harness's marker.
func TestComposerRowDraftPlaceholderIsPerHarness(t *testing.T) {
	codex := "› Ask Codex to do anything"
	if got, _ := composerClass("› "+"\x1b[48;2;1;2;3m"+codex[4:]+"\x1b[0m", ""); got != ComposerEmpty {
		t.Errorf("codex placeholder under its own marker: class %d", got)
	}
	if got, _ := composerClass("❯\n\x1b[48;2;1;2;3m  Ask Codex to do anything\x1b[0m\n", ""); got != ComposerHumanDraft {
		t.Errorf("codex placeholder under a Claude marker must count as a draft: class %d", got)
	}
}

// The startup-notice rule is the same for every host's reading.
func TestComposerClassStartupNotice(t *testing.T) {
	notice := claudeNoticeScreen(t)
	if got, _ := composerClass(notice, ""); got != ComposerStartupNotice {
		t.Errorf("notice over empty prompt = %d", got)
	}
	if got, _ := composerClass(strings.Replace(notice, "❯ Try", "❯ half a draft\nTry", 1), ""); got != ComposerHumanDraft {
		t.Errorf("notice over a draft = %d", got)
	}
	if got, _ := composerClass("❯ ", ""); got != ComposerEmpty {
		t.Errorf("plain empty prompt = %d", got)
	}
}

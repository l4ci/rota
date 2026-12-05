package host

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

const claudeNotice = "Auto now compacts near 400k tokens · /autocompact to change\n"

// claudeNoticeScreen is the notice above a captured fresh session, whose prompt
// line holds Claude Code's dim `Try "..."` suggestion.
func claudeNoticeScreen(t *testing.T) string {
	t.Helper()
	return claudeNotice + readFixture(t, "claude-booted-2.1.289.txt")
}

// A one-time startup notice is not a dialog: the session may report blocked
// while it shows, and spawn must wait for the prompt instead of refusing.
func TestCoreClaudeSpawnToleratesStartupNotice(t *testing.T) {
	h, f := coreFixture(t)
	f.app, f.status, f.screen = "claude-code", "blocked", claudeNoticeScreen(t)
	if _, e := h.Spawn(context.Background(), SpawnOpts{Slot: "dana", Cwd: "/work", Launch: "claude", BootTimeout: 3}); e != nil {
		t.Fatalf("spawn refused a non-modal startup notice: %v", e)
	}
}

// The notice is accepted only once the prompt line is visible and empty: until
// then spawn keeps waiting, and it takes the prompt as soon as it appears.
func TestCoreClaudeSpawnWaitsForPromptUnderNotice(t *testing.T) {
	h, f := coreFixture(t)
	f.app, f.status, f.screen = "claude-code", "blocked", "Auto now compacts near 400k tokens · /autocompact to change\n"
	if _, e := h.Spawn(context.Background(), SpawnOpts{Slot: "dana", Cwd: "/work", Launch: "claude", BootTimeout: 2}); !errors.Is(e, ErrDialogOpen) {
		t.Fatalf("notice without a prompt line must not be ready: %v", e)
	}
	h, f = coreFixture(t)
	f.app, f.status, f.screen, f.screenAfter, f.screenAfterAt = "claude-code", "blocked", "Auto now compacts near 400k tokens\n", claudeNoticeScreen(t), 2
	if _, e := h.Spawn(context.Background(), SpawnOpts{Slot: "dana", Cwd: "/work", Launch: "claude", BootTimeout: 5}); e != nil {
		t.Fatalf("spawn must take the prompt once it shows: %v", e)
	}
	if f.slept < 2 {
		t.Fatalf("returned before the prompt appeared: slept=%d", f.slept)
	}
}

// An unrecognised or real dialog is still refused and nothing is typed.
func TestCoreClaudeSpawnStillRefusesRealDialog(t *testing.T) {
	picker, err := os.ReadFile("testdata/autocompact-picker-2.1.290.txt")
	if err != nil {
		t.Fatal(err)
	}
	booted := claudeNoticeScreen(t)
	prompt := "❯\u00a0Try \"refactor 28_config_set.sh\""
	if !strings.Contains(booted, prompt) {
		t.Fatal("capture no longer holds the suggestion these cases replace")
	}
	for name, screen := range map[string]string{
		"draft on the prompt":                 strings.Replace(booted, prompt, "❯ half a draft", 1),
		"option row above the suggestion":     " ❯ Yes\n   No\n" + booted,
		"dialog footer below the suggestion":  booted + " Enter to confirm · Esc to cancel\n",
		"no prompt marker":                    claudeNotice + "  ⏵⏵ bypass permissions on\n",
		"known picker":                        string(picker),
		"unknown dialog plus the banner":      "Auto now compacts near 400k tokens\n──────────────\n Something new\n\n ❯ Yes\n   No\n\n Enter to select · Esc to cancel\n",
		"unknown option rows plus the banner": "Auto now compacts near 400k tokens\n Something new\n ❯ Yes\n   No\n❯ \n",
		"unknown":                             "──────────────\n Something new\n\n ❯ Yes\n   No\n\n Enter to select · Esc to cancel\n",
	} {
		h, f := coreFixture(t)
		f.app, f.status, f.screen = "claude-code", "blocked", screen
		_, e := h.Spawn(context.Background(), SpawnOpts{Slot: "dana", Cwd: "/work", Launch: "claude", BootTimeout: 1})
		if !errors.Is(e, ErrDialogOpen) || f.sends != 0 {
			t.Fatalf("%s: err=%v sends=%d", name, e, f.sends)
		}
	}
}

// Dispatch spawns and then sends. A send under the notice that spawn tolerated
// must type the brief, forced because Core refuses a blocked session otherwise,
// with no precondition Core does not accept. A refusal from Core itself still
// reads as a dialog and leaves the send retryable.
func TestCoreClaudeSendAfterSpawnUnderStartupNotice(t *testing.T) {
	h, f := coreFixture(t)
	f.app, f.status, f.screen = "claude-code", "blocked", claudeNoticeScreen(t)
	s, e := h.Spawn(context.Background(), SpawnOpts{Slot: "dana", Cwd: "/work", Launch: "claude", BootTimeout: 3})
	if e != nil {
		t.Fatalf("spawn: %v", e)
	}
	p := coreBrief(t, "task")
	f.blocked = true
	if e = h.Send(context.Background(), "dana", s, p); !errors.Is(e, ErrDialogOpen) || f.sends != 0 {
		t.Fatalf("Core rejection: err=%v sends=%d", e, f.sends)
	}
	f.blocked = false
	if e = h.Send(context.Background(), "dana", s, p); !errors.Is(e, ErrSubmitted) {
		t.Fatalf("send under the notice: %v", e)
	}
	if f.sends != 1 || f.sendIf[0] != nil || f.sendForce[0] != true {
		t.Fatalf("sends=%d if=%v force=%v", f.sends, f.sendIf, f.sendForce)
	}
}

// Send reads history for delivery evidence. A banner that has scrolled off the
// visible screen does not excuse a blocked session.
func TestCoreClaudeSendIgnoresStartupNoticeInScrollback(t *testing.T) {
	h, f, s := claudeCoreSpawn(t)
	f.status, f.history, f.screen = "blocked", claudeNotice, readFixture(t, "claude-booted-2.1.289.txt")
	if e := h.Send(context.Background(), "dana", s, coreBrief(t, "task")); !errors.Is(e, ErrDialogOpen) || f.sendAttempts != 0 {
		t.Fatalf("err=%v attempts=%d", e, f.sendAttempts)
	}
}

// Only a banner that opens its own line counts: the phrase inside a longer line
// (a quote, scrollback, a message) is not the startup notice.
func TestIsStartupNoticeNeedsOwnLine(t *testing.T) {
	booted := readFixture(t, "claude-booted-2.1.289.txt")
	for name, c := range map[string]struct {
		pane string
		want bool
	}{
		"banner on its own line":    {claudeNotice + booted, true},
		"banner in a box":           {"│ " + claudeNotice + booted, true},
		"phrase in a longer line":   {"he said Auto now compacts near 400k tokens\n" + booted, false},
		"phrase ends a longer line": {"note: Auto now compacts near\n" + booted, false},
	} {
		if got := isStartupNotice(c.pane); got != c.want {
			t.Fatalf("%s: got %v want %v", name, got, c.want)
		}
	}
}

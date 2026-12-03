package host

import (
	"context"
	"errors"
	"os"
	"testing"
)

const claudeNoticeScreen = "Auto now compacts near 400k tokens · /autocompact to change\n\n╭────────────╮\n│ ❯ │\n╰────────────╯\n"

// A one-time startup notice is not a dialog: the session may report blocked
// while it shows, and spawn must wait for the prompt instead of refusing.
func TestCoreClaudeSpawnToleratesStartupNotice(t *testing.T) {
	h, f := coreFixture(t)
	f.app, f.status, f.screen = "claude-code", "blocked", claudeNoticeScreen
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
	f.app, f.status, f.screen, f.screenAfter, f.screenAfterAt = "claude-code", "blocked", "Auto now compacts near 400k tokens\n", claudeNoticeScreen, 2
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
	for name, screen := range map[string]string{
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

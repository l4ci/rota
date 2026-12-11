package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/proc"
)

// Exercise dispatch's resend path through the real tmux Host and its process
// boundary: lost Enters leave a paste chip that must not be pasted again.
func TestTmuxResendAfterLostEnter(t *testing.T) {
	pane, pastes, enters := "❯ ", 0, 0
	acceptEnter := false
	h := host.New(host.Tmux, host.Deps{
		Sleep: func(time.Duration) {},
		Run: func(_ context.Context, cmd proc.Cmd) (host.Result, error) {
			if cmd.Name != "tmux" {
				t.Fatalf("unexpected process: %s", cmd.Name)
			}
			switch cmd.Args[0] {
			case "capture-pane":
				return host.Result{Stdout: pane}, nil
			case "paste-buffer":
				pastes++
				pane = "❯ [Pasted text #1 +40 lines]"
			case "send-keys":
				if cmd.Args[len(cmd.Args)-1] != "C-m" {
					t.Fatalf("unexpected input: %v", cmd.Args)
				}
				enters++
				if acceptEnter {
					pane = "Working…\n❯ "
				}
			}
			return host.Result{}, nil
		},
	})
	e := Env{Getenv: func(string) string { return "" }}
	target := &dispatchTarget{h: h, handle: "rota:nia"}
	payload := strings.Repeat("brief line\n", 40) + "unique brief tail"
	if err := e.sendSigned(bg, target, "nia", payload, false); !errors.Is(err, host.ErrNotSubmitted) {
		t.Fatalf("lost Enter send = %v, want ErrNotSubmitted", err)
	}
	if enters != 4 {
		t.Fatalf("lost Enter nudges = %d, want 4", enters)
	}
	acceptEnter = true
	if err := e.sendSigned(bg, target, "nia", payload, true); err != nil {
		t.Fatalf("resend = %v", err)
	}
	if pastes != 1 {
		t.Fatalf("brief pasted %d times, want 1 across send and resend", pastes)
	}
	t.Logf("brief pastes across send and resend: %d; initial Enter nudges: 4", pastes)
}

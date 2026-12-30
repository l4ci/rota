package host

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTmuxSubmitPending(t *testing.T) {
	for _, tc := range []struct {
		name, pane string
		pending    bool
	}{
		{"tail", "❯ first line\nunique brief tail\n", true},
		{"wrapped tail", "› first line\nunique brief\ntail\n", true},
		{"paste chip", "❯ [Pasted text #1 +40 lines]\n", true},
		{"empty", "❯ ", false},
		{"human draft", "❯ please check this", false},
		{"scrollback", "❯ first line\nunique brief tail\nWorking…\n❯ ", false},
		{"chip in scrollback", "❯ [Pasted text #1]\nWorking…\n❯ ", false},
		{"no prompt", "unique brief tail", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "brief.md")
			if err := os.WriteFile(file, []byte("first line\nunique brief tail\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			pane := tc.pane
			f := &fake{handler: func(_ string, a []string) Result {
				checkTmuxTarget(t, a, "=rota:", "=rota:=nia")
				switch a[0] {
				case "capture-pane":
					return Result{Stdout: pane}
				case "show-options": // reads the recorded agent pane; none here
				case "send-keys":
					pane = "Working…\n❯ "
				default:
					t.Fatalf("resubmit must only read or press Enter: %v", a)
				}
				return Result{}
			}}
			h := New(Tmux, deps(f, nil, &clock{}))
			handled, err := h.Capabilities().Resubmitter.SubmitPending(bg, "nia", "rota:nia", file)
			if handled != tc.pending || err != nil {
				t.Fatalf("SubmitPending = %v, %v; want %v, nil", handled, err, tc.pending)
			}
			wantEnters := 0
			if tc.pending {
				wantEnters = 1
			}
			if got := f.count("tmux send-keys -t =rota:=nia C-m"); got != wantEnters {
				t.Fatalf("Enter count = %d, want %d", got, wantEnters)
			}
		})
	}
}

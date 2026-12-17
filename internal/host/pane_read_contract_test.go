package host

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestReadPaneEmptyHandleOnEveryPaneKind(t *testing.T) {
	for _, kind := range PaneKinds {
		t.Run(string(kind), func(t *testing.T) {
			f := &fake{handler: func(string, []string) Result {
				return Result{Stdout: "CALLER PANE"}
			}}
			h := New(kind, deps(f, nil, &clock{}))
			text, err := h.ReadPane(context.Background(), "ben", "", 40)
			if text != (PaneRead{}) || err != nil {
				t.Errorf("ReadPane = %q, %v; want empty text and nil error", text.Text, err)
			}
			if len(f.calls) != 0 {
				t.Errorf("empty handle must not read the caller's pane; ran %s", f.log())
			}
		})
	}
}

// One read, one error rule: a pane the backend proves gone reads as empty text
// plus ErrPaneGone, whichever backend carries the read (#3762).
func TestReadPaneGonePaneIsErrPaneGoneOnEveryBackend(t *testing.T) {
	cases := map[string]func(t *testing.T) (Host, string){
		"herdr": func(t *testing.T) (Host, string) {
			f := &fake{handler: func(string, []string) Result {
				return Result{ExitCode: 1, Stderr: herdrErr("agent_not_found")}
			}}
			return New(Herdr, deps(f, herdrEnv, &clock{})), "w9:t7"
		},
		"tmux": func(t *testing.T) (Host, string) {
			f := &fake{handler: func(string, []string) Result {
				return Result{ExitCode: 1, Stderr: "can't find window: w1"}
			}}
			return New(Tmux, deps(f, nil, &clock{})), "rota:w1"
		},
		"orca": func(t *testing.T) (Host, string) {
			f := newOrcaFake(t)
			f.readReply = `{"exited":true,"screen":""}`
			return New(Orca, f.deps()), f.handle(t)
		},
		"herdr-core": func(t *testing.T) (Host, string) {
			h, f := coreFixture(t)
			s := coreSpawn(t, h)
			f.missing = true
			return h, s
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			r, handle := mk(t)
			text, err := r.ReadPane(context.Background(), "ben", handle, 40)
			if text != (PaneRead{}) || !errors.Is(err, ErrPaneGone) {
				t.Errorf("ReadPane = %q, %v; want empty text and ErrPaneGone", text.Text, err)
			}
		})
	}
}

// The same window contract runs through each real adapter, faking only the
// external CLI/RPC boundary. Screen-only and unknown wrap sources say so.
func TestReadPaneWindowOnEveryBackend(t *testing.T) {
	const joined = "ROTA-DONE ben https://github.com/o/r/pull/5153\n› \n"
	cases := map[string]struct {
		make func(*testing.T) (Host, string)
		want PaneRead
	}{
		"tmux": {func(t *testing.T) (Host, string) {
			f := &fake{handler: func(_ string, args []string) Result {
				if !strings.Contains(strings.Join(args, " "), "-S -") {
					return Result{Stdout: "› \n"}
				}
				return Result{Stdout: "old\n" + joined}
			}}
			return New(Tmux, deps(f, nil, &clock{})), "rota:ben"
		}, PaneRead{Text: joined, Rows: 2, History: true, Unwrapped: true}},
		"herdr": {func(t *testing.T) (Host, string) {
			f := &fake{handler: func(_ string, args []string) Result {
				if strings.Contains(strings.Join(args, " "), "--source recent-unwrapped --lines 2") {
					return Result{Stdout: joined}
				}
				return Result{Stdout: "old\n" + joined}
			}}
			return New(Herdr, deps(f, herdrEnv, &clock{})), "w9:t7"
		}, PaneRead{Text: joined, Rows: 2, History: true, Unwrapped: true}},
		"herdr-core": {func(t *testing.T) (Host, string) {
			h, f := coreFixture(t)
			handle := coreSpawn(t, h)
			f.mu.Lock()
			f.cols = 43
			f.history = "old\n"
			f.screen = "ROTA-DONE ben https://github.com/o/r/pull/5\n153\n› \n"
			f.mu.Unlock()
			return h, handle
		}, PaneRead{Text: joined, Rows: 2, History: true}},
		"orca": {func(t *testing.T) (Host, string) {
			f := newOrcaFake(t)
			f.readReply = `{"screen":"old\nROTA-DONE ben https://github.com/o/r/pull/5\n153\n› \n"}`
			return New(Orca, f.deps()), f.handle(t)
		}, PaneRead{Text: "153\n› \n", Rows: 2}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h, handle := tc.make(t)
			got, err := h.ReadPane(context.Background(), "ben", handle, 2)
			if err != nil || got != tc.want {
				t.Fatalf("ReadPane(2)=%+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestReadPaneOrcaLogicalWindow(t *testing.T) {
	const screen = "old\nROTA-DONE ben issues:none\n› \n\n"
	for _, tc := range []struct {
		name   string
		screen string
		lines  int
		text   string
		rows   int
	}{
		{"final blank row", screen, 2, "› \n\n", 2},
		{"blank padding", "old\nROTA-DONE ben issues:none\n› \n\n\n", 2, "\n\n", 2},
		{"only blank rows", "\n\n\n", 2, "\n\n", 2},
		{"short capture", "prompt\n\n", 5, "prompt\n\n", 2},
		{"empty capture", "", 2, "", 0},
		{"zero limit", screen, 0, screen, 4},
		{"negative limit", screen, -2, screen, 4},
		{"unterminated tail", "old\nsecond\nlast", 2, "second\nlast", 2},
		{"terminated tail", "old\nsecond\nlast\n", 2, "second\nlast\n", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrcaFake(t)
			f.screens = []string{tc.screen}
			h := New(Orca, f.deps())
			got, err := h.ReadPane(context.Background(), "ben", f.handle(t), tc.lines)
			want := PaneRead{Text: tc.text, Rows: tc.rows}
			t.Logf("ReadPane(%d) = %q, Rows=%d, History=%t, Unwrapped=%t", tc.lines, got.Text, got.Rows, got.History, got.Unwrapped)
			if err != nil || got != want {
				t.Fatalf("ReadPane(%d)=%+v, %v; want %+v", tc.lines, got, err, want)
			}
			// Native-pane captures bypass ReadPane's metadata wrapper, so they
			// must apply the same window rule in the private read path.
			if text := h.Capabilities().PaneHost.CapturePane(context.Background(), "t1", tc.lines); text != tc.text {
				t.Fatalf("CapturePane(%d)=%q; want %q", tc.lines, text, tc.text)
			}
		})
	}
}

func TestReadPaneCorePreservesBoundaries(t *testing.T) {
	const done = "ROTA-DONE ben https://github.com/o/r/pull/5153"
	for name, tc := range map[string]struct {
		cols int
		text string
	}{
		"unknown columns": {0, "ROTA-DONE ben https://github.com/o/r/pull/5\n153\n"},
		"short row":       {50, done + "\nOther.\n"},
		"prompt":          {46, done + "\n❯\n"},
		"border":          {46, done + "\n───\n"},
		"reply":           {46, done + "\n●\n"},
		"sentinel":        {46, done + "\nROTA-DONE\n"},
	} {
		t.Run(name, func(t *testing.T) {
			h, f := coreFixture(t)
			handle := coreSpawn(t, h)
			f.mu.Lock()
			f.cols = tc.cols
			f.screen = tc.text
			f.mu.Unlock()
			got, err := h.ReadPane(context.Background(), "ben", handle, 60)
			if err != nil || got.Text != tc.text || got.Unwrapped {
				t.Fatalf("read=%+v, %v; want unchanged %q, unknown wraps", got, err, tc.text)
			}
		})
	}
}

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
		}, PaneRead{Text: "153\n› ", Rows: 2}},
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

package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/receipt"
	"github.com/l4ci/rota/internal/rotastatetest"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

func TestRoundWorkerFlagsBeforeReads(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		flags         []string
	}{
		{"model", `--model "a b" is not a valid model id (letters, digits, . _ : / @ -)`, []string{"--model", "a b"}},
		{"kind", "--kind must be one of claude, codex, opencode", []string{"--kind", "bogus"}},
		{"both", `--model "a b" is not a valid model id (letters, digits, . _ : / @ -)`, []string{"--kind", "bogus", "--model", "a b"}},
	} {
		for _, verb := range []string{"assign", "switch", "transfer"} {
			for _, state := range []string{"healthy", "unreadable"} {
				t.Run(verb+"/"+tc.name+"/"+state, func(t *testing.T) {
					f := newScopeFx(t, "warn", "")
					if state == "unreadable" {
						// Neither lease nor registry can be decoded.
						write(t, filepath.Join(f.root, ".rota", "workers.json"), "{")
						cd, err := rotastatetest.CommonDir(f.root)
						if err != nil {
							t.Fatal(err)
						}
						write(t, filepath.Join(cd, "rota", roundlease.FileName), "{")
					}
					reads := 0
					// The regression's old unavailable error drops data; assert its
					// usage behavior here instead of the package-wide tripwire.
					f.deps.DroppedData = nil
					f.deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(context.Context, proc.Cmd) (proc.Result, error) {
						reads++
						return proc.Result{ExitCode: 1, Stderr: "offline probe"}, nil
					}, func(n string) (string, error) { return "/fake/" + n, nil })}
					args := []string{"round", verb}
					switch verb {
					case "assign":
						args = append(args, "2", "--agent", "dana")
					case "switch":
						args = append(args, "ben")
					case "transfer":
						args = append(args, "1", "--to", "dana")
					}
					args = append(args, tc.flags...)
					// Repeating a typo must not warn about interrupted remote work.
					for range 2 {
						code, _, stderr := rotaInWith(t, f.deps, f.root, args...)
						_, pending, err := receipt.New(f.root).Pending("round "+verb, callTarget(&Ctx{}, args[2:3]))
						if err != nil {
							t.Fatal(err)
						}
						t.Logf("exit=%d tracker reads=%d pending receipt=%v", code, reads, pending)
						if code != 2 || strings.TrimSpace(stderr) != "rota round "+verb+": "+tc.message || reads != 0 || pending {
							t.Errorf("want flag usage error before reads and no pending receipt, got exit %d, forge reads %d, pending %v: %s", code, reads, pending, stderr)
						}
					}
				})
			}
		}
	}
}

func TestRoundAssignArgumentCountBeforeWorkerFlags(t *testing.T) {
	for _, ids := range [][]string{nil, {"1", "2"}} {
		t.Run(strings.Join(ids, ","), func(t *testing.T) {
			f := newScopeFx(t, "warn", "")
			args := append([]string{"round", "assign", "--kind", "bogus", "--model", "a b"}, ids...)
			code, _, stderr := rotaInWith(t, f.deps, f.root, args...)
			if code != 2 || strings.TrimSpace(stderr) != "rota round assign: round assign takes one item ID" {
				t.Fatalf("want positional usage error first, got exit %d: %s", code, stderr)
			}
		})
	}
}

func TestRoundTransferWorkerFlagsRefuseLikeAssign(t *testing.T) {
	for _, tc := range []struct {
		name, cfg, flag, value, message string
		code                            int
	}{
		{"unusable model", `,"commands":{"claude":"mywrap --dangerously-skip-permissions"},"tiers":{"claude":{"heavy":"task-model"}}`, "--model", "task-model", "--model task-model cannot apply: round.commands.claude has no {model} placeholder", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newScopeFx(t, "warn", tc.cfg)
			for _, verb := range []string{"assign", "transfer"} {
				id, target := "2", "--agent"
				if verb == "transfer" {
					id, target = "1", "--to"
				}
				code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", verb, id, target, "dana", "--holder-pid", "4242", tc.flag, tc.value)
				if code != tc.code || !strings.Contains(out+errOut, tc.message) {
					t.Fatalf("%s: want exit %d naming %q, got %d %s %s", verb, tc.code, tc.message, code, out, errOut)
				}
				reg := worker.LoadRegistryTolerant(f.root)
				if reg.Slot("ben").HeldID() != "1" || reg.Slot("dana").HeldID() != "" {
					t.Fatal("refusal changed the slot assignments")
				}
			}
		})
	}
}

func TestRoundTransferWorkerFlagsHelp(t *testing.T) {
	code, out, errOut := rotaIn(t, t.TempDir(), "round", "transfer", "--help")
	if code != 0 || !strings.Contains(out+errOut, "--kind") || !strings.Contains(out+errOut, "--model") {
		t.Fatalf("help: %d %s %s", code, out, errOut)
	}
	for _, chain := range []string{
		"default the issue's harness: label, then round.harnesses, then slot kind, else claude",
		"default the issue's model: label, then the tier map, then the harness default",
	} {
		if !strings.Contains(out+errOut, chain) {
			t.Errorf("help omits default chain %q: %s %s", chain, out, errOut)
		}
	}
}

func TestRoundTransferHumanRefusesWorkerFlags(t *testing.T) {
	for _, flags := range [][]string{
		{"--kind", "codex"},
		{"--model", "task-model"},
		{"--kind", "codex", "--model", "task-model"},
		{"--kind", ""},
		{"--model", ""},
	} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			f := newScopeFx(t, "warn", "")
			args := append([]string{"--json", "round", "transfer", "1", "--to", "human", "--holder-pid", "4242"}, flags...)
			code, out, errOut := rotaInWith(t, f.deps, f.root, args...)
			if code != 2 || !strings.Contains(out+errOut, "--kind and --model require --to <slot>, not --to human") {
				t.Fatalf("want usage refusal for worker flags with human target, got %d %s %s", code, out, errOut)
			}
			reg := worker.LoadRegistryTolerant(f.root)
			if reg.Slot("ben").HeldID() != "1" || reg.Slot("dana").HeldID() != "" {
				t.Fatal("refusal changed the slot assignments")
			}
		})
	}
}

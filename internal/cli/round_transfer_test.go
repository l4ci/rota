package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/rotastatetest"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

func TestRoundWorkerFlagUsageParity(t *testing.T) {
	for _, tc := range []struct{ flag, value, message string }{
		{"--model", "a b", `--model "a b" is not a valid model id (letters, digits, . _ : / @ -)`},
		{"--kind", "bogus", "--kind must be one of claude, codex, opencode"},
	} {
		for _, verb := range []string{"assign", "switch", "transfer"} {
			t.Run(verb+tc.flag, func(t *testing.T) {
				f := newScopeFx(t, "warn", "")
				args := []string{"round", verb}
				switch verb {
				case "assign":
					args = append(args, "2", "--agent", "dana")
				case "switch":
					args = append(args, "ben")
				case "transfer":
					args = append(args, "1", "--to", "dana")
				}
				args = append(args, "--holder-pid", "4242", tc.flag, tc.value)
				code, _, stderr := rotaInWith(t, f.deps, f.root, args...)
				if code != 2 || strings.TrimSpace(stderr) != "rota round "+verb+": "+tc.message {
					t.Fatalf("want exit 2 and %q, got %d: %s", tc.message, code, stderr)
				}
			})
		}
	}
}

func TestRoundTransferBadWorkerFlagsBeforeReads(t *testing.T) {
	for _, flags := range [][]string{{"--model", "a b"}, {"--kind", "bogus"}} {
		t.Run(flags[0], func(t *testing.T) {
			f := newScopeFx(t, "warn", "")
			// No lease or registry can be decoded; count any forge access.
			write(t, filepath.Join(f.root, ".rota", "workers.json"), "{")
			cd, err := rotastatetest.CommonDir(f.root)
			if err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(cd, "rota", roundlease.FileName), "{")
			reads := 0
			f.deps.TrackerOptions = []tracker.Option{tracker.WithExec(func(context.Context, proc.Cmd) (proc.Result, error) {
				reads++
				return proc.Result{Stdout: `{"number":1,"title":"Holder","body":"","labels":[],"state":"OPEN"}`}, nil
			}, func(n string) (string, error) { return "/fake/" + n, nil })}
			args := append([]string{"round", "transfer", "1", "--to", "dana"}, flags...)
			code, _, stderr := rotaInWith(t, f.deps, f.root, args...)
			if code != 2 || !strings.Contains(stderr, flags[0]) || reads != 0 {
				t.Fatalf("want flag usage error before reads, got exit %d, forge reads %d: %s", code, reads, stderr)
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

package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

type architectureForge struct{ returnForge }

func (f architectureForge) List(ctx context.Context, fl tracker.ListFilter) ([]tracker.Issue, error) {
	issues, err := f.Fake.List(ctx, fl)
	var out []tracker.Issue
	for _, is := range issues {
		matches := true
		for _, label := range fl.Labels {
			matches = matches && tracker.HasLabel(f, is.Labels, label)
		}
		if matches {
			out = append(out, is)
		}
	}
	return out, err
}

type architectureHost struct {
	cliHost
	sends int
}

func (h *architectureHost) Send(ctx context.Context, slot, handle, file string) error {
	h.sends++
	if h.sends == 2 {
		return fmt.Errorf("second dispatch failed: %w", host.ErrNotSubmitted)
	}
	return h.cliHost.Send(ctx, slot, handle, file)
}

func TestRoundArchitectureKeepsResultsOnSecondAssignFailure(t *testing.T) {
	f := newScopeFx(t, "warn", `,"architectureEvery":1,"architectureAreas":["cli","worker"]`)
	benWT := filepath.Join(t.TempDir(), "ben")
	gittest.Run(t, f.root, "worktree", "add", "-q", "-b", "park/ben", benWT)
	danaWT := worker.LoadRegistryTolerant(f.root).Slot("dana").Worktree()
	write(t, filepath.Join(f.root, ".rota", "workers.json"), fmt.Sprintf(
		`{"architectureReview":{"at":"2020-01-01T00:00:00Z"},"slots":[{"name":"ben","branch":"park/ben","base":"feat/x","worktree":%q},{"name":"dana","branch":"park/dana","base":"feat/x","worktree":%q}]}`, benWT, danaWT))
	fake := &trackertest.Fake{Issues: []tracker.Issue{{Key: tracker.NumKey(1), Title: "Done", State: "closed", ClosedAt: "2026-01-01T00:00:00Z"}}}
	f.deps.NewTracker = func(context.Context, string, any) (backlog.Tracker, error) { return fake, nil }
	build := f.deps.RoundEnv
	f.deps.RoundEnv = func(ctx context.Context, root string, o RoundOpts) round.Env {
		e := build(ctx, root, o)
		e.Forge = architectureForge{returnForge{fake}}
		return e
	}
	h := &architectureHost{cliHost: cliHost{inSession: true}}
	f.deps.Host = func(host.Kind) host.Host { return h }
	useHost(f.deps, h)

	code, out, stderr := rotaInWith(t, f.deps, f.root, "--json", "round", "architecture", "--holder-pid", "4242")
	if code != ExitUnavailable || !strings.Contains(stderr, "second dispatch failed") {
		t.Fatalf("exit %d, want dispatch failure: %s %s", code, out, stderr)
	}
	if h.sends != 2 || len(fake.Issues) != 3 {
		t.Fatalf("want two minted reviews and two dispatch attempts: sends=%d issues=%+v", h.sends, fake.Issues)
	}
	d := data(t, out)
	minted, _ := d["minted"].([]any)
	assigned, _ := d["assigned"].([]any)
	t.Logf("created reviews=%d, dispatch attempts=%d, reported minted=%d, reported assigned=%d", len(fake.Issues)-1, h.sends, len(minted), len(assigned))
	if !reflect.DeepEqual(d["minted"], []any{"2", "3"}) || d["changed"] != true {
		t.Errorf("lost minted reviews or changed flag: %s", out)
	}
	if len(assigned) != 1 {
		t.Fatalf("want first successful assignment: %s", out)
	}
	first := assigned[0].(map[string]any)
	if first["id"] != "2" || first["agent"] != "ben" || first["branch"] != "ben/2-arch-cli-architecture-review" {
		t.Errorf("first assignment = %v", first)
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.HeldID() != "2" || s.Branch() != first["branch"] {
		t.Errorf("successful assignment does not match registry: %v", s)
	}
	if d["blockedBy"] != "dispatch" {
		t.Errorf("lost dispatch error data: %s", out)
	}
}

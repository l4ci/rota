package worker

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/landfreeze"
	"github.com/l4ci/rota/internal/landing"
)

func TestUpdateFreeze(t *testing.T) {
	t.Run("set creates the record from nothing", func(t *testing.T) {
		w := newWorld(t, "")
		e := w.env(false).WithDefaults()
		p, _ := landfreeze.Path(bg, e.Git, w.dir)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		err := e.freezeLandedFailure(bg, w.dir, "main", []string{"#7"}, []string{"vet"})
		if err != nil {
			t.Fatal(err)
		}
		r, err := landfreeze.Load(bg, e.Git, w.dir)
		if err != nil || r == nil || !r.Active || len(r.PRs) != 1 || r.Checks[0] != "vet" {
			t.Fatalf("freeze not saved: %+v %v", r, err)
		}
	})
	t.Run("clear persists through the same helper", func(t *testing.T) {
		w, p := frozenWorld(t)
		e := w.env(false).WithDefaults()
		if err := e.clearVerifiedFreeze(bg, w.dir, "main"); err != nil {
			t.Fatal(err)
		}
		r, err := landfreeze.Read(p)
		if err != nil || r.Active || r.Reason != "verified repair landing" {
			t.Fatalf("clear not saved: %+v %v", r, err)
		}
	})
	t.Run("unreadable record is handed to fn and never overwritten on error", func(t *testing.T) {
		w, p := frozenWorld(t)
		if err := os.WriteFile(p, []byte(`{"active":true`), 0644); err != nil {
			t.Fatal(err)
		}
		e := w.env(false).WithDefaults()
		if err := e.freezeLandedFailure(bg, w.dir, "main", []string{"#7"}, nil); err == nil {
			t.Fatal("unreadable record must fail the freeze")
		}
		if err := e.clearVerifiedFreeze(bg, w.dir, "main"); err == nil {
			t.Fatal("unreadable record must fail the clear")
		}
		if err := e.clearLandedFreeze(bg, w.dir, "main", landing.Evidence{Tier: landing.FullTier, FullPassed: true}); err == nil {
			t.Fatal("unreadable record must fail the landing clear")
		}
		if err := e.endBaseOverride(bg, w.dir, "main"); err == nil {
			t.Fatal("unreadable record must fail override expiry")
		}
		var seen error
		stop := errors.New("stop")
		err := e.updateFreeze(bg, w.dir, func(r *landfreeze.Record, readErr error) (*landfreeze.Record, error) {
			seen = readErr
			return nil, stop
		})
		if !errors.Is(err, stop) || seen == nil {
			t.Fatalf("fn must see the read error: err=%v seen=%v", err, seen)
		}
		if b, _ := os.ReadFile(p); string(b) != `{"active":true` {
			t.Fatalf("record rewritten: %s", b)
		}
	})
}

type freezeExample struct {
	name         string
	record       *landfreeze.Record
	base         string
	verification freezeVerification
	evidence     landing.Evidence
	want         freezeTransitionAction
}

// Named examples can be reused by a comparison harness without a repository.
func automaticFreezeExamples() []freezeExample {
	active := &landfreeze.Record{Base: "main", Active: true}
	override := &landfreeze.Record{Base: "main", BaseCheckOverride: true}
	both := &landfreeze.Record{Base: "main", Active: true, BaseCheckOverride: true}
	full := landing.Evidence{Tier: landing.FullTier, FullPassed: true}
	reduced := landing.Evidence{Tier: "test.small", FullPassed: true}
	e2e := landing.Evidence{Tier: landing.FullTier, E2EPassed: true}
	return []freezeExample{
		{"absent", nil, "main", freezeVerified, full, freezeKeep},
		{"unrelated", both, "other", freezeVerified, full, freezeKeep},
		{"inactive", &landfreeze.Record{Base: "main"}, "main", freezeVerified, full, freezeKeep},
		{"verified active", active, "main", freezeVerified, landing.Evidence{}, freezeMarkCleared},
		{"reused override", override, "main", freezeVerified, landing.Evidence{}, freezeMarkCleared},
		{"exclusions active", active, "main", freezeOverrideOnly, landing.Evidence{}, freezeKeep},
		{"exclusions override", override, "main", freezeOverrideOnly, landing.Evidence{}, freezeEndOverride},
		{"exclusions active override", both, "main", freezeOverrideOnly, full, freezeKeep},
		{"no evidence", active, "main", freezeLanding, landing.Evidence{}, freezeKeep},
		{"reduced active", active, "main", freezeLanding, reduced, freezeMarkCleared},
		{"reduced override", override, "main", freezeLanding, reduced, freezeKeep},
		{"e2e active", active, "main", freezeLanding, e2e, freezeMarkCleared},
		{"e2e override", override, "main", freezeLanding, e2e, freezeKeep},
		{"full override", override, "main", freezeLanding, full, freezeMarkCleared},
		{"full active override", both, "main", freezeLanding, full, freezeMarkCleared},
		{"CI full override", override, "main", freezeLanding, landing.Evidence{Tier: landing.FullTier, FullPassed: true, CI: true}, freezeMarkCleared},
		{"unknown source", both, "main", 0, full, freezeKeep},
	}
}

func TestAutomaticFreezeTransition(t *testing.T) {
	for _, c := range automaticFreezeExamples() {
		t.Run(c.name, func(t *testing.T) {
			var before *landfreeze.Record
			if c.record != nil {
				snapshot := *c.record
				before = &snapshot
			}
			if got := automaticFreezeTransition(c.record, c.base, c.verification, c.evidence); got != c.want {
				t.Fatalf("automaticFreezeTransition(%+v, %q, %v, %+v) = %v, want %v", c.record, c.base, c.verification, c.evidence, got, c.want)
			}
			if !reflect.DeepEqual(before, c.record) {
				t.Fatalf("policy mutated input: before=%+v after=%+v", before, c.record)
			}
		})
	}
}

func TestAutomaticFreezeOverridePreservesAudit(t *testing.T) {
	w, p := frozenWorld(t)
	e := w.env(false).WithDefaults()
	before := &landfreeze.Record{
		Base: "main", SHA: strings.Repeat("a", 40), BaseCheckOverride: true,
		PRs: []string{"#7"}, Checks: []string{"full"}, RepairIssue: "7", RepairPR: "8",
		CreatedAt: "2026-01-01T00:00:00Z", ClearedBy: "previous@example.com",
		ClearedSHA: strings.Repeat("b", 40), ClearedAt: "2026-01-02T00:00:00Z", Reason: "accepted failure",
	}
	if err := landfreeze.Save(p, before); err != nil {
		t.Fatal(err)
	}
	if err := e.endBaseOverride(bg, w.dir, "main"); err != nil {
		t.Fatal(err)
	}
	want := *before
	want.BaseCheckOverride = false
	got, err := landfreeze.Read(p)
	if err != nil || !reflect.DeepEqual(got, &want) {
		t.Fatalf("saved freeze=%+v err=%v, want %+v", got, err, want)
	}
}

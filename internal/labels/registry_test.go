package labels

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestOnHoldSyncDefinition(t *testing.T) {
	for _, change := range Diff(Resolve(nil), nil, nil, true, nil) {
		if change.Label.Name == "on-hold" {
			if change.Kind != Missing || change.Label.Description == "" || change.Label.Color == "" {
				t.Fatalf("hold sync metadata: %+v", change)
			}
			return
		}
	}
	t.Fatal("sync does not create on-hold")
}

func TestResolveOverridesAndOpenPrefixes(t *testing.T) {
	defaults := Resolve(nil)
	settings := map[string]string{}
	for _, d := range definitions() {
		if d.ConfigKey != "" {
			settings[d.ConfigKey] = d.Name
		}
	}
	settings["issues.labels.inProgress"] = "doing"
	settings["issues.labels.priorityPrefix"] = "priority/"
	settings["issues.labels.sizePrefix"] = "effort/"
	settings["issues.labels.needsHuman"] = ""
	entries := Resolve(func(k string) string { return settings[k] })
	for _, name := range []string{"doing", "priority/0", "priority/3", "effort/Major", "claimed:dana@main", "model:custom", "machine:mac"} {
		l, ok := Find(entries, name, nil)
		if !ok || l.Description == "" || l.Color == "" {
			t.Errorf("%s has no resolved metadata: %+v", name, l)
		}
	}
	for _, name := range []string{InProgress, "p0", "size:Major", NeedsHuman, ClaimPrefix, "harness:unknown", LegacySupport} {
		if _, ok := Find(entries, name, nil); ok {
			t.Errorf("unexpected recognized label %q", name)
		}
	}
	for _, e := range defaults {
		if e.Description == "" || e.Sets == "" || e.Reads == "" || e.Removed == "" || e.Group == "" {
			t.Errorf("incomplete entry %+v", e)
		}
	}
	page := ReferencePage(entries)
	if !strings.Contains(page, "`doing`") || !strings.Contains(page, "`effort/Major`") || strings.Contains(page, "| `in-progress` |") {
		t.Fatal("reference page ignored effective names")
	}
}

func TestDiffBucketsAndExtras(t *testing.T) {
	entries := WithExtras(Resolve(nil), map[string]string{"area:cli": "Command-line behavior."})
	used := map[string]bool{"claimed:active@main": true}
	have := []Label{
		{Name: NeedsReview, Description: "old", Color: "ffffff"},
		{Name: "claimed:active@main"}, {Name: "claimed:gone@main"},
		{Name: "bug"}, {Name: "enhancement"}, {Name: "documentation"},
		{Name: LegacySupport}, {Name: "unrelated"},
		{Name: "area:cli", Description: "Command-line behavior.", Color: "#C5DEF5"},
	}
	changes := Diff(entries, have, used, true, nil)
	want := map[string]string{NeedsReview: Metadata, "claimed:active@main": Metadata, "claimed:gone@main": UnusedClaim, "bug": DefaultOverlap, "enhancement": DefaultOverlap, "documentation": DefaultOverlap, LegacySupport: Unknown, "unrelated": Unknown, InProgress: Missing}
	for _, c := range changes {
		if c.Label.Name == "area:cli" {
			t.Error("declared extra incorrectly reported")
		}
		if k, ok := want[c.Label.Name]; ok {
			if c.Kind != k {
				t.Errorf("%s: %s want %s", c.Label.Name, c.Kind, k)
			}
			delete(want, c.Label.Name)
		}
		if c.Kind == Missing && strings.HasSuffix(c.Label.Name, ":") {
			t.Errorf("open prefix materialized: %+v", c)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing findings: %v", want)
	}
	for _, c := range Diff(entries, have, used, false, nil) {
		if c.Kind == Metadata {
			t.Error("name-only tracker compared metadata")
		}
	}
	// A second sync after repairing writable findings has no writable drift.
	byName := map[string]Label{}
	for _, l := range have {
		byName[l.Name] = l
	}
	for _, c := range changes {
		if c.Kind == Missing || c.Kind == Metadata {
			byName[c.Label.Name] = c.Label
		}
	}
	var repaired []Label
	for _, l := range byName {
		repaired = append(repaired, l)
	}
	for _, c := range Diff(entries, repaired, used, true, nil) {
		if c.Kind == Missing || c.Kind == Metadata {
			t.Errorf("repair not idempotent: %+v", c)
		}
	}
}

// rota:tree-scan
func TestReferencePageIsCurrent(t *testing.T) {
	got, err := os.ReadFile("../../docs/reference/labels.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != ReferencePage(Resolve(nil)) {
		t.Fatal("docs/reference/labels.md is stale; run go generate ./internal/labels")
	}
}

func TestMilestoneMergeLabelRegistry(t *testing.T) {
	entries := Resolve(nil)
	label, ok := Find(entries, "on-milestone/M01", nil)
	if !ok || label.Description == "" || label.Color != "0052cc" {
		t.Fatalf("milestone merge label is absent or undescribed: %+v, %v", label, ok)
	}
	for _, change := range Diff(entries, []Label{{Name: "on-milestone/M01"}}, nil, true, nil) {
		if change.Label.Name == "on-milestone/M01" && change.Kind != Metadata {
			t.Fatalf("milestone merge label classified as %s", change.Kind)
		}
		if change.Kind == Missing && strings.HasPrefix(change.Label.Name, "on-milestone/") {
			t.Fatalf("open milestone prefix materialized: %+v", change)
		}
	}
	found := false
	for _, e := range entries {
		if e.Name == "on-milestone/" {
			found = e.Prefix && strings.Contains(e.Removed, "release") && strings.Contains(e.Sets, "merge gate") && strings.Contains(e.Sets, "ship pr-merge")
		}
	}
	if !found {
		t.Fatal("milestone prefix lifecycle is not registered")
	}
}

func TestClosedDropResolvesFromTheRegistry(t *testing.T) {
	want := []string{InProgress, NeedsReview, ChangesRequested, Blocked, NeedsHuman}
	if got := ClosedDrop(nil); !slices.Equal(got, want) {
		t.Fatalf("ClosedDrop(nil) = %v, want %v", got, want)
	}
	renamed := ClosedDrop(func(key string) string {
		if key == "issues.labels.needsReview" {
			return "in-review"
		}
		if key != "issues.labels.inProgress" {
			return ""
		}
		return InProgress
	})
	if !slices.Equal(renamed, []string{InProgress, "in-review"}) {
		t.Fatalf("renamed/disabled = %v", renamed)
	}
}

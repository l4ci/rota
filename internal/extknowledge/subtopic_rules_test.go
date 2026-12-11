package extknowledge

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// add and split share one subtopic-name rule: the same names are accepted and
// refused, with the same error class.
func TestSubtopicNameRuleIsSharedByAddAndSplit(t *testing.T) {
	cases := []struct {
		name string
		ok   bool
	}{
		{"Lobby", true},
		{"C++ (interop)", true},
		{"Ünicode topics", true},
		{"Tips[1]", false},
		{"A[B", false},
		{"A]B", false},
		{"A\nB", false},
		{"README", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, addErr := splitFixture(t, "").clone().Add(context.Background(), AddIn{Topic: "Godot: " + tc.name, Title: "Ready check", Body: "all peers.", Date: "2026-10-25"})
			plan := &SplitPlan{Subtopics: []SplitSubtopic{{Name: tc.name, Titles: []string{"Signals"}}}}
			_, _, splitErr := flatGodotFixture(t, "").clone().Split(context.Background(), SplitIn{Topic: "Godot", Plan: plan})
			if (addErr == nil) != tc.ok || (splitErr == nil) != tc.ok {
				t.Fatalf("want accepted=%v; add err = %v, split err = %v", tc.ok, addErr, splitErr)
			}
			if !tc.ok && !strings.Contains(tc.name, "\n") && (!errors.Is(addErr, ErrUsage) || !errors.Is(splitErr, ErrUsage)) {
				t.Fatalf("want ErrUsage from both; add err = %v, split err = %v", addErr, splitErr)
			}
		})
	}
}

// A calendar-impossible date is one error class on add and on amend.
func TestBadDateIsOneErrorClassOnAddAndAmend(t *testing.T) {
	f := editFixture(t, "")
	ctx := context.Background()
	_, addErr := f.clone().Add(ctx, AddIn{Topic: "Go", Title: "t", Body: "b", Date: "2026-02-30"})
	_, amendErr := f.clone().Amend(ctx, AmendIn{Topic: "Go", Fragment: "Legacy", Date: "2026-02-30"})
	if !errors.Is(addErr, ErrContent) || !errors.Is(amendErr, ErrContent) {
		t.Fatalf("want ErrContent from both; add err = %v, amend err = %v", addErr, amendErr)
	}
}

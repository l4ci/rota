package pushhook

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
)

func TestCheckPushUpdates(t *testing.T) {
	a, b, z := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("0", 40)
	for _, tc := range []struct {
		name, ref, local, old string
		code                  int
		err                   error
		allowed               bool
	}{
		{name: "new non-own", ref: "refs/heads/other", local: a, old: z, allowed: true},
		{name: "fast-forward non-own", ref: "refs/heads/other", local: a, old: b, allowed: true},
		{name: "rewrite non-own", ref: "refs/heads/other", local: a, old: b, code: 1},
		{name: "unreadable ancestry", ref: "refs/heads/other", local: a, old: b, code: 128},
		{name: "cannot run git", ref: "refs/heads/other", local: a, old: b, err: errors.New("git failed")},
		{name: "own force", ref: "refs/heads/kit/task", local: a, old: b, code: 1, allowed: true},
		{name: "own delete", ref: "refs/heads/kit/task", local: z, old: b, allowed: true},
		{name: "non-own delete", ref: "refs/heads/other", local: z, old: b},
		{name: "own name as tag", ref: "refs/tags/kit/task", local: a, old: b, code: 1},
		{name: "conventional base", ref: "refs/heads/main", local: a, old: z},
		{name: "master base", ref: "refs/heads/master", local: a, old: z},
		{name: "configured base", ref: "refs/heads/trunk", local: a, old: z},
		{name: "milestone base", ref: "refs/heads/on-milestone/M1", local: a, old: z},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(context.Context, string, ...string) (git.Result, error) {
				return git.Result{ExitCode: tc.code}, tc.err
			}
			row := "refs/heads/source " + tc.local + " " + tc.ref + " " + tc.old + "\n"
			err := Check(context.Background(), run, "worker", "kit/task", []string{"trunk", "on-milestone/M1"}, strings.NewReader(row))
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed=%v: %v", tc.allowed, err)
			}
		})
	}
	for _, bad := range []string{"bad\n", "local bad refs/heads/other " + a + "\n", "local " + a + " other " + b + "\n"} {
		if err := Check(context.Background(), nil, "worker", "kit/task", nil, strings.NewReader(bad)); err == nil {
			t.Fatalf("accepted malformed row %q", bad)
		}
	}
	// An own-branch row cannot hide a later base update in the same push.
	rows := "source " + a + " refs/heads/kit/task " + z + "\nsource " + a + " refs/heads/main " + z + "\n"
	if err := Check(context.Background(), nil, "worker", "kit/task", nil, strings.NewReader(rows)); err == nil {
		t.Fatal("accepted base update after own branch")
	}
}

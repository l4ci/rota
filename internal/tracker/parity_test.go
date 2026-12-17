package tracker

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/tracker/lineartest"
)

func TestGitLabCompletedCloseClearsNotPlanned(t *testing.T) {
	for _, failRemoval := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "refused label removal"}[failRemoval], func(t *testing.T) {
			// A user reopened the issue on GitLab, retaining its old label.
			state := "opened"
			labels := []string{"kept", "not-planned"}
			s := &scripted{answer: func(_ string, args []string) (string, string, int) {
				switch {
				case slices.Contains(args, "--unlabel"):
					if failRemoval {
						return "", "label update refused", 1
					}
					labels = []string{"kept"}
				case len(args) > 1 && args[1] == "close":
					state = "closed"
				case len(args) > 1 && args[1] == "view":
					out, _ := json.Marshal(map[string]any{"iid": 7, "state": state, "labels": labels})
					return string(out), "", 0
				}
				return "{}", "", 0
			}}
			var tr IssueTracker = newAdapter(t, "gitlab", s)
			err := tr.Close(context.Background(), NumKey(7), CloseCompleted, "")
			if (err != nil) != failRemoval {
				t.Fatalf("Close error = %v, want failure=%t", err, failRemoval)
			}
			got, err := tr.Get(context.Background(), NumKey(7), false)
			if err != nil {
				t.Fatal(err)
			}
			if failRemoval {
				if got.State != "open" || !slices.Equal(got.Labels, []string{"kept", "not-planned"}) {
					t.Fatalf("failed label removal changed issue: %+v", got)
				}
			} else if got.State != "closed" || got.StateReason != CloseCompleted || !slices.Equal(got.Labels, []string{"kept"}) {
				t.Fatalf("completed close retained old reason: %+v", got)
			}
		})
	}
}

func TestAddLabelsCaseFoldedRegistryMetadata(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []labels.Entry
		want    Label
	}{
		{"default", nil, Label{Name: "Type:Bug", Description: "A defect to fix.", Color: "d73a4a"}},
		{"configured", []labels.Entry{{Label: Label{Name: "review-custom", Description: "Custom review.", Color: "123456"}}}, Label{Name: "Review-Custom", Description: "Custom review.", Color: "123456"}},
		{"prefix", labels.Resolve(nil), Label{Name: "Claimed:Kit", Description: "Worker and machine holding an open issue.", Color: "1d76db"}},
	} {
		for _, provider := range []string{"github", "linear"} {
			t.Run(tc.name+"/"+provider, func(t *testing.T) {
				ctx := context.Background()
				var tr IssueTracker
				var key IssueKey
				if provider == "linear" {
					l, _ := fakeLinear(t, lineartest.Options{})
					l.labelEntries = tc.entries
					key = linearCreate(t, l, "label metadata", "")
					tr = l
				} else {
					var have []Label
					s := &scripted{answer: func(_ string, args []string) (string, string, int) {
						switch {
						case args[0] == "label" && args[1] == "create":
							lb := Label{Name: args[2]}
							for i := 3; i+1 < len(args); i++ {
								switch args[i] {
								case "--description":
									lb.Description = args[i+1]
								case "--color":
									lb.Color = args[i+1]
								}
							}
							have = append(have, lb)
						case slices.Contains(args, "repos/{owner}/{repo}/labels?per_page=100"):
							out, _ := json.Marshal(have)
							return string(out), "", 0
						case slices.Contains(args, "repos/{owner}/{repo}/issues/7"):
							out, _ := json.Marshal(map[string]any{"labels": have})
							return string(out), "", 0
						}
						return "{}", "", 0
					}}
					g := newAdapter(t, "github", s).(*GitHub)
					g.labelEntries = tc.entries
					tr, key = g, NumKey(7)
				}
				if err := tr.AddLabels(ctx, key, []string{tc.want.Name}, true); err != nil {
					t.Fatal(err)
				}
				got, err := tr.(LabelLister).ListLabels(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Contains(got, tc.want) {
					t.Fatalf("created label metadata = %+v, want %+v", got, tc.want)
				}
			})
		}
	}
}

func TestGitHubClosingRefsPaginates(t *testing.T) {
	for _, mode := range []string{"complete", "second page fails", "repeated cursor", "missing cursor"} {
		t.Run(mode, func(t *testing.T) {
			s := &scripted{answer: func(_ string, args []string) (string, string, int) {
				nextPage := slices.Contains(args, "after=cursor-50")
				if nextPage && mode == "second page fails" {
					return "", "page unavailable", 1
				}
				nodes := []map[string]int{}
				start, end := 1, 50
				if nextPage {
					start, end = 51, 51
				}
				for n := start; n <= end; n++ {
					nodes = append(nodes, map[string]int{"number": n})
				}
				closing := map[string]any{"nodes": nodes}
				// GitHub returns only fields requested in the selection set.
				if strings.Contains(strings.Join(args, " "), "pageInfo") {
					cursor := "cursor-50"
					if mode == "missing cursor" {
						cursor = ""
					}
					closing["pageInfo"] = map[string]any{"hasNextPage": !nextPage || mode == "repeated cursor", "endCursor": cursor}
				}
				out, _ := json.Marshal(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"closingIssuesReferences": closing}}}})
				return string(out), "", 0
			}}
			var forge Forge = newAdapter(t, "github", s).(Forge)
			got, known, err := forge.ClosingRefs(context.Background(), 7)
			if mode != "complete" {
				if err == nil || known || len(got) != 0 {
					t.Fatalf("incomplete read returned %d refs, known=%t, err=%v", len(got), known, err)
				}
				return
			}
			t.Logf("closing refs returned=%d, want=51, known=%t", len(got), known)
			if err != nil || !known || len(got) != 51 {
				t.Fatalf("ClosingRefs = %v, %t, %v; want all 51 refs", got, known, err)
			}
			for i, n := range got {
				if n != i+1 {
					t.Fatalf("ref[%d] = %d, want %d", i, n, i+1)
				}
			}
		})
	}
}

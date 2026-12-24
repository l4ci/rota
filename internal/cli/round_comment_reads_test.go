package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
)

// commentForge is a gh with four open issues. A comment read waits until
// another one is in flight, so a serial reader never overlaps.
type commentForge struct {
	mu          sync.Mutex
	reads       map[string]int
	inFlight    int
	overlapped  bool
	second      chan struct{}
	once        sync.Once
	failComment string
}

var commentCallRe = regexp.MustCompile(`issues/(\d+)/comments`)

func (f *commentForge) exec(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
	line := strings.Join(cmd.Args, " ")
	if m := commentCallRe.FindStringSubmatch(line); m != nil {
		f.mu.Lock()
		f.reads[m[1]]++
		f.inFlight++
		if f.inFlight > 1 {
			f.overlapped = true
			f.once.Do(func() { close(f.second) })
		}
		f.mu.Unlock()
		select {
		case <-f.second:
		case <-time.After(200 * time.Millisecond):
		}
		f.mu.Lock()
		f.inFlight--
		f.mu.Unlock()
		if m[1] == f.failComment {
			return proc.Result{ExitCode: 1, Stderr: "HTTP 500: comments flaked"}, nil
		}
		return proc.Result{Stdout: "[]"}, nil
	}
	if strings.HasPrefix(line, "issue list --state open") && !strings.Contains(line, "--label") {
		var rows []string
		for n := 1; n <= 4; n++ {
			rows = append(rows, fmt.Sprintf(`{"number":%d,"title":"item %d","body":"## Acceptance\n- [ ] AC-1: x","labels":[],"state":"OPEN"}`, n, n))
		}
		return proc.Result{Stdout: "[" + strings.Join(rows, ",") + "]"}, nil
	}
	return proc.Result{Stdout: "[]"}, nil
}

func runCandidates(t *testing.T, f *commentForge) []map[string]any {
	t.Helper()
	root := gitRepo(t)
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"),
		[]byte(`{"forge": {"provider": "github"}, "issues": {"source": "github"}}`), 0o666); err != nil {
		t.Fatal(err)
	}
	deps := testDeps()
	deps.TrackerOptions = []tracker.Option{tracker.WithExec(f.exec, func(n string) (string, error) { return "/fake/" + n, nil })}
	code, out, errOut := rotaInWith(t, deps, root, "--json", "round", "candidates", "--scope", "open")
	if code != 0 {
		t.Fatalf("candidates exit %d: %s %s", code, out, errOut)
	}
	var env struct {
		Data struct {
			Candidates []map[string]any `json:"candidates"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("bad envelope %q: %v", out, err)
	}
	return env.Data.Candidates
}

// Candidate comment reads overlap, and each issue is still read only once
// (#5966).
func TestRoundCandidatesReadsCommentsTogether(t *testing.T) {
	f := &commentForge{reads: map[string]int{}, second: make(chan struct{})}
	if got := runCandidates(t, f); len(got) != 4 {
		t.Fatalf("candidates = %v", got)
	}
	if !f.overlapped {
		t.Error("comment reads were serial")
	}
	for n, c := range f.reads {
		if c != 1 {
			t.Errorf("comments of #%s read %d times", n, c)
		}
	}
	if len(f.reads) != 4 {
		t.Errorf("comment reads = %v", f.reads)
	}
}

// A failed early read is not an answer: the item's own check reads again and
// reports the error, and the other items are unaffected.
func TestRoundCandidatesReportsAFailedCommentRead(t *testing.T) {
	f := &commentForge{reads: map[string]int{}, second: make(chan struct{}), failComment: "2"}
	got := runCandidates(t, f)
	if len(got) != 4 {
		t.Fatalf("candidates = %v", got)
	}
	for _, c := range got {
		text, _ := json.Marshal(c)
		if failed := strings.Contains(string(text), "comments flaked"); failed != (fmt.Sprint(c["id"]) == "2") {
			t.Errorf("item %v error reported = %v: %s", c["id"], failed, text)
		}
	}
}

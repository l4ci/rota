package escalation

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/tracker"
)

func TestDerivedStatus(t *testing.T) {
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		e    Entry
		want string
	}{
		{"pending no deadline", Entry{Status: StatusPending}, StatusPending},
		{"pending before deadline", Entry{Status: StatusPending, Deadline: "2026-10-03T12:00:01Z"}, StatusPending},
		{"pending at deadline", Entry{Status: StatusPending, Deadline: "2026-10-03T12:00:00Z"}, StatusPending},
		{"pending past deadline", Entry{Status: StatusPending, Deadline: "2026-10-03T11:59:59Z"}, StatusTimedOut},
		{"answered past deadline", Entry{Status: StatusAnswered, Deadline: "2026-10-03T11:00:00Z"}, StatusAnswered},
		{"unparseable deadline", Entry{Status: StatusPending, Deadline: "soon"}, StatusPending},
	} {
		if got := c.e.Derived(now); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestNextID(t *testing.T) {
	if got := nextID(nil); got != "e1" {
		t.Errorf("empty: %s", got)
	}
	if got := nextID([]Entry{{ID: "e2"}, {ID: "e10"}, {ID: "e3"}, {ID: "junk"}}); got != "e11" {
		t.Errorf("highest wins: %s", got)
	}
}

func TestComposeEndsWithMarker(t *testing.T) {
	got := compose("e4", "Pick", "\nbody line\n\n", Choice{})
	want := "**rota escalation e4**: Pick\n\nbody line\n\nAnswer in a new comment on this thread.\n\n<!-- rota:escalation e4 -->\n"
	if got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
	if IsAnswer(got) {
		t.Error("rota's own comment must never read as an answer")
	}
}

type stubForge struct{ posted []string }

func (s *stubForge) Comments(context.Context, tracker.IssueKey) ([]tracker.Comment, error) {
	return nil, nil
}
func (s *stubForge) MRNotes(context.Context, int) ([]tracker.Comment, error) { return nil, nil }
func (s *stubForge) AddComment(_ context.Context, _ tracker.IssueKey, b string) (string, error) {
	s.posted = append(s.posted, b)
	return "77", nil
}
func (s *stubForge) AddMRNote(ctx context.Context, n int, b string) (string, error) {
	return s.AddComment(ctx, tracker.NumKey(n), b)
}
func (s *stubForge) PRCommentURL(context.Context, int, string) (string, error) {
	return "", errors.New("no url")
}
func (s *stubForge) CommentURL(context.Context, tracker.IssueKey, string) (string, error) {
	return "", errors.New("no url")
}

// An unwritable initial registry must never cause a remote mutation.
func TestSendInitialRecordWriteFailureDoesNotPost(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".rota", "workers.json"), 0755); err != nil {
		t.Fatal(err)
	}
	f := &stubForge{}
	_, err := Send(context.Background(), deliveryEnv(f), root, SendOpts{Number: 3, Title: "t", Body: "b"})
	var ee *exitcode.Error
	if !errors.As(err, &ee) || ee.Exit != 1 || len(f.posted) != 0 {
		t.Fatalf("err=%v creates=%d", err, len(f.posted))
	}
}

// bareHost is a host without the optional Notifier side.
type bareHost struct{ host.Host }

func (bareHost) Capabilities() host.Capabilities { return host.Capabilities{} }

// The host decision reads the injected config, not .rota/config.json.
func TestNotifyReadsTheInjectedConfig(t *testing.T) {
	v, err := jsonx.Decode([]byte(`{"round":{"dispatch":"tmux"}}`))
	if err != nil {
		t.Fatal(err)
	}
	env := Env{Getenv: func(string) string { return "" }, Config: func(string) any { return v },
		LookPath: func(string) (string, error) { return "", errors.New("none") }}
	env.Host = func(host.Kind) host.Host { return bareHost{} }
	sent, warns := notify(context.Background(), env, t.TempDir(), "e1", SendOpts{Title: "t"}, nil)
	if sent || len(warns) != 1 || !strings.Contains(warns[0], "no notification surface") {
		t.Fatalf("sent=%v warns=%v", sent, warns)
	}
}

// A busy lock met while building the forge of a Jira, Linear or Itsaplan
// project is a retry, not a rota bug (#4837).
func TestCheckBusyConnectionLockIsRetry(t *testing.T) {
	root := t.TempDir()
	if err := Section.Update(root, func([]Entry) []Entry {
		return []Entry{{ID: "e1", Kind: "issue", Number: 3, Status: StatusPending, CommentID: "9"}}
	}); err != nil {
		t.Fatal(err)
	}
	busy := func(context.Context, string) (connections.Connection, string, error) {
		return connections.Connection{}, "", fmt.Errorf("moving secrets: %w", fsio.ErrLockTimeout)
	}
	env := Env{Config: func(string) any { return nil }, Forge: func(ctx context.Context, dir string) (Forge, error) {
		_, err := tracker.NewIssueTracker(ctx, tracker.Settings{Source: "jira", Connection: "c", JiraProject: "KEY"}, "", dir, tracker.WithConnections(busy))
		return nil, err
	}}
	_, err := Check(context.Background(), env, root, nil)
	var ee *exitcode.Error
	if !errors.As(err, &ee) || ee.Exit != exitcode.ExitRetry {
		t.Fatalf("err = %v, want exit %d", err, exitcode.ExitRetry)
	}
}

func TestOpenKeepsOnlyStoredPending(t *testing.T) {
	list := []Entry{
		{ID: "e1", Status: StatusPending},
		{ID: "e2", Status: StatusAnswered},
		{ID: "e3", Status: StatusTimedOut},
		{ID: "e4", Status: StatusPending, Deadline: "2000-01-01T00:00:00Z"},
	}
	var got []string
	for _, e := range Open(list) {
		got = append(got, e.ID)
	}
	if strings.Join(got, ",") != "e1,e4" {
		t.Fatalf("Open = %v, want e1,e4 (answered and timed-out excluded; a pending past its deadline stays open)", got)
	}
}

func TestTallyCountsReportStatuses(t *testing.T) {
	reps := []Report{{Status: StatusPending}, {Status: StatusPending}, {Status: StatusAnswered}, {Status: StatusTimedOut}}
	p, a, to := Tally(reps)
	if p != 2 || a != 1 || to != 1 {
		t.Fatalf("Tally = %d,%d,%d", p, a, to)
	}
}

// A forge that cannot be built is a warning and the entry keeps its stored
// status, as a failed comment read is (#5612).
func TestCheckForgeConstructionFailureWarns(t *testing.T) {
	root := t.TempDir()
	if err := Section.Update(root, func([]Entry) []Entry {
		return []Entry{{ID: "e1", Kind: "issue", Number: 3, Status: StatusPending, CommentID: "9"}}
	}); err != nil {
		t.Fatal(err)
	}
	env := Env{Config: func(string) any { return nil }, Forge: func(context.Context, string) (Forge, error) {
		return nil, errors.New("token expired")
	}}
	res, err := Check(context.Background(), env, root, nil)
	if err != nil {
		t.Fatalf("err = %v, want a warning and no abort", err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "token expired") || !strings.Contains(res.Warnings[0], "e1") {
		t.Fatalf("warnings = %v", res.Warnings)
	}
}

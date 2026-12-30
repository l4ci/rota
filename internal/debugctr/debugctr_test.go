package debugctr

import (
	"errors"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/gittest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func repo(t *testing.T) string {
	t.Helper()
	dir := gittest.TempDir(t)
	gittest.Init(t, dir, "feat/x")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "i")
	os.MkdirAll(filepath.Join(dir, ".rota"), 0o777)
	return dir
}

func openRepo(t *testing.T) (*Counter, error) {
	t.Helper()
	dir := repo(t)
	return Open(dir, dir, "", nil)
}

func exitOf(err error) int {
	var ae *exitcode.Error
	if errors.As(err, &ae) {
		return ae.Exit
	}
	return -1
}

var ts = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{6})?\+00:00`)

// The state file is shared with older plugin versions, so its bytes are pinned:
// key order, two-space indent, \u escapes, trailing newline, ISO timestamps.
func TestStateFileBytes(t *testing.T) {
	c, err := openRepo(t)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := c.Init("B07"); err != nil || !created {
		t.Fatalf("init: %v %v", created, err)
	}
	c.RecordAttempt("héllo", "abc")
	if _, err := c.Fail(); err != nil {
		t.Fatal(err)
	}
	c.RecordAttempt("h2", "def")
	c.Pass()
	raw, _ := os.ReadFile(c.Path)
	got := ts.ReplaceAllString(string(raw), "TS")
	want := `{
  "session": "feat-x",
  "bug_id": "B07",
  "started_at": "TS",
  "failed_fixes": 1,
  "attempts": [
    {
      "n": 1,
      "started_at": "TS",
      "hypothesis": "h` + "\\u00e9" + `llo",
      "commit": "abc",
      "outcome": "failed",
      "ended_at": "TS"
    },
    {
      "n": 2,
      "started_at": "TS",
      "hypothesis": "h2",
      "commit": "def",
      "outcome": "passed",
      "ended_at": "TS"
    }
  ]
}
`
	if got != want {
		t.Fatalf("state file differs:\n%s\nwant:\n%s", got, want)
	}
	if !ts.MatchString(string(raw)) {
		t.Error("timestamps are not Python isoformat")
	}
}

func TestSummaryBytes(t *testing.T) {
	c, _ := openRepo(t)
	c.Init("B07")
	long := ""
	for i := 0; i < 130; i++ {
		long += "é"
	}
	c.RecordAttempt(long, "abc")
	c.Fail()
	st, _ := c.Load()
	md, bug := st.Summary(3, true)
	trunc := ""
	for i := 0; i < 117; i++ {
		trunc += "é"
	}
	want := "# Iron Law triggered for [B07]\n\n3 fix attempts failed to resolve the bug. Halting.\n\n## Attempts\n\n1. abc — " + trunc + "...\n\n## Next steps\n\n" +
		"- Run `/rota-pause` to leave a handoff note and step away.\n" +
		"- Or re-read the symptom — the root cause is likely in a different subsystem than the hypotheses so far have explored.\n" +
		"- The failed-fix count is per item and survives a new branch; only `rota debug reset B07`, after a human approves it, starts it again."
	if md != want || bug != "B07" {
		t.Fatalf("summary:\n%s", md)
	}
}

func TestRawMissingSessionIsExit3(t *testing.T) {
	c, _ := openRepo(t)
	if _, err := c.Raw(); exitOf(err) != 3 {
		t.Errorf("raw: %v", err)
	}
}

func TestOpenOutsideGitIsExit5(t *testing.T) {
	dir := gittest.TempDir(t)
	if _, err := Open(dir, dir, "", nil); exitOf(err) != 5 {
		t.Errorf("got %v", err)
	}
}

// A detached HEAD has no branch to key a session by: refuse (exit 4) and write
// no shared HEAD.json.
func TestOpenDetachedHeadIsRefused(t *testing.T) {
	dir := repo(t)
	gittest.Run(t, dir, "checkout", "-q", "--detach")
	c, err := Open(dir, dir, "", nil)
	if exitOf(err) != 4 {
		t.Fatalf("got exit %d (%v), counter %v", exitOf(err), err, c)
	}
	if _, serr := os.Stat(filepath.Join(dir, ".rota", "debug", "HEAD.json")); serr == nil {
		t.Error("HEAD.json was created")
	}
}

// Two concurrent inits: exactly one may report created.
func TestInitConcurrent(t *testing.T) {
	c, _ := openRepo(t)
	var created atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, err := c.Init("B07"); err != nil {
				t.Error(err)
			} else if ok {
				created.Add(1)
			}
		}()
	}
	wg.Wait()
	if created.Load() != 1 {
		t.Fatalf("%d inits reported created, want 1", created.Load())
	}
}

// TestTimestampsComeFromTheInjectedClock fixes the clock and asserts the
// stamped bytes; the microsecond rule is tested in stamp.
func TestTimestampsComeFromTheInjectedClock(t *testing.T) {
	c, err := openRepo(t)
	if err != nil {
		t.Fatal(err)
	}
	c.Now = func() time.Time { return time.Date(2031, 7, 9, 23, 59, 1, 0, time.UTC) }
	if _, err := c.Init("B07"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(c.Path)
	if !strings.Contains(string(raw), `"started_at": "2031-07-09T23:59:01+00:00"`) {
		t.Errorf("init did not stamp the clock:\n%s", raw)
	}
}

func TestPendingAttemptRule(t *testing.T) {
	c, _ := openRepo(t)
	if _, _, err := c.PendingAttempt(); exitOf(err) != 3 {
		t.Fatalf("no session file: %v", err)
	}
	c.Init("B07")
	if _, ok, err := c.PendingAttempt(); err != nil || ok {
		t.Fatalf("no attempts: ok=%v err=%v", ok, err)
	}
	c.RecordAttempt("h1", "c1")
	a, ok, _ := c.PendingAttempt()
	if !ok || a.N != 1 || a.Hypothesis != "h1" || a.Commit != "c1" || a.Outcome != "pending" {
		t.Fatalf("open attempt: ok=%v %+v", ok, a)
	}
	c.Fail()
	if _, ok, _ := c.PendingAttempt(); ok {
		t.Fatal("a closed last attempt is not pending")
	}
	c.RecordAttempt("h2", "c2")
	if a, ok, _ := c.PendingAttempt(); !ok || a.N != 2 {
		t.Fatalf("second attempt: ok=%v %+v", ok, a)
	}
}

func TestBugID(t *testing.T) {
	c, _ := openRepo(t)
	if _, err := c.BugID(); exitOf(err) != 3 {
		t.Fatalf("bug id without file: %v", err)
	}
	if _, err := c.Load(); exitOf(err) != 3 {
		t.Fatalf("load without file: %v", err)
	}
	c.Init("B07")
	if id, err := c.BugID(); err != nil || id != "B07" {
		t.Fatalf("bug id %q %v", id, err)
	}
	if s, err := c.Load(); err != nil || s.BugID != "B07" {
		t.Fatalf("load %+v %v", s, err)
	}
}

// A partial file (older helper, hand edit) keeps absent keys absent in Show
// and renders the old Summary fallbacks.
func TestLoadPartialFile(t *testing.T) {
	c, _ := openRepo(t)
	os.MkdirAll(filepath.Dir(c.Path), 0o777)
	os.WriteFile(c.Path, []byte(`{"failed_fixes": 2, "hypothesis_cycles": 3, "attempts": [{"n": 1, "outcome": "pending", "hypothesis": "h"}]}`), 0o666)
	s, err := c.Load()
	if err != nil {
		t.Fatal(err)
	}
	if s.FailedFixes != 2 || s.BugID != "" || len(s.Attempts) != 1 {
		t.Fatalf("mapping: %+v", s)
	}
	if a, ok := s.Pending(); !ok || a.N != 1 || a.Hypothesis != "h" || a.Commit != "" {
		t.Fatalf("pending: %v %+v", ok, a)
	}
	d := s.Show()
	if _, ok := d.Get("bugId"); ok {
		t.Error("show emitted bugId for a file without bug_id")
	}
	if v, _ := d.Get("failedFixes"); intOf(v) != 2 {
		t.Errorf("failedFixes %v", v)
	}
	att := asObj(mustGet(d, "attempts").([]any)[0])
	if _, ok := att.Get("commit"); ok {
		t.Error("show emitted commit for an attempt without one")
	}
	md, bug := s.Summary(2, false)
	if bug != "?" || !strings.Contains(md, "1. unknown — h") {
		t.Errorf("fallbacks: %q\n%s", bug, md)
	}
}

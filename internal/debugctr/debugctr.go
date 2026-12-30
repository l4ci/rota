// Package debugctr ports the retired debug-counter helper: the persistent fix-attempt
// counter behind /rota-debug's Iron Law. State lives in
// .rota/debug/<session>.json, where session is the current git branch with
// "/" replaced by "-", plus "@<repo>" in an umbrella's sub-repo. The file keeps
// its old snake_case keys so rota and the old helper can share it.
package debugctr

import (
	"context"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/stamp"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/strutil"
)

// Counter addresses one session's state file.
type Counter struct {
	Session string
	Path    string
	// Dir is the checkout whose branch keys the session.
	Dir string
	// Now stamps started_at and ended_at; nil is the wall clock.
	Now func() time.Time
}

// Open derives the session from the current branch of the git checkout at dir
// and returns its Counter, whose file lives under root. repo names dir's
// sub-repo in an umbrella, "" elsewhere: two sub-repos can be on branches of one
// name. Not being in a git repository is exit 5; a detached HEAD has no branch
// to key by and is refused (exit 4).
func Open(root, dir, repo string, now func() time.Time) (*Counter, error) {
	checkout := git.Repo{Dir: dir}
	ctx := context.Background()
	if ok, err := checkout.IsRepo(ctx); err != nil || !ok {
		return nil, exitcode.Errf(exitcode.ExitUnavailable, "not in a git repository (a debug session is keyed by the current branch)")
	}
	branch, err := checkout.CurrentBranch(ctx)
	if err != nil {
		return nil, exitcode.Errf(exitcode.ExitUnavailable, "not in a git repository (a debug session is keyed by the current branch)")
	}
	if branch == "" {
		return nil, exitcode.Errf(exitcode.ExitRefused, "HEAD is detached: a debug session is keyed by the current branch").
			WithHint("check out a branch first")
	}
	if repo != "" {
		branch += "@" + repo
	}
	session := strings.ReplaceAll(branch, "/", "-")
	return &Counter{Session: session, Dir: dir, Path: rotatree.File(root, rotatree.DebugDir, session+".json"), Now: now}, nil
}

func (c *Counter) nowISO() string {
	now := c.Now
	if now == nil {
		now = time.Now
	}
	return stamp.ISO(now().UTC())
}

func (c *Counter) def() *jsonx.Object {
	o := jsonx.NewObject()
	o.Set("session", c.Session)
	o.Set("bug_id", "")
	o.Set("started_at", "")
	o.Set("failed_fixes", 0)
	o.Set("attempts", []any{})
	return o
}

func (c *Counter) exists() bool {
	_, err := os.Stat(c.Path)
	return err == nil
}

func (c *Counter) require() error {
	if !c.exists() {
		return exitcode.Errf(exitcode.ExitResolution, "no debug session file at .rota/debug/%s.json", c.Session).
			WithHint("run: rota debug counter init <bugId>")
	}
	return nil
}

func asObj(v any) *jsonx.Object {
	if o, ok := v.(*jsonx.Object); ok {
		return o
	}
	return jsonx.NewObject()
}

func intOf(v any) int {
	n, _ := jsonx.Int(v)
	return n
}

func attemptsOf(o *jsonx.Object) []any {
	v, _ := o.Get("attempts")
	l, _ := v.([]any)
	return l
}

// Init creates the state file; false when it already existed (idempotent).
// The existence check runs under the file's lock, so of two concurrent
// calls exactly one reports changed.
func (c *Counter) Init(bugID string) (created bool, err error) {
	err = fsio.Locked(c.Path, fsio.LockTimeout, func() error {
		if c.exists() {
			return nil
		}
		o := c.def()
		o.Set("bug_id", bugID)
		o.Set("started_at", c.nowISO())
		if err := fsio.WriteJSONAtomic(c.Path, o); err != nil {
			return err
		}
		created = true
		return nil
	})
	return
}

func (c *Counter) update(mutate func(*jsonx.Object) error) error {
	return fsio.UpdateJSONStrictBlank(c.Path, c.def(), func(v any) (any, error) {
		// The strict reader defaults a missing file. Require the session while
		// still holding its lock, so an update cannot undo a concurrent clear.
		if err := c.require(); err != nil {
			return nil, err
		}
		o := asObj(v)
		if err := mutate(o); err != nil {
			return nil, err
		}
		return o, nil
	})
}

// RecordAttempt appends a pending attempt and returns its number.
func (c *Counter) RecordAttempt(hypothesis, commit string) (int, error) {
	n := 0
	err := c.update(func(o *jsonx.Object) error {
		list := attemptsOf(o)
		n = len(list) + 1
		a := jsonx.NewObject()
		a.Set("n", n)
		a.Set("started_at", c.nowISO())
		a.Set("hypothesis", hypothesis)
		a.Set("commit", commit)
		a.Set("outcome", outcomePending)
		o.Set("attempts", append(list, a))
		return nil
	})
	return n, err
}

// closeLast ends the last pending attempt with outcome and returns it.
func (c *Counter) closeLast(outcome string, mutate func(o *jsonx.Object)) (attempt, failed int, err error) {
	err = c.update(func(o *jsonx.Object) error {
		list := attemptsOf(o)
		if len(list) == 0 {
			return exitcode.Errf(exitcode.ExitRefused, "no attempts recorded yet")
		}
		last := asObj(list[len(list)-1])
		if v, _ := last.Get("outcome"); v != outcomePending {
			s, _ := v.(string)
			return exitcode.Errf(exitcode.ExitRefused, "last attempt outcome is '%s', not 'pending'", s)
		}
		last.Set("outcome", outcome)
		last.Set("ended_at", c.nowISO())
		mutate(o)
		attempt = intOf(mustGet(last, "n"))
		failed = intOf(mustGet(o, "failed_fixes"))
		return nil
	})
	return
}

func mustGet(o *jsonx.Object, k string) any { v, _ := o.Get(k); return v }

// Fail marks the last attempt failed and returns the new failed-fix count.
func (c *Counter) Fail() (int, error) {
	_, failed, err := c.closeLast("failed", func(o *jsonx.Object) {
		o.Set("failed_fixes", intOf(mustGet(o, "failed_fixes"))+1)
	})
	return failed, err
}

// Pass marks the last attempt passed and returns its number.
func (c *Counter) Pass() (int, error) {
	n, _, err := c.closeLast("passed", func(*jsonx.Object) {})
	return n, err
}

// Clear removes the state file; false when there was none.
func (c *Counter) Clear() (changed bool, err error) {
	err = fsio.Locked(c.Path, fsio.LockTimeout, func() error {
		err := os.Remove(c.Path)
		if os.IsNotExist(err) {
			return nil
		}
		changed = err == nil
		return err
	})
	return
}

// Raw is the state file's text, verbatim.
func (c *Counter) Raw() (string, error) {
	if err := c.require(); err != nil {
		return "", err
	}
	b, err := os.ReadFile(c.Path)
	return string(b), err
}

// Attempt is one recorded fix attempt.
type Attempt struct {
	N          int
	StartedAt  string
	Hypothesis string
	Commit     string
	Outcome    string
	EndedAt    string

	raw *jsonx.Object // the attempt as stored, so absent keys stay distinguishable from empty
}

// Pending reports whether the attempt is still open.
func (a Attempt) Pending() bool { return a.Outcome == outcomePending }

const outcomePending = "pending"

// Session is a typed snapshot of the state file. Callers read it instead of
// the file's snake_case keys.
type Session struct {
	Session     string
	BugID       string
	StartedAt   string
	FailedFixes int
	Attempts    []Attempt

	raw *jsonx.Object // the file as stored
}

// Pending is the open attempt: the last one, when its outcome is pending.
func (s *Session) Pending() (Attempt, bool) {
	if len(s.Attempts) == 0 {
		return Attempt{}, false
	}
	last := s.Attempts[len(s.Attempts)-1]
	return last, last.Pending()
}

// Load reads the state file into a Session; exit 3 without a session file.
func (c *Counter) Load() (*Session, error) {
	if err := c.require(); err != nil {
		return nil, err
	}
	o := asObj(fsio.LoadJSON(c.Path, c.def()))
	str := func(o *jsonx.Object, k string) string { s, _ := mustGet(o, k).(string); return s }
	s := &Session{
		Session:     str(o, "session"),
		BugID:       str(o, "bug_id"),
		StartedAt:   str(o, "started_at"),
		FailedFixes: intOf(mustGet(o, "failed_fixes")),
		raw:         o,
	}
	for _, av := range attemptsOf(o) {
		a := asObj(av)
		s.Attempts = append(s.Attempts, Attempt{
			N: intOf(mustGet(a, "n")), StartedAt: str(a, "started_at"), Hypothesis: str(a, "hypothesis"),
			Commit: str(a, "commit"), Outcome: str(a, "outcome"), EndedAt: str(a, "ended_at"), raw: a,
		})
	}
	return s, nil
}

// BugID is the item the session tracks; exit 3 without a session file.
func (c *Counter) BugID() (string, error) {
	s, err := c.Load()
	if err != nil {
		return "", err
	}
	return s.BugID, nil
}

// PendingAttempt is the session's open attempt. ok is false when there is
// none (no attempts, or the last one is closed); exit 3 without a session file.
func (c *Counter) PendingAttempt() (a Attempt, ok bool, err error) {
	s, err := c.Load()
	if err != nil {
		return Attempt{}, false, err
	}
	a, ok = s.Pending()
	return a, ok, nil
}

// Show is the session as `counter show --json` renders it: camelCase keys,
// only those the file holds.
func (s *Session) Show() *jsonx.Object {
	pick := func(src *jsonx.Object, keys [][2]string) *jsonx.Object {
		d := jsonx.NewObject()
		for _, k := range keys {
			if v, ok := src.Get(k[0]); ok {
				d.Set(k[1], v)
			}
		}
		return d
	}
	d := pick(s.raw, [][2]string{{"session", "session"}, {"bug_id", "bugId"}, {"started_at", "startedAt"},
		{"failed_fixes", "failedFixes"}})
	atts := []any{}
	for _, a := range s.Attempts {
		atts = append(atts, pick(a.raw, [][2]string{{"n", "n"}, {"started_at", "startedAt"}, {"hypothesis", "hypothesis"},
			{"commit", "commit"}, {"outcome", "outcome"}, {"ended_at", "endedAt"}}))
	}
	d.Set("attempts", atts)
	return d
}

// Summary is the Iron Law halt note. failed is the item's failed-fix count and
// halted whether it reaches the Iron Law, both the caller's: the session holds
// only this branch's attempts. Below the law the note does not claim a halt.
// The caller also decides what an empty attempt list means.
func (s *Session) Summary(failed int, halted bool) (md, bugID string) {
	bugID = "?"
	if v, ok := s.raw.Get("bug_id"); ok {
		bugID, _ = v.(string)
	}
	plural := "s"
	if failed == 1 {
		plural = ""
	}
	title := "# Iron Law triggered for [" + bugID + "]"
	count := strconv.Itoa(failed) + " fix attempt" + plural + " failed to resolve the bug. Halting."
	if !halted {
		title = "# Fix attempts for [" + bugID + "]"
		count = "Failed fixes recorded for this item: " + strconv.Itoa(failed) + ". The Iron Law has not halted it."
	}
	lines := []string{
		title,
		"",
		count,
		"",
		"## Attempts",
		"",
	}
	for _, a := range s.Attempts {
		hyp := a.Hypothesis
		hyp = strutil.Cut(hyp, 120, 117, "...")
		commit := "unknown"
		if v, ok := a.raw.Get("commit"); ok {
			commit, _ = v.(string)
		}
		lines = append(lines, strconv.Itoa(a.N)+". "+commit+" — "+hyp)
	}
	lines = append(lines,
		"",
		"## Next steps",
		"",
		"- Run `/rota-pause` to leave a handoff note and step away.",
		"- Or re-read the symptom — the root cause is likely in a different subsystem than the hypotheses so far have explored.",
		"- The failed-fix count is per item and survives a new branch; only `rota debug reset "+bugID+"`, after a human approves it, starts it again.",
	)
	return strings.Join(lines, "\n"), bugID
}

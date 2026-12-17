// Package escalation is the logic behind `rota round escalate send|check` (C4):
// a question the orchestrator puts to the human on an issue or PR thread, a
// herdr notification beside it, and the record in the top-level `escalations`
// list of .rota/workers.json. Forge calls go through internal/tracker only.
package escalation

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/exitmap"
	"github.com/l4ci/rota/internal/stamp"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// Forge is the part of tracker.Adapter the verbs use.
type Forge interface {
	Comments(ctx context.Context, key tracker.IssueKey) ([]tracker.Comment, error)
	AddComment(ctx context.Context, key tracker.IssueKey, body string) (string, error)
	MRNotes(ctx context.Context, number int) ([]tracker.Comment, error)
	AddMRNote(ctx context.Context, number int, body string) (string, error)
	CommentURL(ctx context.Context, key tracker.IssueKey, commentID string) (string, error)
	PRCommentURL(ctx context.Context, pr int, commentID string) (string, error)
}

// Env is what the verbs touch outside their own memory; tests replace it.
type Env struct {
	Now    func() time.Time
	Getenv func(string) string
	// LookPath reports whether a binary is installed; nil means exec.LookPath.
	LookPath func(string) (string, error)
	// Forge returns the forge for the project, an error when none resolves.
	Forge func(ctx context.Context, root string) (Forge, error)
	// Host returns the adapter for a kind; notification is its optional
	// Notifier side.
	Host func(host.Kind) host.Host
	// Config returns the merged project config; nil is no config (the schema defaults).
	Config func(root string) any
}

// config is the project config through the Config seam.
func (e Env) config(root string) any {
	if e.Config != nil {
		return e.Config(root)
	}
	return nil
}

func (e Env) withDefaults() Env {
	if e.Now == nil {
		e.Now = time.Now
	}
	if e.Getenv == nil {
		e.Getenv = os.Getenv
	}
	return e
}

// Load reads the escalations list; a missing or malformed list reads as empty.
// It tolerates a corrupt registry: it feeds display and the tick's passive
// reads, and Send refuses a corrupt registry itself.
func Load(root string) []Entry { return FromRegistry(worker.LoadRegistryTolerant(root)) }

// nextID is e<N>, N one more than the highest in the list.
func nextID(list []Entry) string {
	highest := 0
	for _, e := range list {
		if n, err := strconv.Atoi(strings.TrimPrefix(e.ID, "e")); err == nil && n > highest {
			highest = n
		}
	}
	return "e" + strconv.Itoa(highest+1)
}

// IsOpen reports whether the entry still awaits an answer: stored pending. A
// pending entry past its deadline stays open (it reads as timed-out, but a
// late answer still lands); answered entries are closed. Every "is there an
// open escalation" question goes through here.
func IsOpen(e Entry) bool { return e.Status == StatusPending }

// Open keeps the open entries of list, in order.
func Open(list []Entry) []Entry {
	var out []Entry
	for _, e := range list {
		if IsOpen(e) {
			out = append(out, e)
		}
	}
	return out
}

// LoadOpen is Load narrowed to the open entries; tolerant like Load.
func LoadOpen(root string) []Entry { return Open(Load(root)) }

// Tally counts reports by their derived status.
func Tally(reports []Report) (pending, answered, timedOut int) {
	for _, r := range reports {
		switch r.Status {
		case StatusPending:
			pending++
		case StatusAnswered:
			answered++
		case StatusTimedOut:
			timedOut++
		}
	}
	return
}

// PendingOn finds the stored-pending entry on a thread (one per thread).
// ref is the thread's Entry.Ref spelling: `#12`, or the key PROJ-123.
func PendingOn(list []Entry, kind, ref string) (Entry, bool) {
	for _, e := range list {
		if e.Kind == kind && e.Ref() == ref && IsOpen(e) {
			return e, true
		}
	}
	return Entry{}, false
}

// markerLine is the line every escalation comment ends with.
func markerLine(id string) string { return marker.Line("escalation", id) }

// compose is the comment rota posts: heading, the body, the options when there
// are any, the ask, the marker.
func compose(id, title, body string, c Choice) string {
	return fmt.Sprintf("**rota escalation %s**: %s\n\n%s\n\n%sAnswer in a new comment on this thread.\n\n%s\n",
		id, title, strings.Trim(body, "\n"), c.render(), markerLine(id))
}

func kindOf(pr bool) string {
	if pr {
		return "pr"
	}
	return "issue"
}

func comments(ctx context.Context, f Forge, e Entry) ([]tracker.Comment, error) {
	if e.Kind == "pr" {
		return f.MRNotes(ctx, e.Number)
	}
	return f.Comments(ctx, e.IssueKey())
}

func fromTracker(err error) error {
	_, out := exitmap.Translate(err, exitmap.Options{Classes: exitmap.Tracker, Default: exitcode.ExitInternal})
	return out
}

// SendOpts are the flags of `rota round escalate send`.
type SendOpts struct {
	RequestID, Fingerprint string
	Number                 int
	Key                    tracker.IssueKey // an issue thread's key; empty means issue Number
	PR                     bool
	Slot                   string
	Title                  string
	Body                   string
	Timeout                time.Duration
	Choice
}

// issueKey is the key of an issue thread.
func (o SendOpts) issueKey() tracker.IssueKey {
	if o.Key != "" {
		return o.Key
	}
	return tracker.NumKey(o.Number)
}

// Ref is the thread's number as users read it: `#12` for a PR or a numbered
// issue, the key for a key issue.
func (o SendOpts) Ref() string {
	if o.PR {
		return "#" + strconv.Itoa(o.Number)
	}
	return o.issueKey().Ref()
}

// SendResult is what a send did.
type SendResult struct {
	Entry    Entry
	URL      string
	Notified bool
	Warnings []string
}

// Send durably reserves an escalation before any remote mutation. Replays use
// the same operation; ambiguous remote outcomes are reconciled, never resent.
func Send(ctx context.Context, env Env, root string, o SendOpts) (SendResult, error) {
	env = env.withDefaults()
	e, err := reserve(env, root, o)
	if err != nil {
		return SendResult{}, err
	}
	return deliver(ctx, env, root, e, true)
}

func pendingData(id string) *jsonx.Object {
	d := jsonx.NewObject()
	d.Set("pending", id)
	d.Set("changed", false)
	return d
}

// notifier returns the notification side of the round's host (herdr today) when
// its binary is installed, else why no notification can be raised.
func notifier(env Env, root string) (host.Notifier, string) {
	kind := worker.ResolveHost(root, worker.ParseHostConfig(env.config(root)), env.Getenv, env.LookPath)
	if kind == host.Solo { // the PR comment is the only channel
		return nil, "no notification: the round is solo, there is no herdr"
	}
	h := env.Host(kind)
	n := h.Capabilities().Notifier
	if n == nil {
		return nil, fmt.Sprintf("no notification: the %s host has no notification surface", kind)
	}
	if err := h.Require(); err != nil {
		return nil, "no notification: " + err.Error()
	}
	return n, ""
}

// notify raises a notification when the round's host can.
func notify(ctx context.Context, env Env, root, id string, o SendOpts, warns []string) (bool, []string) {
	n, why := notifier(env, root)
	if n == nil {
		return false, append(warns, why)
	}
	n.Notify(ctx, "rota escalation "+id, fmt.Sprintf("%s (%s)", o.Title, o.Ref()))
	return true, warns
}

// Report is one row of `check`: the stored entry plus the status as reported.
type Report struct {
	Entry  Entry
	Status string
}

// CheckResult is what a check found.
type CheckResult struct {
	Reports  []Report
	Changed  bool
	Warnings []string
}

// Check classifies escalations. With no ids it covers every stored-pending
// entry; named ids are covered whatever their status. A found answer is stored
// under the registry lock. A forge failure on one thread is a warning and the
// entry keeps its stored status.
func Check(ctx context.Context, env Env, root string, ids []string) (CheckResult, error) {
	env = env.withDefaults()
	var res CheckResult
	list := Load(root)
	var targets []Entry
	if len(ids) == 0 {
		targets = Open(list)
	} else {
		for _, id := range ids {
			found := false
			for _, e := range list {
				if e.ID == id {
					targets, found = append(targets, e), true
					break
				}
			}
			if !found {
				return res, &exitcode.Error{Exit: exitcode.ExitResolution, Message: fmt.Sprintf("no escalation %s", id)}
			}
		}
	}

	// A delivered escalation re-enters delivery only for a notification the
	// current host could raise; otherwise every check would repeat the forge work.
	canNotify := func() bool { n, _ := notifier(env, root); return n != nil }

	var forge Forge
	found := map[string]Answer{}
	for i, e := range targets {
		if !IsOpen(e) {
			continue
		}
		if e.Delivery != nil && (e.Delivery.State != DeliveryDelivered || (!e.Notified && canNotify())) {
			before := e.Object()
			recovered, recoverErr := deliver(ctx, env, root, e, false)
			e = recovered.Entry
			if e.ID == "" {
				e = targets[i]
			}
			targets[i] = e
			b, _ := jsonx.MarshalCompact(before)
			a, _ := jsonx.MarshalCompact(e.Object())
			if string(a) != string(b) {
				res.Changed = true
			}
			res.Warnings = append(res.Warnings, recovered.Warnings...)
			if recoverErr != nil {
				res.Warnings = append(res.Warnings, recoverErr.Error())
			}
			if e.Delivery.State != DeliveryDelivered {
				continue
			}
		}
		if forge == nil {
			if env.Forge == nil {
				return res, &exitcode.Error{Exit: exitcode.ExitUnavailable, Message: "no forge configured"}
			}
			f, err := env.Forge(ctx, root)
			if err != nil {
				// A classified failure (a busy lock, an unavailable tracker) keeps its exit, as in
				// delivery. A plain one is like a failed comment read: a warning, and the entry
				// keeps its stored status.
				var ee *exitcode.Error
				if out := fromTracker(err); errors.As(out, &ee) && ee.Exit != exitcode.ExitInternal {
					return res, out
				}
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s: cannot reach the forge: %v", e.ID, err))
				continue
			}
			forge = f
		}
		cs, err := comments(ctx, forge, e)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s: cannot read %s %s: %v", e.ID, e.Kind, e.Ref(), err))
			continue
		}
		a, ok, escFound := FindAnswer(cs, e.CommentID)
		if !escFound {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s: escalation comment %s is gone from %s %s, cannot tell what answers it", e.ID, e.CommentID, e.Kind, e.Ref()))
			continue
		}
		if ok {
			ans := Answer{CommentID: a.ID, Author: a.Author, Body: a.Body, SeenAt: stamp.Format(env.Now()),
				Option: ResolveOption(e.Options, e.Recommend, a.Body)}
			found[e.ID] = ans
			targets[i].Status, targets[i].Answer = StatusAnswered, &ans
		}
	}

	if len(found) > 0 {
		err := Section.Update(root, func(stored []Entry) []Entry {
			for j := range stored {
				a, hit := found[stored[j].ID]
				if !hit || !IsOpen(stored[j]) {
					continue
				}
				stored[j].Status, stored[j].Answer = StatusAnswered, &a
			}
			return stored
		})
		if err != nil {
			return res, err
		}
		res.Changed = true
	}
	now := env.Now()
	for _, e := range targets {
		res.Reports = append(res.Reports, Report{Entry: e, Status: e.Derived(now)})
	}
	return res, nil
}

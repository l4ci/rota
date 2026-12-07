package cli

import (
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/worker"
)

// Guards against a re-run filing the same items twice (#2644): a create whose
// title this project filed within createWindow is refused, and a batch holds at
// most createBatchCap records. --force lifts both.
const (
	createWindow   = 10 * time.Minute
	createBatchCap = 25
)

// The guard reads ledger.KindCreate rows: issue is the new id, detail.title the
// normalized title. The ledger is gitignored per-project state and works the
// same on the file and issue backends, so the check needs no tracker query.

// createTargeter is implemented by the umbrella backend: the sub-repo a create
// files to. Single-repo backends have one target, "".
type createTargeter interface {
	CreateTarget(in backlog.CreateInput) string
}

func createTarget(be backlog.Backend, in backlog.CreateInput) string {
	if t, ok := be.(createTargeter); ok {
		return t.CreateTarget(in)
	}
	return ""
}

func createKey(target, title string) string { return target + "\x00" + normCreateTitle(title) }

func normCreateTitle(t string) string { return strings.ToLower(strings.Join(strings.Fields(t), " ")) }

// recentCreates maps createKey (target, normalized title) to the id filed within the window.
func recentCreates(c *Ctx, root string) map[string]string {
	out := map[string]string{}
	entries, _ := ledger.Load(root)
	cutoff := c.deps().Now().Add(-createWindow)
	for _, e := range entries {
		if e.Kind == ledger.KindCreate && e.TS.After(cutoff) {
			out[createKey(e.CreateTarget(), e.CreateTitle())] = e.Issue
		}
	}
	return out
}

// checkCreateGuard refuses (exit 4) before anything is filed: a batch over the
// cap, or any title filed within the window. All-or-nothing for a batch.
func checkCreateGuard(c *Ctx, root string, be backlog.Backend, ins []backlog.CreateInput) error {
	if len(ins) > createBatchCap {
		e := Refused("batch holds %d records, over the cap of %d; split it or pass --force", len(ins), createBatchCap)
		e.Data = blockedData(nil, blockedby.BatchCap, "cap", createBatchCap)
		return e
	}
	recent := recentCreates(c, root)
	var dups []string
	for _, in := range ins {
		if id, ok := recent[createKey(createTarget(be, in), in.Title)]; ok {
			dups = append(dups, fmt.Sprintf("%s (%q)", id, in.Title))
		}
	}
	if len(dups) == 0 {
		return nil
	}
	e := Refused("already filed in the last %d minutes, nothing created: %s", int(createWindow.Minutes()), strings.Join(dups, ", "))
	e.Hint = "if the repeat is intended, pass --force"
	e.Data = blockedData(nil, blockedby.DuplicateCreate, "duplicates", dups)
	return e
}

// recordingBackend logs every Create that filed an item to the ledger, even one
// that failed a later step. A failed append
// never fails the create (the item is already filed).
type recordingBackend struct {
	backlog.Backend
	c    *Ctx
	root string
	// memo reads the round lease once for a batch; nil reads it per entry.
	memo *landing.RoundMemo
}

func (r recordingBackend) Create(in backlog.CreateInput) (backlog.CreateResult, error) {
	res, err := r.Backend.Create(in)
	// An id with an error means the item exists: log it so a retry is refused.
	if err == nil || res.ID != "" {
		worker.LedgerNoteIn(r.c.deps().workerEnv(), r.memo, r.root, ledger.Entry{Kind: ledger.KindCreate, Issue: res.ID,
			Detail: ledger.CreateDetail(normCreateTitle(in.Title), createTarget(r.Backend, in))})
	}
	return res, err
}

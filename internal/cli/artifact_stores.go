package cli

import (
	"github.com/l4ci/rota/internal/itemid"
	"strings"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/design"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/plan"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/rotatree"
)

// The one place the design, plan and proof verbs meet issues.source: each
// opens the store of its kind (files, or notes on the issue backend) and the
// verb then calls the kind's module without asking which backend it is.
// Stores that need the tracker connect on first use, so a verb that fails
// validation never reaches it.

// who is the item a verb answers for: the ID the backend resolves the typed
// one to ("F7" is "7" on the issue backend) and its type letter. A notes
// store fills it in when it resolves the item.
type who struct{ ID, Type string }

// itemNotes resolves id to its issue's notes. An unknown item is exit 3.
func itemNotes(c *Ctx, id string, w *who) func() (artifact.Notes, error) {
	return itemNotesOn(scopedBacklog(c), id, w)
}

// itemNotesOn is itemNotes on the backlog open yields.
func itemNotesOn(open backlogOpener, id string, w *who) func() (artifact.Notes, error) {
	return func() (artifact.Notes, error) {
		_, wf, cid, typ, err := itemTrackOn(open, id, "item note", backlog.FileNoteHint)
		if err != nil {
			return nil, err
		}
		*w = who{cid, typ}
		return wf, nil
	}
}

// openDesign is the design store for item id.
func openDesign(c *Ctx, id string) (design.Store, *who, error) {
	root, issue, err := modeRoot(c)
	if err != nil {
		return nil, nil, err
	}
	w := &who{ID: id, Type: itemid.ItemType(id)}
	if issue {
		open := itemNotes(c, id, w)
		return design.NewNotes(itemNoteLocks(c, root, scopedBacklog(c)), func() (artifact.Notes, error) {
			c.deps().freshReads()
			return open()
		}), w, nil
	}
	return design.Files(root), w, nil
}

// openProof is the proof store for item id.
func openProof(c *Ctx, id string) (root string, st proof.Store, w *who, err error) {
	return openProofOn(c, scopedBacklog(c), id)
}

// openProofOn is openProof for a run that already has a backlog opener.
func openProofOn(c *Ctx, backlogOf backlogOpener, id string) (root string, st proof.Store, w *who, err error) {
	root, issue, err := modeRoot(c)
	if err != nil {
		return "", nil, nil, err
	}
	w = &who{ID: id, Type: itemid.ItemType(id)}
	if issue {
		open := itemNotesOn(backlogOf, id, w)
		return root, proof.NewNotes(itemNoteLocks(c, root, backlogOf), func() (artifact.Notes, error) {
			// Update calls this under its append lock. The command may have
			// run for hours since validation read the note, and another
			// process may have appended meanwhile. Read the current note,
			// including when we waited for the append lock itself.
			c.deps().freshReads()
			return open()
		}), w, nil
	}
	return root, fileProof(root), w, nil
}

// itemNoteLocks are the locks of the item notes. In an umbrella one item goes by
// "1" and "api:1", so its lock takes the ID the backlog resolves; elsewhere the
// spelling settles it and the extra tracker read is saved.
func itemNoteLocks(c *Ctx, root string, open backlogOpener) artifact.NoteLocks {
	locks := artifact.NoteLocks{Dir: itemNoteLockDir(c, root)}
	if repos.Umbrella(root) {
		locks.Resolve = func(ref string) (string, error) {
			_, id, _, err := itemOpenOn(open, ref)
			return id, err
		}
	}
	return locks
}

// itemNoteLockDir is where item-note lockfiles live: the rota state dir under
// the git common dir, so the main checkout and every linked worktree lock the
// same file. Outside a repository it falls back to the project's .rota.
func itemNoteLockDir(c *Ctx, root string) string {
	if cd, ok := c.CommonDirOK(root); ok {
		return rotastate.Dir(cd)
	}
	return rotatree.Dir(root)
}

// openPlans is the plan store: item plans resolve their item, slice plans
// open the milestone's tracking issue.
func openPlans(c *Ctx) (root string, st plan.Store, err error) {
	root, issue, err := modeRoot(c)
	if err != nil {
		return "", nil, err
	}
	if !issue {
		return root, plan.Files(root), nil
	}
	item := func(id string) (artifact.Notes, error) {
		c.deps().freshReads()
		return itemNotes(c, id, &who{})()
	}
	slices := func() (plan.SliceStore, error) {
		c.deps().freshReads()
		be, err := issuesBackend(c)
		if err != nil {
			return nil, err
		}
		return be, nil
	}
	return root, plan.NewNotes(itemNoteLocks(c, root, scopedBacklog(c)), item, slices, func(msg string) { c.Warn("%s", msg) }), nil
}

// openItems is where plan uncertain looks for open item id.
func openItems(c *Ctx, id string) (backlog.Backend, error) {
	root, issue, err := modeRoot(c)
	if err != nil {
		return nil, err
	}
	if !issue {
		return fileBackend(root), nil
	}
	be, _, _, err := itemOpen(c, id)
	return be, err
}

// fileProof is the file-mode proof store: the proof package keeps the rows,
// the backlog says what an item is and where its sidecar lives.
func fileProof(root string) proof.Store {
	return proof.Files(proof.Sidecar{
		Path: func(id string) (string, error) {
			if !itemid.ValidID(id, itemid.FileIDDigits) {
				return "", exitcode.Errf(exitcode.ExitUsage, "ID must look like B07, F12 or T03, got %q", id)
			}
			return backlog.ProofPath(root, id), nil
		},
		Title: func(id string) (string, error) {
			_, title, found := backlog.FindOrigin(fileBackend(root).Corpus(), id)
			if !found {
				return "", exitcode.Errf(exitcode.ExitResolution, "[%s] not found in BACKLOG.md or ARCHIVE.md", id)
			}
			return title, nil
		},
		Text: func(id string) (string, bool, error) { return backlog.ProofText(root, id) },
	})
}

// proofDir is the checkout a proof of item id is about. In an umbrella that is
// the item's sub-repo: a commit of the umbrella root or of another sub-repo
// proves nothing about it, so those are refused (exit 2).
func proofDir(c *Ctx, root, id string) (string, error) {
	dir, repo, err := workDir(c, root)
	if err != nil {
		return "", err
	}
	if repo == "" && repos.Umbrella(root) {
		return "", Usage("the umbrella root has no code to prove; run it in the item's sub-repo")
	}
	if ref, err := backlog.ParseRef(id); err == nil && ref.Repo != "" && ref.Repo != repo {
		return "", Usage("%s belongs to sub-repo %s, not %s; run it there", id, ref.Repo, repo)
	}
	return dir, nil
}

// proofSha is the commit a proof row names: sha when given, else the HEAD of
// the repository at dir, "-" when there is none.
func proofSha(c *Ctx, dir, sha string) string {
	if sha = strings.Join(strings.Fields(sha), " "); sha != "" {
		return sha
	}
	res, _ := c.deps().Git(c.Context(), dir, "log", "-1", "--format=%h")
	if h := strings.TrimSpace(res.Stdout); h != "" {
		return h
	}
	return "-"
}

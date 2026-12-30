package worker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/rotatree"
)

// Verifiers identify the landing operation that ran the full commands locally.
const (
	VerifiedByBase  = "verify-base"
	VerifiedByGate  = "gate"
	VerifiedByTrain = "train"
)

// VerifiedBase records a clean local test.full pass on a landed base tree.
type VerifiedBase struct {
	Base string `json:"base"`
	// Project is the project's place below the repository top (rotatree.Place),
	// where the commands ran.
	Project      string   `json:"project,omitempty"`
	Commit       string   `json:"commit"`
	Tree         string   `json:"tree"`
	By           string   `json:"by"`
	Target       string   `json:"target"`
	At           string   `json:"at"`
	Commands     []string `json:"commands"`
	CommandsHash string   `json:"commandsHash"`
}

func commandsHash(cmds []string) string {
	b, _ := json.Marshal(cmds)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// verifiedBaseNotSaved is the note for a failed record write. The record only
// saves a later run, so it never changes a landing's verdict.
func verifiedBaseNotSaved(err error) string {
	return "VERIFIED-BASE not saved — " + err.Error()
}

func verifiedBasePath(ctx context.Context, run git.Runner, root string) (string, error) {
	cd, err := rotastate.CommonDirVia(ctx, run, root)
	if err != nil {
		return "", err
	}
	return rotastate.File(cd, "verified-base.json"), nil
}

// verifiedBaseKey is the store's key: one record per base and project. A ref
// holds no colon.
func verifiedBaseKey(base, project string) string {
	if project == "" {
		return base
	}
	return base + ":" + project
}

// verifiedBaseOf picks the record of base for the project at root. ok is false
// for a missing or incomplete one.
func verifiedBaseOf(records map[string]VerifiedBase, root, base string) (rec VerifiedBase, ok bool) {
	project := rotatree.Place(root)
	rec = records[verifiedBaseKey(base, project)]
	return rec, rec.Base == base && rec.Project == project && rec.Commit != "" && rec.Tree != "" && rec.By != "" && len(rec.Commands) > 0 && rec.CommandsHash == commandsHash(rec.Commands)
}

// RecordVerifiedBase writes under the caller's land lock. Records for other
// base branches and projects survive, and every worktree shares the common-dir state. A read
// error writes nothing, so valid records are never dropped; a corrupt store
// holds no readable record and is replaced.
func RecordVerifiedBase(ctx context.Context, run git.Runner, root string, rec VerifiedBase) error {
	p, err := verifiedBasePath(ctx, run, root)
	if err != nil {
		return err
	}
	records, _, err := fsio.ReadJSON[map[string]VerifiedBase](p)
	if err != nil && !errors.Is(err, fsio.ErrUnreadable) {
		return err
	}
	if records == nil {
		records = map[string]VerifiedBase{}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return err
	}
	rec.CommandsHash = commandsHash(rec.Commands)
	rec.Project = rotatree.Place(root)
	records[verifiedBaseKey(rec.Base, rec.Project)] = rec
	return fsio.WriteJSONAtomic(p, records)
}

// MatchVerifiedBase compares the checked-out tree and current full commands with
// the record of the project at root, in any worktree.
// Missing or corrupt optional state is a miss, never evidence of verification.
func MatchVerifiedBase(ctx context.Context, run git.Runner, root, base string, full []string) (VerifiedBase, bool, string, error) {
	p, err := verifiedBasePath(ctx, run, root)
	if err != nil {
		return VerifiedBase{}, false, "", err
	}
	records, found, err := fsio.ReadJSON[map[string]VerifiedBase](p)
	rec, ok := verifiedBaseOf(records, root, base)
	if err != nil || !found || !ok || rec.At == "" {
		return VerifiedBase{}, false, "no-record", nil
	}
	if rec.CommandsHash != commandsHash(full) {
		return rec, false, "commands-changed", nil
	}
	r, err := run(ctx, root, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return rec, false, "", err
	}
	if r.ExitCode != 0 {
		return rec, false, "", fmt.Errorf("git rev-parse HEAD^{tree}: %s", strings.TrimSpace(r.Stderr))
	}
	if strings.TrimSpace(r.Stdout) != rec.Tree {
		return rec, false, "tree-moved", nil
	}
	return rec, true, "", nil
}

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
)

// Verifiers identify the landing operation that ran the full commands locally.
const (
	VerifiedByBase  = "verify-base"
	VerifiedByGate  = "gate"
	VerifiedByTrain = "train"
)

// VerifiedBase records a clean local test.full pass on a landed base tree.
type VerifiedBase struct {
	Base         string   `json:"base"`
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

// RecordVerifiedBase writes under the caller's land lock. Records for other
// base branches survive, and every worktree shares the common-dir state. A read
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
	records[rec.Base] = rec
	return fsio.WriteJSONAtomic(p, records)
}

// MatchVerifiedBase compares the checked-out tree and current full commands.
// Missing or corrupt optional state is a miss, never evidence of verification.
func MatchVerifiedBase(ctx context.Context, run git.Runner, root, base string, full []string) (VerifiedBase, bool, string, error) {
	p, err := verifiedBasePath(ctx, run, root)
	if err != nil {
		return VerifiedBase{}, false, "", err
	}
	records, found, err := fsio.ReadJSON[map[string]VerifiedBase](p)
	rec, ok := records[base]
	if err != nil || !found || !ok || rec.Base != base || rec.Commit == "" || rec.Tree == "" || rec.By == "" || rec.At == "" || len(rec.Commands) == 0 || rec.CommandsHash != commandsHash(rec.Commands) {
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

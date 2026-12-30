// Package knowledge ports the KNOWLEDGE.md helpers (hv-knowledge-*): topic
// reads, bullet writes, the tier sidecar and the contradiction queue. It is
// ported from the earlier shell and Python helpers, which no longer ship.
package knowledge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
)

// Umbrella is the scope name of the project-level files.
const Umbrella = "umbrella"

// ErrScope is wrapped by every scope-resolution failure, so callers can map
// it to the resolution exit code.
var ErrScope = errors.New("scope")

// Store locates the knowledge files of one project. Root is the project root
// (the directory holding .rota/); Repos maps registered sub-repo names to their
// absolute paths and is empty outside umbrella mode.
type Store struct {
	Root  string
	Repos map[string]string
	// Now is the clock that stamps instants (a contradiction's loggedAt); nil is
	// the wall clock.
	Now func() time.Time
	// Today is the clock that dates new entries; nil falls back to Now.
	Today func() time.Time
	// Git finds the main checkout, whose .rota/ holds the hit buffer of every
	// worktree; nil keeps the buffer under Root.
	Git git.Runner
	// Config returns the merged project config; nil is no config (the schema defaults).
	Config func(root string) any
}

// config is the project config through the Config seam.
func (s Store) config() any {
	if s.Config != nil {
		return s.Config(s.Root)
	}
	return nil
}

// now is the Store's clock; nil is the wall clock.
func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// today is the YYYY-MM-DD date stamped on what Store writes.
func (s Store) today() string {
	if s.Today != nil {
		return stamp.Date(s.Today())
	}
	return stamp.Date(s.now())
}

// check validates a sub-repo scope against the registry.
func (s Store) check(scope string) error {
	if scope == "" || scope == Umbrella {
		return nil
	}
	if len(s.Repos) == 0 {
		return fmt.Errorf("%w: sub-repo scope '%s' requested but umbrella mode is off (no sub-repos registered); run rota init from the umbrella root", ErrScope, scope)
	}
	if _, ok := s.Repos[scope]; !ok {
		names := strutil.SortedKeys(s.Repos)
		return fmt.Errorf("%w: sub-repo '%s' not registered in .rota/repos.json; registered: %s", ErrScope, scope, strings.Join(names, ", "))
	}
	return nil
}

// dir is the directory holding the scope's knowledge files.
func (s Store) dir(scope string) string {
	if scope == "" || scope == Umbrella {
		return rotatree.Dir(s.Root)
	}
	return rotatree.File(s.Root, rotatree.KnowledgeDir, scope)
}

// KnowledgePath is the KNOWLEDGE.md of scope. The directory is not created:
// writers create it when they write.
func (s Store) KnowledgePath(scope string) (string, error) {
	if err := s.check(scope); err != nil {
		return "", err
	}
	return filepath.Join(s.dir(scope), rotatree.KnowledgeFile), nil
}

// TierPath is the knowledge-tier.json sidecar of scope.
func (s Store) TierPath(scope string) (string, error) {
	if err := s.check(scope); err != nil {
		return "", err
	}
	return filepath.Join(s.dir(scope), rotatree.KnowledgeTier), nil
}

// ReadFile returns the file's text with newlines normalized (fsio.ReadUserText),
// or "" when it does not exist.
func ReadFile(path string) (string, error) {
	t, err := fsio.ReadUserText(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	return t, err
}

// writeText writes text atomically, creating the parent directory first.
func writeText(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	return fsio.WriteFileAtomic(path, []byte(text))
}

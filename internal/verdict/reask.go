package verdict

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/rotatree"
)

// MaxReasks is how many times a reviewer session is asked to resend a block
// `verdict add` rejected. The block failing to parse is a formatting slip: the
// same session still holds the review, so a short error re-emits it without
// redoing the work. A second malformed block means the session cannot fix it.
const MaxReasks = 1

// Reasked reports whether a malformed block of this kind is re-asked. Only an
// in-process reviewer session can be resumed: the QA agent and the behaviour
// gate fix their own bodies, and the cross-harness reviewer is a one-shot
// external run (`--no-session-persistence`), so none of them has a session to
// re-ask.
func Reasked(kind string) bool { return slices.Contains(reaskedKinds, kind) }

var reaskedKinds = reaskKinds(LensKinds)

// reaskKinds is the re-asked set: the core reviews, every lens and the second
// opinion. A new lens is re-asked without a second list to edit.
func reaskKinds(lenses []string) []string {
	out := slices.Clone(coreReviewKinds)
	out = append(out, lenses...)
	return append(out, SecondOpinion, ReviewCombined)
}

// ReaskPath is the per-developer count of rejected blocks, keyed by branch and
// kind. It sits under .rota/review/, which is gitignored.
func ReaskPath(root string) string {
	return rotatree.File(root, "review", "reask.json")
}

func reaskKey(key, kind string) string { return key + "|" + kind }

func updateReasks(root string, mutate func(map[string]int)) error {
	p := ReaskPath(root)
	if err := os.MkdirAll(filepath.Dir(p), 0o777); err != nil {
		return err
	}
	return fsio.Locked(p, fsio.LockTimeout, func() error {
		m := map[string]int{}
		if b, err := os.ReadFile(p); err == nil {
			// A count file that does not parse is a lost count, not a refusal.
			_ = json.Unmarshal(b, &m)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		mutate(m)
		if len(m) == 0 {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return nil
		}
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		return fsio.WriteFileAtomic(p, b)
	})
}

// NoteMalformed counts one more rejected block for the branch and kind and
// returns the count including it. The count is per error message: a block that
// fails on a different field than the last one was fixed in between (by the
// reviewer or by the orchestrator's own file), so it starts a fresh count. Only
// the same rejection repeated is a loop that a further re-ask cannot end.
func NoteMalformed(root, key, kind, msg string) (int, error) {
	var n int
	err := updateReasks(root, func(m map[string]int) {
		cur := reaskKey(key, kind) + "|" + msg
		for k := range m {
			if k != cur && strings.HasPrefix(k, reaskKey(key, kind)+"|") {
				delete(m, k)
			}
		}
		m[cur]++
		n = m[cur]
	})
	return n, err
}

// ClearMalformed drops the count once a block for the branch and kind records.
func ClearMalformed(root, key, kind string) error {
	return updateReasks(root, func(m map[string]int) {
		for k := range m {
			if strings.HasPrefix(k, reaskKey(key, kind)+"|") {
				delete(m, k)
			}
		}
	})
}

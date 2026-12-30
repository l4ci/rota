package knowledge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/bulletfmt"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/section"
)

// HitsFile is the gitignored, per-developer buffer of hits not yet folded into
// the tracked sidecar. A hit appends one JSON line here instead of rewriting
// knowledge-tier.json, so consulting a bullet never dirties the tree (#1290);
// `rota knowledge tier fold` applies the buffer to the sidecar.
const HitsFile = "knowledge-hits.jsonl"

type pendingHit struct {
	Topic string `json:"topic"`
	Title string `json:"title"`
	Date  string `json:"date"`
}

// ErrLinkedWorktree: a fold in a linked worktree would move the hits of every
// checkout into one branch's sidecar.
var ErrLinkedWorktree = errors.New("linked worktree")

// hitsRoot is the project root whose .rota/ holds the hit buffer: this project
// in the main checkout, because a linked worktree's own .rota/ is deleted with
// it. Root itself when there is no git repository or no .rota/ over there.
func (s Store) hitsRoot() string {
	if s.Git == nil {
		return s.Root
	}
	ctx := context.Background()
	main, ok, err := rotastate.MainCheckoutVia(ctx, s.Git, s.Root)
	if err != nil || !ok {
		return s.Root
	}
	// A project below the repository top keeps its place in the main checkout.
	prefix, err := s.Git(ctx, s.Root, "rev-parse", "--show-prefix")
	if err != nil || prefix.ExitCode != 0 {
		return s.Root
	}
	root := filepath.Join(main, strings.TrimSpace(prefix.Stdout))
	there, err := os.Stat(rotatree.Dir(root))
	if err != nil || !there.IsDir() {
		return s.Root
	}
	if here, err := os.Stat(rotatree.Dir(s.Root)); err == nil && os.SameFile(here, there) {
		return s.Root
	}
	return root
}

// HitsPath is the hit buffer of scope, one per repository (see hitsRoot).
func (s Store) HitsPath(scope string) (string, error) {
	if err := s.check(scope); err != nil {
		return "", err
	}
	return filepath.Join(Store{Root: s.hitsRoot()}.dir(scope), HitsFile), nil
}

// readPending returns the buffered hits in order and how many lines it
// skipped. A missing file is empty and a non-blank line that does not parse is
// skipped, so one torn append loses one hit; the count lets the fold say so.
func readPending(path string) ([]pendingHit, int, error) {
	return fsio.ReadJSONL(path, func(h *pendingHit) bool { return h.Topic != "" && h.Title != "" })
}

func appendPending(path string, h pendingHit) error {
	return fsio.AppendJSONL(path, h)
}

// bumpHit registers one hit on sc in memory and promotes a provisional bullet
// at the threshold unless the pair is queued as a contradiction.
func bumpHit(sc *Sidecar, h pendingHit, threshold int, contradicted map[[2]string]bool) (e Entry, promoted, blocked bool, err error) {
	e, err = sc.Bump(h.Topic, h.Title, h.Date)
	if err != nil {
		return e, false, false, err
	}
	if e.Tier == Provisional && e.Hits >= threshold {
		if contradicted[contraKey(h.Topic, h.Title)] {
			return e, false, true, nil
		}
		if err := sc.Promote(h.Topic, h.Title); err != nil {
			return e, false, false, err
		}
		e.Tier = Confirmed
		promoted = true
	}
	return e, promoted, false, nil
}

// hitOwners maps a hit's identity to the title its bullet has now.
type hitOwners map[[2]string]string

// hitOwners reads scope's current bullets. A hit is checked against its bullet
// when it is buffered and again here, because a pull can remove or retitle the
// bullet in between.
func (s Store) hitOwners(scope string) (hitOwners, error) {
	km, err := s.KnowledgePath(scope)
	if err != nil {
		return nil, err
	}
	content, err := ReadFile(km)
	if err != nil {
		return nil, err
	}
	m := hitOwners{}
	for _, t := range section.Topics(content) {
		for _, b := range bulletfmt.Bullets(t.Body) {
			if folded := contraKey(t.Name, b.Title); m[folded] == "" {
				m[folded] = b.Title
			}
			m[[2]string{t.Name, b.Title}] = b.Title // an exact title wins over a case variant
		}
	}
	return m, nil
}

// resolve gives h the stored title of its bullet; false means no bullet holds it.
func (m hitOwners) resolve(h pendingHit) (pendingHit, bool) {
	title := m[[2]string{h.Topic, h.Title}]
	if title == "" {
		title = m[contraKey(h.Topic, h.Title)]
	}
	if title == "" {
		return h, false
	}
	h.Title = title
	return h, true
}

func (s Store) contradicted() (map[[2]string]bool, error) {
	list, err := s.Contradictions()
	if err != nil {
		return nil, err
	}
	m := map[[2]string]bool{}
	for _, c := range list {
		m[contraKey(c.Topic, c.Title)] = true
	}
	return m, nil
}

// foldedKey is the receipt for a claimed buffer whose safe hits are applied.
// A string names a fully applied file; an object also preserves deferred hits
// until the claimed file is rewritten. Reads and recovery never replay safe hits.
const foldedKey = "foldedBuffer"

const claimedSuffix = ".folding"

// claimedBuffers lists the buffers a fold claimed and has not yet removed. It
// lists the directory and matches names as strings: a glob on the absolute
// path would read [, * or ? in the repo path as a pattern and miss the buffer.
func claimedBuffers(hp string) ([]string, error) {
	dir, prefix := filepath.Dir(hp), filepath.Base(hp)+"."
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if len(n) > len(prefix)+len(claimedSuffix) && strings.HasPrefix(n, prefix) && strings.HasSuffix(n, claimedSuffix) {
			out = append(out, filepath.Join(dir, n))
		}
	}
	return out, nil
}

func foldedMark(sc *Sidecar) string {
	v, _ := sc.obj.Get(foldedKey)
	if o, ok := v.(*jsonx.Object); ok {
		v, _ = o.Get("name")
	}
	name, _ := v.(string)
	return name
}

// foldedPending is the remainder of a partially applied claimed buffer.
// Keeping it in the same atomic write as the hit counts makes rewriting that
// buffer recoverable: reads use this remainder until the receipt is cleared.
func foldedPending(sc *Sidecar) ([]pendingHit, error) {
	v, _ := sc.obj.Get(foldedKey)
	o, ok := v.(*jsonx.Object)
	if !ok {
		// The legacy string receipt applied the whole file.
		return nil, nil
	}
	v, found := o.Get("pending")
	if !found {
		return nil, fmt.Errorf("%s: foldedBuffer receipt has no pending hits", sc.path)
	}
	raw, err := jsonx.MarshalCompact(v)
	if err != nil {
		return nil, err
	}
	var hits []pendingHit
	if err := json.Unmarshal(raw, &hits); err != nil {
		return nil, fmt.Errorf("%s: invalid foldedBuffer pending hits: %w", sc.path, err)
	}
	for _, h := range hits {
		if h.Topic == "" || h.Title == "" {
			return nil, fmt.Errorf("%s: invalid foldedBuffer pending owner", sc.path)
		}
	}
	return hits, nil
}

func retainPending(path string, hits []pendingHit) error {
	if len(hits) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	var b strings.Builder
	for _, h := range hits {
		raw, err := json.Marshal(h)
		if err != nil {
			return err
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return fsio.WriteFileAtomic(path, []byte(b.String()))
}

// finishFold rewrites the claimed buffer before clearing its receipt. A crash
// between the two leaves an idempotent rewrite, not a replay of applied hits.
func finishFold(path, claimed string, pending []pendingHit) error {
	if err := retainPending(claimed, pending); err != nil {
		return err
	}
	return Update(path, func(sc *Sidecar) (bool, error) {
		if foldedMark(sc) != filepath.Base(claimed) {
			return false, fmt.Errorf("%s: foldedBuffer receipt changed during recovery", path)
		}
		sc.obj.Delete(foldedKey)
		return true, nil
	})
}

// unfoldedHits is every buffered hit the sidecar does not yet hold: claimed
// buffers it has not marked folded, then the live buffer.
func unfoldedHits(sc *Sidecar, hp string) ([]pendingHit, error) {
	claimed, err := claimedBuffers(hp)
	if err != nil {
		return nil, err
	}
	out, err := foldedPending(sc)
	if err != nil {
		return nil, err
	}
	for _, c := range claimed {
		if filepath.Base(c) == foldedMark(sc) {
			continue
		}
		hits, _, err := readPending(c)
		if err != nil {
			return nil, err
		}
		out = append(out, hits...)
	}
	live, _, err := readPending(hp)
	if err != nil {
		return nil, err
	}
	return append(out, live...), nil
}

// effective is scope's sidecar as it reads once the buffered hits are folded
// in: nothing is written, so reads stay clean.
func (s Store) effective(scope string) (*Sidecar, error) {
	p, err := s.TierPath(scope)
	if err != nil {
		return nil, err
	}
	sc, err := LoadSidecar(p)
	if err != nil {
		return nil, err
	}
	hp, err := s.HitsPath(scope)
	if err != nil {
		return nil, err
	}
	hits, err := unfoldedHits(sc, hp)
	if err != nil {
		return nil, err
	}
	if len(hits) > 0 {
		cm, err := s.contradicted()
		if err != nil {
			return nil, err
		}
		owners, err := s.hitOwners(scope)
		if err != nil {
			return nil, err
		}
		for _, h := range hits {
			h, owned := owners.resolve(h)
			if !owned {
				continue // the fold drops it
			}
			if err := sc.checkIdentity(h.Topic, h.Title); err != nil {
				// Leave this hit buffered; a read of its owner still refuses through Get.
				// Replaying it must not prevent an unrelated key from being read.
				continue
			}
			if _, _, _, err := bumpHit(sc, h, s.PromoteThreshold(), cm); err != nil {
				return nil, err
			}
		}
	}
	return sc, nil
}

// FoldResult reports FoldHits.
type FoldResult struct {
	Hits    int  // buffered hits applied
	Changed bool // the tracked sidecar was rewritten
	Skipped int  // buffer lines dropped as malformed
	Dropped int  // hits dropped because no bullet holds their title
}

// claim renames the live buffer to a uniquely named claimed file, so hits
// appended from here on land in a fresh buffer instead of being removed with
// the folded one. Claiming must stay atomic: a rename failure leaves the
// live buffer in place. It returns "" when there is no live buffer.
func claim(hp string) (string, error) {
	var nonce [6]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	dst := hp + "." + hex.EncodeToString(nonce[:]) + claimedSuffix
	if err := os.Rename(hp, dst); os.IsNotExist(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return dst, nil
}

// foldBeforeEdit folds the hits an edit of a bullet's identity or tier would
// strand. A linked worktree leaves the shared buffer to the main checkout's fold.
func (s Store) foldBeforeEdit(scope string) error {
	if _, err := s.FoldHits(scope); err != nil && !errors.Is(err, ErrLinkedWorktree) {
		return err
	}
	return nil
}

// refuseSharedHits refuses in a linked worktree while the main checkout's
// buffer holds hits for the bullet with this stored title.
func (s Store) refuseSharedHits(scope, topic, title string) error {
	root := s.hitsRoot()
	if root == s.Root {
		return nil
	}
	p, err := s.TierPath(scope)
	if err != nil {
		return err
	}
	sc, err := LoadSidecar(p)
	if err != nil {
		return err
	}
	hp, err := s.HitsPath(scope)
	if err != nil {
		return err
	}
	hits, err := unfoldedHits(sc, hp)
	if err != nil {
		return err
	}
	owners, err := s.hitOwners(scope)
	if err != nil {
		return err
	}
	for _, h := range hits {
		if h, owned := owners.resolve(h); owned && h.Topic == topic && h.Title == title {
			return fmt.Errorf("%w: buffered hits for '%s' would promote it again; set the tier in the main checkout: %s", ErrLinkedWorktree, title, root)
		}
	}
	return nil
}

// FoldHits applies hits whose owners are unambiguous, drops hits no bullet
// holds and keeps the ambiguous ones buffered for repair. It reads KNOWLEDGE.md
// without its lock, which the identity edits that call it already hold. A
// receipt atomically records applied counts and any remainder before the claimed
// file is rewritten; recovery never replays the applied hits or loses the
// remainder. A linked worktree is refused with ErrLinkedWorktree.
func (s Store) FoldHits(scope string) (FoldResult, error) {
	var res FoldResult
	p, err := s.TierPath(scope)
	if err != nil {
		return res, err
	}
	if root := s.hitsRoot(); root != s.Root {
		return res, fmt.Errorf("%w: hits are folded in the main checkout, not in a linked worktree; run the fold in %s", ErrLinkedWorktree, root)
	}
	hp, err := s.HitsPath(scope)
	if err != nil {
		return res, err
	}
	if _, err := os.Stat(hp); os.IsNotExist(err) {
		if left, _ := claimedBuffers(hp); len(left) == 0 {
			return res, nil // nothing buffered: take no lock, leave no lockfile
		}
	}
	err = fsio.Locked(hp, fsio.LockTimeout, func() error {
		if _, err := claim(hp); err != nil {
			return err
		}
		claimed, err := claimedBuffers(hp)
		if err != nil || len(claimed) == 0 {
			return err
		}
		sc, err := LoadSidecar(p)
		if err != nil {
			return err
		}
		if name := foldedMark(sc); name != "" {
			// A receipt is a basename in this buffer's directory, never an arbitrary path.
			prefix := filepath.Base(hp) + "."
			if filepath.Base(name) != name || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, claimedSuffix) || len(name) <= len(prefix)+len(claimedSuffix) {
				return fmt.Errorf("%s: invalid foldedBuffer name %q", p, name)
			}
			remaining, err := foldedPending(sc)
			if err != nil {
				return err
			}
			if err := finishFold(p, filepath.Join(filepath.Dir(hp), name), remaining); err != nil {
				return err
			}
			res.Changed = true
		}
		// Recovery may have removed a completed file or retained only its remainder.
		pending, err := claimedBuffers(hp)
		if err != nil {
			return err
		}
		cm, err := s.contradicted()
		if err != nil {
			return err
		}
		owners, err := s.hitOwners(scope)
		if err != nil {
			return err
		}
		th := s.PromoteThreshold()
		for _, c := range pending {
			name := filepath.Base(c)
			hits, skipped, err := readPending(c)
			if err != nil {
				return err
			}
			res.Skipped += skipped
			var applied int
			var remaining []pendingHit
			if err := Update(p, func(sc *Sidecar) (bool, error) {
				for _, h := range hits {
					h, owned := owners.resolve(h)
					if err := sc.checkIdentity(h.Topic, h.Title); err != nil {
						remaining = append(remaining, h)
						continue
					}
					if !owned {
						res.Dropped++
						continue
					}
					if _, _, _, err := bumpHit(sc, h, th, cm); err != nil {
						return false, err
					}
					applied++
				}
				if applied == 0 {
					return false, nil
				}
				if len(remaining) == 0 {
					sc.obj.Set(foldedKey, name)
				} else {
					receipt := jsonx.NewObject()
					receipt.Set("name", name)
					receipt.Set("pending", remaining)
					sc.obj.Set(foldedKey, receipt)
				}
				return true, nil
			}); err != nil {
				return err
			}
			if applied == 0 {
				// No counts changed, so retaining this subset needs no sidecar receipt.
				if err := retainPending(c, remaining); err != nil {
					return err
				}
				continue
			}
			res.Hits += applied
			res.Changed = true
			if err := finishFold(p, c, remaining); err != nil {
				return err
			}
		}
		return nil
	})
	return res, err
}

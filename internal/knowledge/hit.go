package knowledge

import (
	"encoding/json"
	"fmt"
	"github.com/l4ci/rota/internal/stamp"
	"os"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/bulletedit"
	"github.com/l4ci/rota/internal/bulletfmt"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/section"
)

// HitResult reports Hit.
type HitResult struct {
	Entry            Entry
	Promoted         bool
	PromotionBlocked bool
	Changed          bool
}

// PromoteThreshold reads learn.promoteThreshold from the project config. A
// value below 1 or not an integer gives the schema default.
func (s Store) PromoteThreshold() int {
	return config.IntOr(s.config(), "learn.promoteThreshold", 1, config.MaxInt)
}

// Hit registers that a bullet was consulted: it counts one hit and promotes a
// provisional bullet to confirmed once hits reach the threshold, unless the
// pair sits in the contradiction queue. Glossary terms are never tiered, so a
// Glossary hit changes nothing. The hit lands in the gitignored buffer, not the
// tracked sidecar; the result is what the sidecar reads once the buffer is
// folded (`rota knowledge tier fold`).
func (s Store) Hit(scope, topic, title string) (HitResult, error) {
	if !tiered(topic) {
		return HitResult{Entry: Entry{Topic: topic, Title: title, Tier: Provisional}}, nil
	}
	hp, err := s.HitsPath(scope)
	if err != nil {
		return HitResult{}, err
	}
	km, err := s.KnowledgePath(scope)
	if err != nil {
		return HitResult{}, err
	}
	var res HitResult
	// Keep the owner in place through append, in the same markdown-then-buffer
	// lock order as identity edits that fold hits before changing the owner.
	err = lockFiles([]string{km, hp}, func() error {
		sc, err := s.effective(scope)
		if err != nil {
			return err
		}
		cm, err := s.contradicted()
		if err != nil {
			return err
		}
		t, err := s.openTopic(scope, km, topic, true)
		if err != nil {
			return err
		}
		_, err = bulletedit.Hit(t, title, func(stored string) error {
			h := pendingHit{Topic: topic, Title: stored, Date: s.today()}
			res.Entry, res.Promoted, res.PromotionBlocked, err = bumpHit(sc, h, s.PromoteThreshold(), cm)
			if err != nil {
				return err
			}
			res.Changed = true
			return appendPending(hp, h)
		})
		return err
	})
	return res, err
}

// storedTitle is the title the one bullet under topic carries, by the shared
// title rule; tier verbs use it to key their records.
func (s Store) storedTitle(scope, topic, title string) (string, error) {
	km, err := s.KnowledgePath(scope)
	if err != nil {
		return "", err
	}
	t, err := s.openTopic(scope, km, topic, true)
	if err != nil {
		return "", err
	}
	return bulletedit.Hit(t, title, func(string) error { return nil })
}

// contraKey is how a queue entry and a bullet meet: the topic exactly, the
// title as bulletfmt.ResolveTitle reads it (case and surrounding space ignored).
func contraKey(topic, title string) [2]string {
	return [2]string{topic, strings.ToLower(strings.TrimSpace(title))}
}

// Contradiction is one pending entry of the queue.
type Contradiction struct{ Topic, Title, Text, LoggedAt string }

func (s Store) queuePath() string {
	return rotatree.File(s.Root, "knowledge-contradictions.json")
}

// loadQueue reads the queue; a missing file is an empty queue, a version
// other than 1 is an error.
func (s Store) loadQueue() (*jsonx.Object, []any, error) {
	var doc *jsonx.Object
	raw, err := os.ReadFile(s.queuePath())
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return nil, nil, err
	default:
		v, err := jsonx.Decode(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", filepath.Base(s.queuePath()), err)
		}
		if doc, _ = v.(*jsonx.Object); doc == nil {
			return nil, nil, fmt.Errorf("%s: not a JSON object", filepath.Base(s.queuePath()))
		}
	}
	if doc == nil {
		doc = jsonx.NewObject()
		doc.Set("version", json.Number("1"))
		doc.Set("pending", []any{})
		return doc, []any{}, nil
	}
	if err := checkVersion(s.queuePath(), doc); err != nil {
		return nil, nil, err
	}
	pv, _ := doc.Get("pending")
	pending, _ := pv.([]any)
	if pending == nil {
		pending = []any{}
	}
	return doc, pending, nil
}

func entryString(o *jsonx.Object, k string) string {
	v, _ := o.Get(k)
	s, _ := v.(string)
	return s
}

// Contradictions lists the pending queue in order.
func (s Store) Contradictions() ([]Contradiction, error) {
	_, pending, err := s.loadQueue()
	if err != nil {
		return nil, err
	}
	out := []Contradiction{}
	for _, p := range pending {
		if o, ok := p.(*jsonx.Object); ok {
			out = append(out, Contradiction{entryString(o, "topic"), entryString(o, "title"), entryString(o, "correctionText"), entryString(o, "loggedAt")})
		}
	}
	return out, nil
}

// HasContradiction reports whether (topic, title) is in the queue.
func (s Store) HasContradiction(topic, title string) (bool, error) {
	list, err := s.Contradictions()
	if err != nil {
		return false, err
	}
	for _, c := range list {
		if contraKey(c.Topic, c.Title) == contraKey(topic, title) {
			return true, nil
		}
	}
	return false, nil
}

// AddContradiction appends an entry (no dedup) and returns the queue length.
func (s Store) AddContradiction(topic, title, text string) (int, error) {
	n := 0
	err := fsio.Locked(s.queuePath(), fsio.LockTimeout, func() error {
		doc, pending, err := s.loadQueue()
		if err != nil {
			return err
		}
		e := jsonx.NewObject()
		e.Set("topic", topic)
		e.Set("title", title)
		e.Set("correctionText", text)
		e.Set("loggedAt", stamp.Format(s.now()))
		pending = append(pending, e)
		doc.Set("pending", pending)
		n = len(pending)
		return s.saveQueue(doc)
	})
	return n, err
}

// ClearContradictions empties the queue and returns how many entries it held.
// It rewrites the file even when the queue was empty.
func (s Store) ClearContradictions() (int, error) {
	n := 0
	err := fsio.Locked(s.queuePath(), fsio.LockTimeout, func() error {
		doc, pending, err := s.loadQueue()
		if err != nil {
			return err
		}
		n = len(pending)
		doc.Set("pending", []any{})
		return s.saveQueue(doc)
	})
	return n, err
}

// ClearContradiction drops every entry for (topic, title), keeps the rest in
// order and returns how many it dropped.
func (s Store) ClearContradiction(topic, title string) (int, error) {
	n := 0
	err := fsio.Locked(s.queuePath(), fsio.LockTimeout, func() (err error) {
		n, err = s.clearContradiction(topic, title)
		return err
	})
	return n, err
}

// clearContradiction is ClearContradiction for a caller holding the queue lock.
func (s Store) clearContradiction(topic, title string) (int, error) {
	doc, pending, err := s.loadQueue()
	if err != nil {
		return 0, err
	}
	n := 0
	kept := []any{}
	for _, p := range pending {
		if o, ok := p.(*jsonx.Object); ok && contraKey(entryString(o, "topic"), entryString(o, "title")) == contraKey(topic, title) {
			n++
			continue
		}
		kept = append(kept, p)
	}
	if n == 0 {
		return 0, nil
	}
	doc.Set("pending", kept)
	return n, s.saveQueue(doc)
}

func (s Store) saveQueue(doc *jsonx.Object) error {
	return writeJSON(s.queuePath(), doc)
}

// dropContradictions drops the pending concerns of a bullet the edit deletes.
// The queue is one file for every scope and matches by topic and title alone,
// so the entries stay while any bullet, here or in another scope, still holds
// that pair. The caller holds the markdown lock; the queue lock covers the
// edit and the rewrite, as in rekeyContradictions.
func (s Store) dropContradictions(scope, topic, title string, edit func() error) error {
	return fsio.Locked(s.queuePath(), fsio.LockTimeout, func() error {
		if err := edit(); err != nil {
			return err
		}
		own, others, err := s.topicTitles(scope, topic)
		if err != nil {
			return err
		}
		if key := contraKey(topic, title); own[key] || others[key] {
			return nil
		}
		_, err = s.clearContradiction(topic, title)
		return err
	})
}

// rekeyContradictions keeps pending concerns with an identity edit in scope.
// The queue is one file for every scope and blocks by topic and title alone, so
// a concern whose old identity another scope still holds stays in place, and
// the bullet edited in scope gets a copy under its new identity. The caller
// holds the markdown lock; take the queue lock before reading and keep it
// through the edit and rewrite so an append or selective clear cannot be
// overwritten. Every identity edit takes it, so the other scopes' markdown
// cannot be re-keyed meanwhile, and their locks are not needed.
// An empty fromTitle selects the whole topic; an empty toTitle keeps each title.
func (s Store) rekeyContradictions(scope, fromTopic, fromTitle, toTopic, toTitle string, edit func() error) error {
	return fsio.Locked(s.queuePath(), fsio.LockTimeout, func() error {
		doc, pending, err := s.loadQueue()
		if err != nil {
			return err
		}
		// Read the owners before the edit moves the old identity.
		own, others, err := s.topicTitles(scope, fromTopic)
		if err != nil {
			return err
		}
		if err := edit(); err != nil {
			return err
		}
		next := []any{}
		changed := false
		for _, p := range pending {
			next = append(next, p)
			o, ok := p.(*jsonx.Object)
			if !ok || entryString(o, "topic") != fromTopic {
				continue
			}
			old := contraKey(fromTopic, entryString(o, "title"))
			if fromTitle != "" && old != contraKey(fromTopic, fromTitle) {
				continue
			}
			title := entryString(o, "title")
			if toTitle != "" {
				title = toTitle
			}
			if others[old] {
				// The entry stays. A copy is due only for a bullet of scope that
				// the entry no longer reaches.
				if !own[old] || contraKey(toTopic, title) == old {
					continue
				}
				c := jsonx.NewObject()
				for _, k := range o.Keys() {
					v, _ := o.Get(k)
					c.Set(k, v)
				}
				o = c
				next = append(next, o)
			}
			o.Set("topic", toTopic)
			o.Set("title", title)
			changed = true
		}
		if !changed {
			return nil
		}
		doc.Set("pending", next)
		return s.saveQueue(doc)
	})
}

// topicTitles is the queue keys of the bullets under topic: those scope holds,
// and those any other scope holds.
func (s Store) topicTitles(scope, topic string) (own, others map[[2]string]bool, err error) {
	own, others = map[[2]string]bool{}, map[[2]string]bool{}
	if scope == "" {
		scope = Umbrella
	}
	scopes := []string{Umbrella}
	for name := range s.Repos {
		scopes = append(scopes, name)
	}
	for _, sc := range scopes {
		km, err := s.KnowledgePath(sc)
		if err != nil {
			return nil, nil, err
		}
		content, err := ReadFile(km)
		if err != nil {
			return nil, nil, err
		}
		start, end, ok := section.Find(content, topic)
		if !ok {
			continue
		}
		into := others
		if sc == scope {
			into = own
		}
		for _, b := range bulletfmt.Bullets(content[start:end]) {
			into[contraKey(topic, b.Title)] = true
		}
	}
	return own, others, nil
}

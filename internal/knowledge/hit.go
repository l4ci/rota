package knowledge

import (
	"encoding/json"
	"fmt"
	"github.com/l4ci/rota/internal/stamp"
	"os"
	"path/filepath"
	"strings"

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
		title, err = s.storedTitle(scope, topic, title)
		if err != nil {
			return err
		}
		h := pendingHit{Topic: topic, Title: title, Date: s.today()}
		res.Entry, res.Promoted, res.PromotionBlocked, err = bumpHit(sc, h, s.PromoteThreshold(), cm)
		if err != nil {
			return err
		}
		res.Changed = true
		return appendPending(hp, h)
	})
	return res, err
}

// storedTitle is the title the one bullet under topic carries, found by the
// shared title rule (bulletfmt.ResolveTitle): it refuses a title that names no
// bullet, as the external store's Hit does, so a typo cannot leave an orphan
// tier record, and a title two bullets share up to case. Hit keys its tier and
// contradiction rows by the stored title, never the typed one.
func (s Store) storedTitle(scope, topic, title string) (string, error) {
	target, err := s.KnowledgePath(scope)
	if err != nil {
		return "", err
	}
	content, err := ReadFile(target)
	if err != nil {
		return "", err
	}
	start, end, ok := section.Find(content, topic)
	var body string
	if ok {
		body = content[start:end]
	}
	hit, err := selectBullet(body, title, fmt.Sprintf("%q", topic))
	return hit.Title, err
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
	err := fsio.Locked(s.queuePath(), fsio.LockTimeout, func() error {
		doc, pending, err := s.loadQueue()
		if err != nil {
			return err
		}
		kept := []any{}
		for _, p := range pending {
			if o, ok := p.(*jsonx.Object); ok && contraKey(entryString(o, "topic"), entryString(o, "title")) == contraKey(topic, title) {
				n++
				continue
			}
			kept = append(kept, p)
		}
		if n == 0 {
			return nil
		}
		doc.Set("pending", kept)
		return s.saveQueue(doc)
	})
	return n, err
}

func (s Store) saveQueue(doc *jsonx.Object) error {
	return writeJSON(s.queuePath(), doc)
}

// rekeyContradictions keeps pending concerns with an identity edit. The caller
// holds the markdown lock; take the queue lock before reading and keep it through
// the edit and rewrite so an append or selective clear cannot be overwritten.
// An empty fromTitle selects the whole topic; an empty toTitle keeps each title.
func (s Store) rekeyContradictions(fromTopic, fromTitle, toTopic, toTitle string, edit func() error) error {
	return fsio.Locked(s.queuePath(), fsio.LockTimeout, func() error {
		doc, pending, err := s.loadQueue()
		if err != nil {
			return err
		}
		if err := edit(); err != nil {
			return err
		}
		changed := false
		for _, p := range pending {
			o, ok := p.(*jsonx.Object)
			if !ok || entryString(o, "topic") != fromTopic {
				continue
			}
			if fromTitle != "" && contraKey(fromTopic, entryString(o, "title")) != contraKey(fromTopic, fromTitle) {
				continue
			}
			o.Set("topic", toTopic)
			if toTitle != "" {
				o.Set("title", toTitle)
			}
			changed = true
		}
		if !changed {
			return nil
		}
		return s.saveQueue(doc)
	})
}

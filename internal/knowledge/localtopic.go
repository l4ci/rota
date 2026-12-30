package knowledge

import (
	"fmt"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/bulletedit"
	"github.com/l4ci/rota/internal/bulletfmt"
	"github.com/l4ci/rota/internal/section"
)

// localTopic is one "## topic" section of a scope's KNOWLEDGE.md, open under
// the markdown lock, as a bulletedit.Target. Its title namespace is the one
// section; Commit writes the file and re-keys the tier sidecar, the buffered
// hits and the contradiction queue.
type localTopic struct {
	s       Store
	scope   string
	km      string
	topic   string
	content string
	st, en  int
	lines   []string
}

// openTopic reads the section; a missing file is ErrNotFound, and so is a
// missing topic unless missingOK. Hit passes missingOK: a missing topic holds
// no bullets, so the shared title rule refuses the title as it does the
// external store's Hit, and a typo cannot leave an orphan tier record.
func (s Store) openTopic(scope, km, topic string, missingOK bool) (*localTopic, error) {
	content, err := ReadFile(km)
	if err != nil {
		return nil, err
	}
	st, en, ok := section.Find(content, topic)
	if !ok {
		if missingOK {
			return &localTopic{s: s, scope: scope, km: km, topic: topic}, nil
		}
		return nil, notFound("topic '%s' not found in %s", topic, km)
	}
	return &localTopic{s: s, scope: scope, km: km, topic: topic, content: content, st: st, en: en,
		lines: strings.Split(content[st:en], "\n")}, nil
}

func (t *localTopic) Lines() []string { return t.lines }
func (t *localTopic) Skip(int) bool   { return false }
func (t *localTopic) Where() string {
	return fmt.Sprintf("under '## %s' in %s", t.topic, t.km)
}

func (t *localTopic) Refuse(r bulletedit.Refusal, fragment string) error {
	if r == bulletedit.ManyMatch {
		return fmt.Errorf("%w: '%s' matches several bullets under '%s'; use a longer fragment", ErrMultiMatch, fragment, t.topic)
	}
	return notFound("no bullet under '%s' contains '%s' in %s", t.topic, fragment, t.km)
}

func (t *localTopic) Find(title string) (string, bool, error) {
	stored, ok := bulletfmt.FindTitle(strings.Join(t.lines, "\n"), title)
	return stored, ok, nil
}

func (t *localTopic) CheckFree(title string, self int) error {
	if err := bulletfmt.CheckFree(t.lines, self, title); err != nil {
		return fmt.Errorf("%w (under '## %s' in %s)", err, t.topic, t.km)
	}
	return nil
}

func (t *localTopic) write(body string) error {
	return writeText(t.km, t.content[:t.st]+body+t.content[t.en:])
}

func (t *localTopic) Commit(c bulletedit.Change) error {
	switch c.Kind {
	case bulletedit.KindAdd:
		return t.commitAdd(c)
	case bulletedit.KindRemove:
		return t.commitRemove(c)
	}
	return t.commitReplace(c)
}

func (t *localTopic) commitAdd(c bulletedit.Change) error {
	s := t.s
	if tiered(t.topic) {
		if err := s.preflightTier(t.scope, func(sc *Sidecar) error { return sc.checkIdentity(t.topic, c.Title) }); err != nil {
			return err
		}
	}
	rest := strings.TrimLeft(strings.Join(t.lines, "\n"), "\n")
	body := "\n" + c.Bullet + "\n" + rest
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	if err := t.write(body); err != nil {
		return err
	}
	return s.initTierUnlessGlossary(t.scope, t.topic, c.Title)
}

func (t *localTopic) commitRemove(c bulletedit.Change) error {
	s, scope, topic, title := t.s, t.scope, t.topic, c.Title
	if err := s.preflightTier(scope, func(sc *Sidecar) error { _, err := sc.Delete(topic, title); return err }); err != nil {
		return err
	}
	// Buffered hits are keyed by this bullet: fold them before the write
	// so a failed fold changes nothing and no later fold recreates the entry.
	if err := s.foldBeforeEdit(scope); err != nil {
		return err
	}
	return s.dropContradictions(scope, topic, title, func() error {
		// Delete from the whole file, so blank lines collapse against the heading
		// and the next section as they always did.
		file := strings.Split(t.content, "\n")
		file = bulletfmt.DeleteBullet(file, strings.Count(t.content[:t.st], "\n")+c.Line)
		if err := writeText(t.km, strings.Join(file, "\n")); err != nil {
			return err
		}
		sidecar, err := s.TierPath(scope)
		if err != nil {
			return err
		}
		if !fileExists(sidecar) {
			return nil
		}
		return Update(sidecar, func(sc *Sidecar) (bool, error) { return sc.Delete(topic, title) })
	})
}

func (t *localTopic) commitReplace(c bulletedit.Change) error {
	s, scope, topic := t.s, t.scope, t.topic
	oldTitle, newTitle := c.OldTitle, c.NewTitle
	newBody := strings.Join(c.Lines, "\n")
	// What the edit does to the old title's tier record: it follows a new
	// title, and goes with a removed one unless a twin on disk still holds it.
	var retier func(*Sidecar) (bool, error)
	switch {
	case oldTitle == "" || oldTitle == newTitle:
	case newTitle != "":
		retier = func(sc *Sidecar) (bool, error) { return sc.Retitle(topic, oldTitle, newTitle) }
	case !slices.ContainsFunc(bulletfmt.Bullets(newBody), func(b bulletfmt.Bullet) bool { return b.Title == oldTitle }):
		retier = func(sc *Sidecar) (bool, error) { return sc.Delete(topic, oldTitle) }
	}
	if retier != nil {
		if err := s.preflightTier(scope, func(sc *Sidecar) error { _, err := retier(sc); return err }); err != nil {
			return err
		}
	}
	edit := func() error {
		if retier != nil {
			// Buffered hits are keyed by the old title: fold them before the write.
			if err := s.foldBeforeEdit(scope); err != nil {
				return err
			}
		}
		if err := t.write(newBody); err != nil {
			return err
		}
		if retier == nil {
			return nil
		}
		sidecar, err := s.TierPath(scope)
		if err != nil {
			return err
		}
		if fileExists(sidecar) {
			return Update(sidecar, retier)
		}
		return nil
	}
	if oldTitle != "" && newTitle != "" && oldTitle != newTitle {
		return s.rekeyContradictions(scope, topic, oldTitle, topic, newTitle, edit)
	}
	if oldTitle != "" && newTitle == "" && oldTitle != newTitle {
		return s.dropContradictions(scope, topic, oldTitle, edit)
	}
	return edit()
}

// Package bulletedit is the one bullet-edit sequence the local and the external
// knowledge store share: select the bullet, apply the edit, check the title is
// free in its namespace, and hand the result to the store with the identity
// change that keyed records (tier, hits, contradictions) must follow.
//
// bulletfmt holds the leaf rules (title grammar, fragment selection, markers).
// This package holds the order they run in. A store supplies a Target: the open
// topic's lines, its title namespace and the one place it writes and re-keys.
package bulletedit

import (
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/bulletfmt"
)

// Kind is the verb a Change carries.
type Kind int

const (
	KindAdd Kind = iota
	KindReplace
	KindRemove
)

// Refusal names a selection failure a Target words in its own errors.
type Refusal int

const (
	// NoMatch: no bullet holds the fragment.
	NoMatch Refusal = iota
	// ManyMatch: more than one bullet holds the fragment.
	ManyMatch
)

// Change is one finished edit for a Target to write.
type Change struct {
	Kind Kind
	// Lines is the topic text after a replace or remove. An add carries Bullet
	// instead: where it goes (below a sub-index, in a new file) is the store's.
	Lines  []string
	Bullet string
	// Line is the index in the topic's lines of the bullet a remove deleted.
	Line int
	// Title is the bullet's title: the new one for an add, the stored one for a
	// remove. A replace carries OldTitle and NewTitle; either may be empty when
	// the edit gave the bullet no title or took it away.
	Title    string
	OldTitle string
	NewTitle string
	// Message names the edit for stores that record one.
	Message string
}

// Target is one open topic of a store.
type Target interface {
	// Lines is the open topic, one string per line.
	Lines() []string
	// Skip reports a line that opens no bullet (a split topic's sub-index).
	Skip(line int) bool
	// Where names the topic for error text, e.g. `in "Go"`.
	Where() string
	// Refuse words a selection failure.
	Refuse(r Refusal, fragment string) error
	// CheckFree refuses title when a bullet other than lines[self] holds it in
	// the title namespace. self is -1 for none.
	CheckFree(title string, self int) error
	// Commit writes the change and re-keys the records the store keeps by title.
	Commit(c Change) error
}

// AddTarget is a Target an add can run on: only Add looks a title up, so
// the targets of Remove, Replace and Hit carry no Find.
type AddTarget interface {
	Target
	// Find returns the stored title of the bullet titled title anywhere in the
	// title namespace (one topic locally, the split family externally),
	// ignoring case. Both stores answer the stored case, never the typed one.
	Find(title string) (stored string, ok bool, err error)
}

// AddResult reports Add.
type AddResult struct {
	Changed bool
	// Stored is the title already in the namespace when Changed is false.
	Stored string
}

// Add writes bullet (already rendered, titled title) unless the namespace holds
// the title, ignoring case.
func Add(t AddTarget, title, bullet, message string) (AddResult, error) {
	stored, ok, err := t.Find(title)
	if err != nil {
		return AddResult{}, err
	}
	if ok {
		return AddResult{Stored: stored}, nil
	}
	if err := t.Commit(Change{Kind: KindAdd, Bullet: bullet, Title: title, Message: message}); err != nil {
		return AddResult{}, err
	}
	return AddResult{Changed: true}, nil
}

// Replace swaps old for new inside the one bullet that holds old. old == new
// changes nothing and selects nothing, in both stores. message is the store's
// record text, given the bullet's new title.
func Replace(t Target, old, new string, message func(title string) string) (changed bool, err error) {
	if old == new {
		return false, nil
	}
	lines := t.Lines()
	h, err := SelectFragment(t, old)
	if err != nil {
		return false, err
	}
	end := bulletfmt.End(lines, h)
	edited := bulletfmt.ReplaceIn(lines[h:end], old, new)
	if err := bulletfmt.CheckMarker(edited[0]); err != nil {
		return false, err
	}
	if strings.Join(edited, "\n") == strings.Join(lines[h:end], "\n") {
		return false, nil
	}
	oldTitle, _ := bulletfmt.Title(lines[h])
	newTitle, _ := bulletfmt.Title(edited[0])
	// A case change in place introduces no title.
	if !strings.EqualFold(oldTitle, newTitle) {
		if err := t.CheckFree(newTitle, h); err != nil {
			return false, err
		}
	}
	next := append(append(lines[:h:h], edited...), lines[end:]...)
	text, _ := bulletfmt.SplitStamp(edited[0])
	c := Change{Kind: KindReplace, Lines: next, OldTitle: oldTitle, NewTitle: newTitle, Message: message(TitleOrLine(text))}
	if err := t.Commit(c); err != nil {
		return false, err
	}
	return true, nil
}

// Remove deletes the one bullet titled title, ignoring case. It returns the
// title the bullet was stored under, which keyed records use.
func Remove(t Target, title, message string) (stored string, err error) {
	lines := t.Lines()
	i, stored, err := Resolve(t, title)
	if err != nil {
		return "", err
	}
	c := Change{Kind: KindRemove, Lines: bulletfmt.DeleteBullet(lines, i), Line: i, Title: stored, OldTitle: stored, Message: message}
	if err := t.Commit(c); err != nil {
		return "", err
	}
	return stored, nil
}

// Hit finds the one bullet titled title and passes the title it is stored under
// to record, which keys the store's hit log by it, never by the typed title.
func Hit(t Target, title string, record func(stored string) error) (stored string, err error) {
	_, stored, err = Resolve(t, title)
	if err != nil {
		return "", err
	}
	return stored, record(stored)
}

// Resolve picks the one bullet titled title by the shared title rule: the line
// index of its "- " line and the title it is stored under. It is the lookup
// remove and hit share.
func Resolve(t Target, title string) (line int, stored string, err error) {
	var lines []int
	var titles []string
	for _, sp := range bulletfmt.Spans(t.Lines()) {
		if t.Skip(sp.Start) {
			continue
		}
		lines = append(lines, sp.Start)
		titles = append(titles, sp.Title)
	}
	i, err := bulletfmt.ResolveTitle(titles, title)
	if err != nil {
		return -1, "", fmt.Errorf("%w (%s)", err, t.Where())
	}
	return lines[i], titles[i], nil
}

// SelectFragment picks the one bullet containing fragment, excluding skipped
// lines, or returns the target's no-match or many-match refusal.
func SelectFragment(t Target, fragment string) (int, error) {
	var hits []int
	for _, i := range bulletfmt.SelectFragment(t.Lines(), fragment) {
		if !t.Skip(i) {
			hits = append(hits, i)
		}
	}
	switch len(hits) {
	case 0:
		return -1, t.Refuse(NoMatch, fragment)
	case 1:
		return hits[0], nil
	}
	return -1, t.Refuse(ManyMatch, fragment)
}

// TitleOrLine is the bold title of a bullet line, else the line itself.
func TitleOrLine(line string) string {
	if title, ok := bulletfmt.Title(line); ok {
		return title
	}
	return strings.TrimPrefix(line, "- ")
}

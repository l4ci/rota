package extknowledge

import (
	"context"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/bulletedit"
	"github.com/l4ci/rota/internal/bulletfmt"
)

// edit is a topic file open for one write: the clone is clean and current, the
// policy is read, and lines hold the file for the caller to change.
type edit struct {
	c     Clone
	pol   Policy
	name  string // the topic as typed, for error text
	topic Topic
	lines []string
	res   WriteResult
}

// beginEdit reads the policy and topic file while mutate owns a clean,
// current checkout.
func (c Clone) beginEdit(ctx context.Context, name string) (*edit, error) {
	pol, err := c.Policy()
	if err != nil {
		return nil, err
	}
	t, raw, err := c.topicFile(name)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, fmt.Errorf("%w: topic file %s does not exist", ErrNotFound, t.File)
	}
	return &edit{c: c, pol: pol, name: name, topic: t, lines: strings.Split(string(raw), "\n")}, nil
}

// land writes the edited file and lands it by the policy.
func (e *edit) land(ctx context.Context, message string) (WriteResult, error) {
	p := &plan{message: message, slug: e.topic.Slug}
	p.set(e.topic.File, strings.Join(e.lines, "\n"))
	return e.c.land(ctx, e.pol, p)
}

// editTarget is an open edit seen as a bulletedit.Target: the one title
// namespace is the split topic's family, and Commit lands the file, then moves
// the hits a retitle left under the old title.
type editTarget struct {
	*edit
	ctx context.Context
}

func (t editTarget) Lines() []string { return t.lines }
func (t editTarget) Skip(i int) bool { return t.topic.Split && isSubIndexLine(t.lines[i]) }
func (t editTarget) Where() string   { return fmt.Sprintf("in %q", t.name) }

func (t editTarget) Refuse(r bulletedit.Refusal, fragment string) error {
	if r == bulletedit.ManyMatch {
		return fmt.Errorf("%w: %q is in several bullets of %q; use a longer fragment", ErrMultiMatch, fragment, t.name)
	}
	return fmt.Errorf("%w: no bullet in %q has %q in its title or body", ErrNotFound, t.name, fragment)
}

func (t editTarget) Find(title string) (string, bool, error) {
	taken, err := t.c.familyHasTitle(family(t.topic), title)
	return title, taken, err
}

func (t editTarget) CheckFree(title string, _ int) error {
	taken, err := t.c.familyHasTitle(family(t.topic), title)
	if err != nil {
		return err
	}
	if taken {
		return fmt.Errorf("%w: a bullet titled '%s' is already there (in %q)", ErrExists, title, family(t.topic))
	}
	return nil
}

func (t editTarget) Commit(ch bulletedit.Change) error {
	t.lines = ch.Lines
	var err error
	t.edit.res, err = t.edit.land(t.ctx, ch.Message)
	if err != nil {
		return err
	}
	// In pr mode the retitle sits on a branch, not on the base the stats read:
	// the hits stay under the title the base still holds.
	if t.edit.res.Branch == "" && ch.Kind == bulletedit.KindReplace && ch.OldTitle != "" && ch.NewTitle != "" && !strings.EqualFold(ch.OldTitle, ch.NewTitle) {
		return t.c.rekeyHits(t.topic, ch.OldTitle, ch.NewTitle)
	}
	return nil
}

// bullets lists the bullets of the open file; a split topic's sub-index lines
// are not bullets.
func (e *edit) bullets() []bullet { return e.topic.bullets(strings.Join(e.lines, "\n")) }

// Remove deletes the one bullet whose bold title equals in.Title
// (case-insensitive), with its indented continuation lines, then lands it.
func (c Clone) Remove(ctx context.Context, in RmIn) (res WriteResult, err error) {
	err = c.mutate(ctx, func() error {
		res, err = c.remove(ctx, in)
		return err
	})
	return res, err
}

func (c Clone) remove(ctx context.Context, in RmIn) (WriteResult, error) {
	e, err := c.beginEdit(ctx, in.Topic)
	if err != nil {
		return WriteResult{}, err
	}
	_, err = bulletedit.Remove(editTarget{e, ctx}, in.Title, fmt.Sprintf("knowledge: remove %q from %s", strings.TrimSpace(in.Title), in.Topic))
	return e.res, err
}

// Replace swaps in.Old for in.New inside the title and body of the one bullet
// that holds in.Old, then lands it. The stamp is not searched or changed, so
// an Old that touches it matches nothing. Old equal to New is no change, and
// selects no bullet.
func (c Clone) Replace(ctx context.Context, in ReplaceIn) (res WriteResult, err error) {
	if err := bulletfmt.CheckLine("replacement", in.New); err != nil {
		return WriteResult{}, err
	}
	err = c.mutate(ctx, func() error {
		res, err = c.replace(ctx, in)
		return err
	})
	return res, err
}

func (c Clone) replace(ctx context.Context, in ReplaceIn) (WriteResult, error) {
	e, err := c.beginEdit(ctx, in.Topic)
	if err != nil {
		return WriteResult{}, err
	}
	changed, err := bulletedit.Replace(editTarget{e, ctx}, in.Old, in.New, func(title string) string {
		return fmt.Sprintf("knowledge: replace text in %q of %s", title, in.Topic)
	})
	if err != nil {
		return e.res, err
	}
	if !changed {
		return WriteResult{Policy: e.pol}, nil
	}
	return e.res, nil
}

// selectFragment is the one bullet the shared fragment rule
// (bulletfmt.SelectFragment) picks in the open file, or the refusal: several
// when more than one matches, none when nothing does. A split topic's
// sub-index lines are not bullets. amend uses it; replace goes through
// bulletedit.
func (e *edit) selectFragment(fragment string, several, none error) (int, error) {
	var hits []int
	for _, h := range bulletfmt.SelectFragment(e.lines, fragment) {
		if !(e.topic.Split && isSubIndexLine(e.lines[h])) {
			hits = append(hits, h)
		}
	}
	switch len(hits) {
	case 0:
		return -1, none
	case 1:
		return hits[0], nil
	}
	return -1, several
}

// titleOrLine is the bold title of a bullet line, else the line itself.
func titleOrLine(line string) string {
	if title, ok := bulletfmt.Title(line); ok {
		return title
	}
	return strings.TrimPrefix(line, "- ")
}

// editStamp rewrites a bullet stamp ("<!-- … -->", or empty) token by token:
// date replaces the date, a non-nil seen replaces or drops the seen: field.
// Every other token (source: and anything else) is kept as it is.
func editStamp(stamp, date string, seen *Seen) string {
	var toks []string
	haveDate, haveSeen := false, false
	for _, t := range bulletfmt.StampFields(stamp) {
		switch {
		case bulletfmt.IsDate(t) && date != "":
			if !haveDate {
				toks = append(toks, date)
			}
			haveDate = true
		case strings.HasPrefix(t, "seen:") && seen != nil:
			if !haveSeen && len(*seen) > 0 {
				toks = append(toks, "seen:"+seen.String())
			}
			haveSeen = true
		default:
			toks = append(toks, t)
		}
	}
	if date != "" && !haveDate {
		toks = append([]string{date}, toks...)
	}
	if seen != nil && !haveSeen && len(*seen) > 0 {
		toks = append(toks, "seen:"+seen.String())
	}
	return "<!-- " + strings.Join(toks, " ") + " -->"
}

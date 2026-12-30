package worker

import (
	"github.com/l4ci/rota/internal/stamp"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
)

// RecordItemStart stamps when an item was first assigned (`itemStarts` in the
// registry maps the issue to an RFC 3339 UTC time). Counted per item, not per
// slot, so a transfer to another slot keeps the clock running; an item that
// already has a start keeps it.
func RecordItemStart(root, issue string, at time.Time) error {
	return Update(root, func(d *Doc) {
		doc := d.doc
		m := itemStartsOf(doc)
		if _, ok := m.Get(issue); ok {
			return
		}
		m.Set(issue, stamp.Format(at))
		doc.Set("itemStarts", m)
	})
}

// ItemStart is when an item was first assigned; false when never recorded.
func (r Registry) ItemStart(issue string) (time.Time, bool) {
	v, _ := itemStartsOf(r.doc).Get(issue)
	s, _ := v.(string)
	t, err := stamp.Parse(s)
	return t, err == nil
}

// ClearItemStart forgets an item's clock: its PR merged or it was parked for a
// human, so a later assignment or transfer to a slot starts afresh.
func ClearItemStart(root, issue string) error {
	return Update(root, func(d *Doc) { d.DropItemStart(issue) })
}

// DropItemStart forgets an item's clock within a registry update.
func (d *Doc) DropItemStart(issue string) {
	m := itemStartsOf(d.doc)
	if _, ok := m.Get(issue); !ok {
		return // setting an empty itemStarts would count as a change
	}
	m.Delete(issue)
	d.doc.Set("itemStarts", m)
}

func itemStartsOf(doc *jsonx.Object) *jsonx.Object { return objectMapOf(doc, "itemStarts") }

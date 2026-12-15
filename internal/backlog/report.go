package backlog

import (
	"strings"

	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/section"
	"github.com/l4ci/rota/internal/tracker"
)

// PostReport upserts a rendered report on one item's backend.
// The first line is the report marker; a repeated kind and SHA replaces the
// earlier report instead of adding another record.
func PostReport(be Backend, ref, markdown string) error {
	key, _, _ := strings.Cut(markdown, "\n")
	if !marker.IsReportKey(key) {
		return errf(ErrInvalid, "report must start with a rota report marker")
	}
	p, ok := be.(interface {
		postReport(string, string, string) error
	})
	if !ok {
		return ErrWrongBackend
	}
	return p.postReport(ref, key, strings.TrimRight(markdown, "\n")+"\n")
}

func (f *File) postReport(ref, key, markdown string) error {
	return f.editDetailFile(ref, func(content string) string {
		body := section.Body(content, "Reports")
		start := -1
		if strings.HasPrefix(body, key+"\n") {
			start = 0
		} else if at := strings.Index(body, "\n"+key+"\n"); at >= 0 {
			start = at + 1
		}
		if start >= 0 {
			end := len(body)
			if at := strings.Index(body[start+len(key):], "\n"+marker.ReportPrefix); at >= 0 {
				end = start + len(key) + at + 1
			}
			body = body[:start] + markdown + "\n" + body[end:]
		} else {
			body = strings.TrimRight(body, "\n")
			if body == "" {
				body = "\n" + markdown + "\n"
			} else {
				body += "\n\n" + markdown + "\n"
			}
		}
		return section.Replace(content, "Reports", body)
	})
}

func (b *Issues) postReport(ref, key, markdown string) error {
	n, err := b.number(ref)
	if err != nil {
		return err
	}
	tr, err := b.tracker()
	if err != nil {
		return err
	}
	comments, err := tr.Comments(b.ctx(), n)
	if err != nil {
		return err
	}
	var own func(tracker.Comment) bool
	for _, c := range comments {
		line, _, _ := strings.Cut(c.Body, "\n")
		if line == key {
			if own == nil {
				own, err = tracker.ReportOwner(b.ctx(), tr)
				if err != nil {
					return err
				}
			}
			if !own(c) {
				continue
			}

			if c.Body == markdown {
				return nil
			}
			return tr.EditComment(b.ctx(), n, c.ID, markdown)
		}
	}
	_, err = tr.AddComment(b.ctx(), n, markdown)
	return err
}

func (u *Umbrella) postReport(ref, key, markdown string) error {
	return u.onOwner(ref, func(s *Issues, plain string) error { return s.postReport(plain, key, markdown) })
}

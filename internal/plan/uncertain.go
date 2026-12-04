package plan

import (
	"errors"
	"github.com/l4ci/rota/internal/exitcode"
	"regexp"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
)

var (
	markerRes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bTBD\b`),
		regexp.MustCompile(`(?i)\bunclear\b`),
		regexp.MustCompile(`(?i)\bunsure\b`),
		regexp.MustCompile(`(?i)\bopen questions?\b`),
		regexp.MustCompile(`(?i)\bheuristic TBD\b`),
	}
	codeSpanRe = regexp.MustCompile("`[^`]+`")
)

// OpenItem is what Uncertain reads of one open item: its ID and type as the
// backlog knows them, its backlog line, and for a Major item its detail text
// (HasDetail is false when there is none).
type OpenItem struct {
	ID, Type  string
	Major     bool
	Line      string
	Detail    string
	HasDetail bool
}

// Items finds open items. An item that does not exist or is not open is exit 3.
type Items interface {
	Open(id string) (OpenItem, error)
}

// Uncertain ports the retired uncertain helper: whether an open item warrants a peek before
// planning. Only Major items can be uncertain; the reasons are "no detail
// file", "multiple open-question signals" and "no concrete identifiers
// (unknown surface)". It returns the item's ID and type for the answer.
func Uncertain(src Items, id string) (itemID, typ string, reasons []string, err error) {
	it, err := src.Open(id)
	if err != nil {
		return "", "", nil, err
	}
	if !it.Major {
		return it.ID, it.Type, []string{}, nil
	}
	return it.ID, it.Type, uncertainReasons(it.Line, it.Detail, it.HasDetail), nil
}

// NewItems reads open items from a backlog backend; open yields it, on the
// first lookup, for the item asked about.
func NewItems(open func() (backlog.Backend, error)) Items { return items{open} }

type items struct {
	open func() (backlog.Backend, error)
}

// sectioned is a backend whose open items live under particular headings, so
// an item that is not closed can still be outside them (the file backlog).
type sectioned interface {
	Listed(ref string) (bool, error)
}

// Open takes the backend's detail (the detail file, or the issue body without
// the fields block) for a Major item. Only open items count.
func (s items) Open(id string) (OpenItem, error) {
	be, err := s.open()
	if err != nil {
		return OpenItem{}, err
	}
	sec, bySection := backlog.Optional[sectioned](be)
	missing := exitcode.Errf(exitcode.ExitResolution, "item %s not found in BACKLOG.md", id)
	if bySection {
		listed, err := sec.Listed(id)
		if errors.Is(err, backlog.ErrNotFound) {
			return OpenItem{}, exitcode.Errf(exitcode.ExitResolution, ".rota/BACKLOG.md not found")
		}
		if err != nil {
			return OpenItem{}, err
		}
		if !listed {
			return OpenItem{}, missing
		}
	}
	it, err := be.Get(id)
	if bySection && errors.Is(err, backlog.ErrNotFound) {
		return OpenItem{}, missing // an indented bullet: listed, but no item
	}
	if err != nil {
		return OpenItem{}, err
	}
	if it.Closed {
		return OpenItem{}, exitcode.Errf(exitcode.ExitResolution, "item %s is not open", it.ID)
	}
	out := OpenItem{ID: it.ID, Type: it.Type, Line: it.Line}
	if !strings.EqualFold(it.Tag, "major") {
		return out, nil
	}
	out.Major = true
	if out.Detail, out.HasDetail, err = be.Detail(it.ID); err != nil {
		return OpenItem{}, err
	}
	return out, nil
}

// uncertainReasons applies the three gates to a Major item's bullet and its
// detail text (has is false when there is none).
func uncertainReasons(line, detail string, has bool) []string {
	reasons := []string{}
	body := line
	if has {
		body += "\n" + detail
	} else {
		reasons = append(reasons, "no detail file")
	}
	marker := false
	for _, re := range markerRes {
		if re.MatchString(body) {
			marker = true
			break
		}
	}
	if strings.Count(body, "?") >= 2 || marker {
		reasons = append(reasons, "multiple open-question signals")
	}
	if !codeSpanRe.MatchString(body) {
		reasons = append(reasons, "no concrete identifiers (unknown surface)")
	}
	return reasons
}

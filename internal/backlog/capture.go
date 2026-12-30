package backlog

import (
	"github.com/l4ci/rota/internal/itemid"
	"regexp"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/itembody"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/tracker"
)

// Capture logic behind `rota item create` and `rota item shipped`: the input
// validation, the --raw-file bullet and the Depends on splice are file-ID
// grammar, so they live here and the verbs only read flags and files.

var (
	rawBulletID  = regexp.MustCompile(`\*\*\[(` + itemid.IDPattern(1) + `)\]`)
	dependsRefRe = regexp.MustCompile(`^(?:#\d+|` + itemid.IDPattern(itemid.FileIDDigits) + `)$`)
	bareNumberRe = regexp.MustCompile(`^\d+$`)
)

// ParseDependsRefs splits a --depends-on value into item references, rejecting
// anything the readiness check could not look up. On a key-based tracker only
// the project's own keys (PROJ-123) are readable, and only in upper case, so a
// key is returned in that spelling. A tracker that numbers its issues prints a
// new item's ID as a bare number; readiness reads only #N, so it becomes that.
// An umbrella's <repo>:<N> stays qualified until Create knows the sub-repo the
// item goes to (CreateInput.withDependsOn).
func ParseDependsRefs(v string, s tracker.Settings) ([]string, error) {
	project := s.ProjectKey()
	numbered := CapabilitiesForSource(s.Source).IssueIDs && !tracker.IsOwnSource(s.Source)
	forms := "#N or an ID like B07"
	if project != "" {
		forms = "#N, " + strings.ToUpper(project) + "-N or an ID like B07"
	} else if numbered {
		forms = "#N, <repo>:N or an ID like B07"
	}
	var refs []string
	for _, t := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		if k, ok := tracker.ParseKey(t); ok && project != "" && strings.EqualFold(k.Project(), project) {
			t = k.String()
		} else if numbered && bareNumberRe.MatchString(t) {
			t = "#" + t
		} else if !dependsRefRe.MatchString(t) {
			ref, err := CanonicalRef(t)
			if err != nil || !numbered || !strings.Contains(ref, ":") {
				return nil, errf(ErrInvalid, "--depends-on %q is not an item reference (%s)", t, forms)
			}
			t = ref
		}
		refs = append(refs, t)
	}
	if len(refs) == 0 {
		return nil, errf(ErrInvalid, "--depends-on needs a value")
	}
	return refs, nil
}

// CaptureRequest is what `item create --title` was given, flags already read.
type CaptureRequest struct {
	Kind, Title, Tag, Desc string
	// Fields are the named field flags (CreateFields, lower-cased) with their
	// values; Given marks the ones the caller passed, so an empty value that was
	// passed is refused rather than skipped.
	Fields map[string]string
	Given  map[string]bool
	Body   []byte
	// HasBody is true when a body was read.
	HasBody bool
	// DependsOn is the raw --depends-on value, used when DependsGiven.
	DependsOn    string
	DependsGiven bool
	// Tracker is the project's tracker settings: they decide which references
	// DependsOn may hold.
	Tracker tracker.Settings
}

// ValidKind reports whether kind is one `item create` accepts.
func ValidKind(kind string) bool { _, ok := TypeByKind(kind); return ok }

// placeholderTitles are titles that pass for a title and say nothing.
var placeholderTitles = []string{"x", "tbd", "todo", "title", "untitled"}

// minTitleWords is the fewest words a title may have.
const minTitleWords = 3

// CheckTitle refuses an empty title and a placeholder (ErrInvalid). Every
// create path runs it.
func CheckTitle(title string) error {
	t := oneLine(title)
	if t == "" {
		return errf(ErrInvalid, "--title is required")
	}
	if slices.Contains(placeholderTitles, strings.ToLower(t)) {
		return errf(ErrInvalid, "title %q is a placeholder; name the change", t)
	}
	return nil
}

// CheckTitleWords is CheckTitle plus the minTitleWords floor, for the batch
// filing path where a model writes the titles.
func CheckTitleWords(title string) error {
	if err := CheckTitle(title); err != nil {
		return err
	}
	if n := len(strings.Fields(title)); n < minTitleWords {
		return errf(ErrInvalid, "title %q has %d word(s); use at least %d", oneLine(title), n, minTitleWords)
	}
	return nil
}

// BuildCreateInput validates one capture and folds the fields and the
// dependencies into a CreateInput. Bad input wraps ErrInvalid.
func BuildCreateInput(r CaptureRequest) (CreateInput, error) {
	if err := CheckTitle(r.Title); err != nil {
		return CreateInput{}, err
	}
	in := CreateInput{Kind: r.Kind, Title: r.Title, Tag: r.Tag, Desc: r.Desc}
	for _, n := range CreateFields {
		key := strings.ToLower(n)
		if r.Given[key] && pystr.Strip(r.Fields[key]) == "" {
			return CreateInput{}, errf(ErrInvalid, "--%s needs a value", key)
		}
		if v := r.Fields[key]; v != "" {
			in.Fields = append(in.Fields, Field{Name: n, Value: v})
		}
	}
	in.Body, in.HasBody = r.Body, r.HasBody
	if r.DependsGiven {
		refs, err := ParseDependsRefs(r.DependsOn, r.Tracker)
		if err != nil {
			return CreateInput{}, err
		}
		if itembody.HasDependsOn(in.Body) {
			return CreateInput{}, errf(ErrInvalid, "--depends-on conflicts with the ## Depends on section already in --body-file")
		}
		in.DependsOn = refs
	}
	return in, nil
}

// AppendRaw appends one preformatted bullet verbatim to kind's section and
// returns its ID. The bullet must carry a **[ID].
func AppendRaw(ops FileOps, kind string, raw []byte) (CreateResult, error) {
	entry := strings.TrimRight(pystr.UniversalNewlines(string(raw)), "\n")
	m := rawBulletID.FindStringSubmatch(entry)
	if m == nil {
		return CreateResult{}, errf(ErrInvalid, "--raw-file bullet needs a **[ID]")
	}
	if err := ops.Append("## "+sectionForDir(kind), entry); err != nil {
		return CreateResult{}, err
	}
	typ, _ := TypeByKind(kind)
	return CreateResult{ID: m[1], Type: typ.Letter}, nil
}

// ShippedReport is the ship-evidence audit of some titles.
type ShippedReport struct {
	Audits []TitleAudit
	// Found is true when any title has a hit.
	Found bool
	// Text is the human rendering of the titles that have hits.
	Text string
}

// Shipped audits titles for ship evidence in the repo at dir; blank titles are
// skipped.
func Shipped(dir string, titles []string) *ShippedReport {
	rep := &ShippedReport{Audits: Audit(dir, titles)}
	var text strings.Builder
	for _, a := range rep.Audits {
		if len(a.Hits) == 0 {
			continue
		}
		rep.Found = true
		text.WriteString("=== " + a.Title + " ===\n")
		for _, h := range a.Hits {
			switch h.Level {
			case HitStrong:
				text.WriteString("  [STRONG] " + h.Hash + " " + h.Subject + "  (tokens: " + strings.Join(h.Tokens, ", ") + ")\n")
			case HitMedium:
				text.WriteString("  [MEDIUM] " + h.Hash + " " + h.Subject + "  (tokens: " + strings.Join(h.Tokens, ", ") + ")\n")
			default:
				text.WriteString("  [PATH]   " + h.Token + " → " + h.Path + "\n")
			}
		}
		text.WriteString("\n")
	}
	rep.Text = strings.TrimRight(text.String(), "\n")
	return rep
}

package knowledge

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/l4ci/rota/internal/bulletfmt"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/section"
	"github.com/l4ci/rota/internal/strutil"
)

// ErrAliasCollision: an alias already belongs to another term, or two terms of
// one batch claim it, or a term repeats inside a batch.
var ErrAliasCollision = fmt.Errorf("alias collision")

// ErrManifest: a malformed import line.
var ErrManifest = fmt.Errorf("manifest")

// Term is one nested-bullet entry of the "## Glossary" topic.
type Term struct {
	Name       string
	Definition string
	Aliases    []string
	Nots       []string
	Date       string // "" when the entry has no date comment
	Line       int    // manifest line, 0 outside an import
}

var (
	// termHead is the one rule for a term line, shared by the reader
	// (glossaryBlocks) and the writer (parseGlossaryKeep): a bold name, then an
	// optional "—", ":" or "-" separator and the definition. Rendering writes
	// the canonical "— def" form; every other shape keeps its text.
	termHead  = regexp.MustCompile(`^- \*\*([^*]+)\*\*\s*(?:[—:-]\s*)?(.*?)\s*$`)
	aliasLine = regexp.MustCompile(`^- \*\*Aliases:\*\*\s*(.*)$`)
	notLine   = regexp.MustCompile(`^- \*\*Not:\*\*\s*(.*)$`)
	dateLine  = regexp.MustCompile(`^<!--\s*(\d{4}-\d{2}-\d{2})\s*-->\s*$`)
	bulletTop = regexp.MustCompile(`^- \*\*`)
)

// refuseGlossary keeps bullet content out of the Glossary: a bullet's stamp
// follows its text, where the term parser would read it as definition.
func refuseGlossary(topic string) error {
	if topic == GlossaryTopic {
		return fmt.Errorf("%w: topic '%s' holds terms, not bullets; use `rota glossary write <term> --def <text>`", ErrInvalid, topic)
	}
	return nil
}

// splitKeep is str.splitlines(keepends=True) for \n-terminated text.
func splitKeep(s string) []string {
	out := strings.SplitAfter(s, "\n")
	if out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

// glossSpan is one run of a Glossary body: a term block (term set) or text the
// term grammar does not model (term nil), kept verbatim.
type glossSpan struct {
	term *Term
	raw  string
}

// blockEnd is the end of the block that starts at lines[from-1]: the next top
// bullet, or an unindented prose line after a blank line.
func blockEnd(lines []string, from int) int {
	sawBlank := false
	for i := from; i < len(lines); i++ {
		l := lines[i]
		if bulletTop.MatchString(l) {
			return i
		}
		if strings.TrimSpace(l) == "" {
			sawBlank = true
		} else if sawBlank && l[0] != ' ' && l[0] != '\t' {
			return i
		}
	}
	return len(lines)
}

// scanGlossary is the one scanner of a "## Glossary" body, used by the writer
// (parseGlossaryKeep) and the reader (glossaryBlocks). lead is the prose before the
// first bullet; spans follow in document order.
func scanGlossary(body string) (lead string, spans []glossSpan) {
	lines := splitKeep(body)
	i := 0
	for i < len(lines) && !bulletTop.MatchString(lines[i]) {
		lead += lines[i]
		i++
	}
	for i < len(lines) {
		m := termHead.FindStringSubmatch(strings.TrimRight(lines[i], "\n"))
		if m == nil {
			// Not a term: keep it, and its sub-lines, up to the next top bullet.
			j := i + 1
			for j < len(lines) && !bulletTop.MatchString(lines[j]) {
				j++
			}
			spans = append(spans, glossSpan{raw: strings.Join(lines[i:j], "")})
			i = j
			continue
		}
		end := blockEnd(lines, i+1)
		t := parseTermBlock(m, lines[i+1:end])
		spans = append(spans, glossSpan{term: &t, raw: strings.Join(lines[i:end], "")})
		i = end
	}
	return lead, spans
}

// parseTermBlock reads a term from its head match and its sub-lines.
func parseTermBlock(m []string, subs []string) Term {
	t := Term{Name: strings.TrimSpace(m[1]), Aliases: []string{}, Nots: []string{}}
	var parts []string
	if rest := strings.TrimRight(m[2], " \t\r\f\v"); rest != "" {
		parts = append(parts, rest)
	}
	for _, sub := range subs {
		stripped := strings.TrimSpace(sub)
		switch {
		case stripped == "":
		case aliasLine.MatchString(stripped):
			if v := strings.TrimSpace(aliasLine.FindStringSubmatch(stripped)[1]); v != "" && v != "_none_" {
				t.Aliases = pystr.SplitCSV(v)
			}
		case notLine.MatchString(stripped):
			if v := strings.TrimSpace(notLine.FindStringSubmatch(stripped)[1]); v != "" {
				t.Nots = pystr.SplitCSV(v)
			}
		case dateLine.MatchString(stripped):
			t.Date = dateLine.FindStringSubmatch(stripped)[1]
		default:
			parts = append(parts, stripped)
		}
	}
	t.Definition = strings.TrimSpace(strings.Join(parts, " "))
	return t
}

// parseGlossaryKeep reads the entries of a "## Glossary" body in document order,
// with leading (the prose before the first entry, or the "(no terms yet)"
// note) and the unparsed text. Text after a term
// travels with it (keyed by lowercased name) when the entries are re-sorted;
// two terms with the same lowercased name share one key, so their kept text
// merges under the last of them. Spans keep their inner newlines; only the
// group's outer blank lines are trimmed. Text before the first term joins leading.
func parseGlossaryKeep(body string) (entries []Term, leading string, trailing map[string]string) {
	lead, spans := scanGlossary(body)
	trailing = map[string]string{}
	raw := map[string]string{} // kept spans joined byte for byte, per term
	last := ""
	for _, sp := range spans {
		if sp.term != nil {
			entries = append(entries, *sp.term)
			last = strings.ToLower(sp.term.Name)
			continue
		}
		if last == "" {
			lead += "\n" + sp.raw
			continue
		}
		raw[last] += sp.raw
	}
	for k, v := range raw {
		trailing[k] = "\n\n" + strings.Trim(v, "\n")
	}
	return entries, lead, trailing
}

func buildEntry(t Term, today string) string {
	lines := []string{fmt.Sprintf("- **%s** — %s", t.Name, t.Definition)}
	aliases := "_none_"
	if len(t.Aliases) > 0 {
		aliases = strings.Join(t.Aliases, ", ")
	}
	lines = append(lines, "  - **Aliases:** "+aliases)
	if len(t.Nots) > 0 {
		lines = append(lines, "  - **Not:** "+strings.Join(t.Nots, ", "))
	}
	date := t.Date
	if date == "" {
		date = today
	}
	lines = append(lines, "  <!-- "+date+" -->")
	return strings.Join(lines, "\n")
}

// CheckAliasCollisions returns one message per conflict: an alias owned by
// another existing term, claimed by two terms of the batch, or equal to the
// name of another term (existing or in the batch).
func CheckAliasCollisions(existing, candidates []Term) []string {
	var out []string
	owner := map[string]string{}
	for _, e := range existing {
		for _, a := range e.Aliases {
			owner[strings.ToLower(a)] = strings.ToLower(e.Name)
		}
	}
	type claim struct {
		key  string
		line int
	}
	batch := map[string]claim{}
	names := map[string]string{}
	for _, e := range existing {
		names[strings.ToLower(e.Name)] = e.Name
	}
	for _, c := range candidates {
		names[strings.ToLower(c.Name)] = c.Name
	}
	for _, c := range candidates {
		ck := strings.ToLower(c.Name)
		prefix := ""
		if c.Line > 0 {
			prefix = fmt.Sprintf("line %d: ", c.Line)
		}
		for _, a := range c.Aliases {
			al := strings.ToLower(a)
			if n, ok := names[al]; ok && al != ck {
				out = append(out, fmt.Sprintf("%salias '%s' on '%s' collides with the term named '%s'", prefix, a, c.Name, n))
				continue
			}
			if o, ok := owner[al]; ok && o != ck {
				ownerName := o
				for _, e := range existing {
					if strings.ToLower(e.Name) == o {
						ownerName = e.Name
						break
					}
				}
				out = append(out, fmt.Sprintf("%salias '%s' on '%s' collides with existing term '%s'", prefix, a, c.Name, ownerName))
				continue
			}
			if p, ok := batch[al]; ok && p.key != ck {
				priorName := p.key
				for _, x := range candidates {
					if strings.ToLower(x.Name) == p.key {
						priorName = x.Name
						break
					}
				}
				if p.line > 0 {
					out = append(out, fmt.Sprintf("%salias '%s' on '%s' collides with '%s' on line %d (intra-batch)", prefix, a, c.Name, priorName, p.line))
				} else {
					out = append(out, fmt.Sprintf("%salias '%s' on '%s' collides with '%s' (intra-batch)", prefix, a, c.Name, priorName))
				}
				continue
			}
			batch[al] = claim{ck, c.Line}
		}
	}
	return out
}

func union(a, b []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, x := range append(append([]string{}, a...), b...) {
		if l := strings.ToLower(x); !seen[l] {
			seen[l] = true
			out = append(out, x)
		}
	}
	return out
}

// mergeTerms folds candidates into byKey (lowercased name → entry).
func mergeTerms(byKey map[string]Term, candidates []Term, today string, touch, notsProvided bool) {
	for _, c := range candidates {
		k := strings.ToLower(c.Name)
		prev, ok := byKey[k]
		if !ok {
			byKey[k] = Term{Name: c.Name, Definition: c.Definition, Aliases: append([]string{}, c.Aliases...), Nots: append([]string{}, c.Nots...), Date: today}
			continue
		}
		nots := append([]string{}, prev.Nots...)
		if notsProvided {
			nots = union(prev.Nots, c.Nots)
		}
		date := prev.Date
		if touch || date == "" {
			date = today
		}
		byKey[k] = Term{Name: prev.Name, Definition: c.Definition, Aliases: union(prev.Aliases, c.Aliases), Nots: nots, Date: date}
	}
}

var noTermsNote = regexp.MustCompile(`(?m)^_\(no terms yet[^)]*\)_\s*$\n?`)

// renderGlossaryBody renders entries sorted by lowercased name, keeping the
// leading prose and the unparsed text that followed each term. It drops the
// "(no terms yet)" note.
func renderGlossaryBody(byKey map[string]Term, leading, today string, trailing map[string]string) string {
	keys := strutil.SortedKeys(byKey)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = buildEntry(byKey[k], today) + trailing[k]
	}
	rendered := strings.Join(parts, "\n\n")
	clean := strings.TrimRight(noTermsNote.ReplaceAllString(leading, ""), "\n")
	if strings.TrimSpace(clean) != "" {
		return "\n" + strings.TrimSpace(clean) + "\n\n" + rendered + "\n"
	}
	return "\n" + rendered + "\n"
}

// glossaryTarget loads scope's KNOWLEDGE.md and the span of its Glossary body.
func (s Store) glossaryTarget(scope string) (path, text string, start, end int, err error) {
	path, err = s.KnowledgePath(scope)
	if err != nil {
		return
	}
	raw, rerr := fsio.ReadUserText(path)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			err = notFound("%s missing — run rota init first", path)
		} else {
			err = rerr
		}
		return
	}
	text = raw
	var ok bool
	if start, end, ok = section.Find(text, GlossaryTopic); !ok {
		err = notFound("## Glossary topic missing from %s — run rota init or add the heading manually", path)
	}
	return
}

// checkTerm refuses a term the reader could not parse back: a name it would not
// match, or a line break or "-->" in the text around the alias and date lines.
func checkTerm(t Term) error {
	if err := bulletfmt.CheckTitle(t.Name); err != nil {
		return err
	}
	if err := bulletfmt.CheckLine("definition", t.Definition); err != nil {
		return err
	}
	for _, a := range t.Aliases {
		if err := bulletfmt.CheckLine("alias", a); err != nil {
			return err
		}
	}
	for _, n := range t.Nots {
		if err := bulletfmt.CheckLine("not", n); err != nil {
			return err
		}
	}
	return nil
}

// GlossaryWrite adds or updates one term. An existing term (matched
// case-insensitively) keeps its name and date unless touch, replaces its
// definition, unions aliases and, when notsProvided, replaces the Not list
// (an empty list clears it).
// Entries are rewritten sorted by name. It regenerates the scope's knowledge
// block afterwards.
func (s Store) GlossaryWrite(scope string, t Term, touch, notsProvided bool) (name string, changed bool, err error) {
	t.Definition = strings.TrimRight(t.Definition, "\r\n")
	if err := checkTerm(t); err != nil {
		return "", false, err
	}
	t.Name = strings.TrimSpace(t.Name)
	km, err := s.KnowledgePath(scope)
	if err != nil {
		return "", false, err
	}
	err = lockFiles([]string{km}, func() (err error) {
		name, changed, err = s.glossaryWriteLocked(scope, t, touch, notsProvided)
		return err
	})
	if err != nil {
		return "", false, err
	}
	if _, err := s.RegenerateBlock("knowledge", scope); err != nil {
		return "", false, err
	}
	return name, changed, nil
}

func (s Store) glossaryWriteLocked(scope string, t Term, touch, notsProvided bool) (name string, changed bool, err error) {
	path, text, st, en, err := s.glossaryTarget(scope)
	if err != nil {
		return "", false, err
	}
	entries, leading, trailing := parseGlossaryKeep(text[st:en])
	if c := CheckAliasCollisions(entries, []Term{t}); len(c) > 0 {
		return "", false, fmt.Errorf("%w: %s", ErrAliasCollision, aliasMessage(c[0]))
	}
	today := s.today()
	byKey := map[string]Term{}
	for _, e := range entries {
		byKey[strings.ToLower(e.Name)] = e
	}
	mergeTerms(byKey, []Term{t}, today, touch, false)
	if notsProvided {
		// A provided --not replaces the list; an empty value clears it.
		k := strings.ToLower(t.Name)
		e := byKey[k]
		e.Nots = append([]string{}, t.Nots...)
		byKey[k] = e
	}
	next := section.Replace(text, GlossaryTopic, renderGlossaryBody(byKey, leading, today, trailing))
	if next != text {
		if err := fsio.WriteFileAtomic(path, []byte(next)); err != nil {
			return "", false, err
		}
	}
	return byKey[strings.ToLower(t.Name)].Name, next != text, nil
}

var aliasMsg = regexp.MustCompile(`alias '([^']+)' on '[^']+' collides with existing term '([^']+)'`)

// aliasMessage words a single-write conflict.
func aliasMessage(conflict string) string {
	if m := aliasMsg.FindStringSubmatch(conflict); m != nil {
		return fmt.Sprintf("alias '%s' is already an alias of term '%s' — refuse to write", m[1], m[2])
	}
	return conflict
}

// ParseManifest reads import lines "term<TAB>def<TAB>aliases<TAB>nots"; blank
// and "#" lines are skipped. A missing term or definition is ErrManifest, a
// repeated term is ErrAliasCollision (the batch is refused).
func ParseManifest(text string) ([]Term, error) {
	var out []Term
	seen := map[string]int{}
	for i, raw := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		lineno := i + 1
		line := strings.TrimRight(raw, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
			continue
		}
		cells := strings.Split(line, "\t")
		for len(cells) < 4 {
			cells = append(cells, "")
		}
		term, def := strings.TrimSpace(cells[0]), strings.TrimSpace(cells[1])
		if term == "" || def == "" {
			return nil, fmt.Errorf("%w: manifest line %d: term and def are required (got term='%s', def='%s')", ErrManifest, lineno, term, def)
		}
		t := Term{Name: cells[0], Definition: def, Aliases: pystr.SplitCSV(cells[2]), Nots: pystr.SplitCSV(cells[3]), Line: lineno}
		if err := checkTerm(t); err != nil {
			return nil, fmt.Errorf("manifest line %d: %w", lineno, err)
		}
		t.Name = term
		k := strings.ToLower(term)
		if first, dup := seen[k]; dup {
			return nil, fmt.Errorf("%w: manifest line %d: term '%s' appears earlier on line %d — refusing batch", ErrAliasCollision, lineno, term, first)
		}
		seen[k] = lineno
		out = append(out, t)
	}
	return out, nil
}

// GlossaryImport adds every term of a manifest atomically: any conflict
// refuses the whole batch and writes nothing. It returns the term names.
func (s Store) GlossaryImport(scope, manifest string, touch bool) (terms []string, changed bool, err error) {
	km, err := s.KnowledgePath(scope)
	if err != nil {
		return nil, false, err
	}
	err = lockFiles([]string{km}, func() (err error) {
		terms, changed, err = s.glossaryImportLocked(scope, manifest, touch)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	if _, err := s.RegenerateBlock("knowledge", scope); err != nil {
		return nil, false, err
	}
	return terms, changed, nil
}

func (s Store) glossaryImportLocked(scope, manifest string, touch bool) (terms []string, changed bool, err error) {
	path, text, st, en, err := s.glossaryTarget(scope)
	if err != nil {
		return nil, false, err
	}
	cands, err := ParseManifest(manifest)
	if err != nil {
		return nil, false, err
	}
	if len(cands) == 0 {
		// Nothing to import; the caller still refreshes the block.
		return nil, false, nil
	}
	entries, leading, trailing := parseGlossaryKeep(text[st:en])
	if c := CheckAliasCollisions(entries, cands); len(c) > 0 {
		return nil, false, fmt.Errorf("%w: batch alias collisions — refusing entire batch:\n  %s", ErrAliasCollision, strings.Join(c, "\n  "))
	}
	today := s.today()
	byKey := map[string]Term{}
	for _, e := range entries {
		byKey[strings.ToLower(e.Name)] = e
	}
	mergeTerms(byKey, cands, today, touch, true)
	next := section.Replace(text, GlossaryTopic, renderGlossaryBody(byKey, leading, today, trailing))
	if err := fsio.WriteFileAtomic(path, []byte(next)); err != nil {
		return nil, false, err
	}
	for _, c := range cands {
		terms = append(terms, c.Name)
	}
	return terms, next != text, nil
}

// GlossaryRead prints the entries named by terms from the Glossary of the
// umbrella and, for a sub-repo scope, of the sub-repo, each under a
// "> from:" line. A term matches by name or alias; no match prints nothing.
func (s Store) GlossaryRead(scope string, terms []string) (string, []string, error) {
	wanted := map[string]bool{}
	for _, t := range terms {
		wanted[strings.ToLower(strings.TrimSpace(t))] = true
	}
	type src struct{ path, label string }
	up, err := s.KnowledgePath(Umbrella)
	if err != nil {
		return "", nil, err
	}
	srcs := []src{{up, rotatree.Rel(rotatree.KnowledgeFile)}}
	if scope != "" && scope != Umbrella {
		sp, err := s.KnowledgePath(scope)
		if err != nil {
			return "", nil, err
		}
		srcs = append(srcs, src{sp, rotatree.Rel(rotatree.KnowledgeDir, scope, rotatree.KnowledgeFile)})
	}
	var b strings.Builder
	printed := false
	matched := map[string]bool{}
	for _, sc := range srcs {
		raw, err := fsio.ReadUserText(sc.path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		for _, e := range glossaryBlocks(raw) {
			hit := []string{}
			for _, k := range append([]string{e.name}, e.aliases...) {
				if k = strings.ToLower(k); wanted[k] {
					hit = append(hit, k)
				}
			}
			if len(hit) == 0 {
				continue
			}
			for _, k := range hit {
				matched[k] = true
			}
			if printed {
				b.WriteString("\n")
			}
			b.WriteString("> from: " + sc.label + " (## Glossary)\n")
			b.WriteString(e.block + "\n")
			printed = true
		}
	}
	var missing []string
	seen := map[string]bool{}
	for _, t := range terms {
		if k := strings.ToLower(strings.TrimSpace(t)); k != "" && !matched[k] && !seen[k] {
			seen[k] = true
			missing = append(missing, t)
		}
	}
	return b.String(), missing, nil
}

type glossaryBlock struct {
	name    string
	aliases []string
	block   string
}

// glossaryBlocks splits the Glossary body into (name, raw block) pairs.
func glossaryBlocks(text string) []glossaryBlock {
	_, spans := scanGlossary(section.Body(text, GlossaryTopic))
	var out []glossaryBlock
	for _, sp := range spans {
		if sp.term != nil {
			out = append(out, glossaryBlock{sp.term.Name, sp.term.Aliases, strings.TrimRight(sp.raw, "\n")})
		}
	}
	return out
}

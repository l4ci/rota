package migrate

import (
	"errors"
	"github.com/l4ci/rota/internal/itemid"
	"github.com/l4ci/rota/internal/milestone"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/frontmatter"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/itembody"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/section"
)

// The planning half of `rota migrate issues` (bin/hv-migrate-issues): what the
// file backlog holds that has to move to the tracker. It reads .rota/ and
// writes nothing.

type migItem struct {
	id, kind, title, tag, desc string
	// fields are Related, Repos, Subsystem and Captured, in that order; an
	// empty value is absent.
	fields    map[string]string
	since     string
	milestone string
	body      *string
	proof     *string
	design    *string
	plan      *string
	unmapped  []string // Related IDs that are not migrated
	// unmappedDeps are the Depends on IDs that are not migrated.
	unmappedDeps []string
	created      bool // this run created the issue
	// adopt is the number of the tracker issue a `GH: #N` / `GL: #N` tag on
	// the bullet names; 0 when the item has none and needs a new issue.
	adopt int
}

type migSlice struct{ unit, text string }

type migMilestone struct {
	id, title, summary, status, text string
	depends                          []string
	slices                           []migSlice
}

var (
	migSectionKind = map[string]string{"Bugs": "bugs", "Features": "features", "Tasks": "tasks"}
	migKindTags    = map[string][]string{"bugs": {"P0", "P1", "P2", "P3"}, "features": {"Major", "Minor", "Cosmetic"}, "tasks": nil}
	migFieldCut    = regexp.MustCompile(`[` + pystr.SpaceClass + `](?:Detail|Related|Milestone|Repos|Subsystem|Captured|Since):`)
	migMilestoneID = regexp.MustCompile(`\A` + milestone.TokenPattern)
	migGoalRe      = regexp.MustCompile(`(?ms)^## Goal[` + pystr.SpaceClass + `]*\n+(.+?)(?:\n[` + pystr.SpaceClass + `]*\n|\z)`)
	migHeadingRe   = regexp.MustCompile(`(?m)^# ` + milestone.TokenPattern + `[` + pystr.SpaceClass + `]*[\x{2014}\x{2013}-][` + pystr.SpaceClass + `]*(.+)$`)
)

var migOrder = []string{"Related", "Repos", "Subsystem", "Captured"}

// readOpt is a file's text, or nil when the optional file is absent.
func readOpt(path string) (*string, error) {
	t, err := fsio.ReadUserText(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// readDirOpt treats only an absent optional source directory as empty.
func readDirOpt(path string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fsio.Unreadable(err)
	}
	return entries, nil
}

type planFiles func() (map[string]string, map[string][]migSlice, error)

// planCatalog lazily indexes optional plan filenames once for both planning passes.
// os.ReadDir returns names sorted, preserving the first matching item plan.
func planCatalog(root string) planFiles {
	var items map[string]string
	var slices map[string][]migSlice
	var err error
	return func() (map[string]string, map[string][]migSlice, error) {
		if items != nil {
			return items, slices, err
		}
		items, slices = map[string]string{}, map[string][]migSlice{}
		var entries []os.DirEntry
		entries, err = readDirOpt(rotatree.File(root, rotatree.PlansDir))
		if err != nil {
			return items, slices, err
		}
		re := regexp.MustCompile(`\A(` + milestone.TokenPattern + `)-(` + itemid.IDPattern(1) + `)\.md\z|\A([\s\S]*)-(S\p{Nd}+)\.md\z`)
		for _, e := range entries {
			m := re.FindStringSubmatch(e.Name())
			if m == nil {
				continue
			}
			if m[1] != "" {
				if _, ok := items[m[2]]; !ok {
					items[m[2]] = e.Name()
				}
			} else {
				slices[m[3]] = append(slices[m[3]], migSlice{m[4], e.Name()})
			}
		}
		return items, slices, nil
	}
}

// planItems is the open Bugs, Features and Tasks bullets of BACKLOG.md with
// their detail, proof, design and plan text. warn gets the drop notices.
func planItems(root, backlogText string, warn func(string), plans planFiles) ([]*migItem, error) {
	rota := rotatree.Dir(root)
	var items []*migItem
	for _, e := range backlog.OpenBullets(backlogText) {
		kind := migSectionKind[e.Section]
		m := backlog.OpenRe.FindStringSubmatch(e.Line)
		if kind == "" || m == nil {
			continue
		}
		tag := m[2]
		if tag != "" && !slices.Contains(migKindTags[kind], tag) {
			warn(e.ID + ": tag [" + tag + "] is not valid for " + kind + "; dropped")
			tag = ""
		}
		rest := m[4]
		desc := rest
		if loc := migFieldCut.FindStringIndex(rest); loc != nil {
			desc = rest[:loc[0]]
		}
		it := &migItem{id: e.ID, kind: kind, tag: tag, desc: pystr.Strip(desc), fields: map[string]string{}}
		it.title = pystr.Strip(strings.TrimRight(pystr.Strip(m[3]), "."))
		for _, re := range []*regexp.Regexp{backlog.GHRefRe, backlog.GLRefRe} {
			if r := re.FindStringSubmatch(rest); r != nil && it.adopt == 0 {
				it.adopt, _ = itemid.Atoi(r[1])
			}
		}
		for _, name := range migOrder {
			v := pystr.Strip(strings.TrimRight(pystr.Strip(e.Fields.Get(strings.ToLower(name))), "."))
			if v != "" {
				it.fields[name] = v
			}
		}
		it.milestone = migMilestoneID.FindString(pystr.Strip(e.Fields.Milestone))
		it.since = pystr.Strip(e.Fields.Since)
		if t, ok := backlog.TypeByLetter(e.ID[:1]); ok {
			// Proof rows recorded since the sidecar existed are there, not in the detail file.
			sc, err := readOpt(filepath.Join(rota, t.Kind, e.ID+".proof"))
			if err != nil {
				return nil, err
			}
			if sc != nil {
				if s, end, ok := section.Find(*sc, "Proof"); ok {
					if at := strings.LastIndex((*sc)[:s], "## Proof"); at >= 0 {
						proof := pystr.Strip((*sc)[at:end])
						it.proof = &proof
					}
				}
			}
			d, err := readOpt(filepath.Join(rota, t.Kind, e.ID+".md"))
			if err != nil {
				return nil, err
			}
			if d != nil {
				detail := *d
				if s, end, ok := section.Find(detail, "Proof"); ok {
					if at := strings.LastIndex(detail[:s], "## Proof"); at >= 0 {
						if it.proof == nil {
							proof := pystr.Strip(detail[at:end])
							it.proof = &proof
						}
						detail = strings.Trim(detail[:at]+detail[end:], "\n")
					}
				}
				if pystr.Strip(detail) != "" {
					b := strings.Trim(detail, "\n")
					it.body = &b
				}
			}
		}
		var err error
		it.design, err = readOpt(filepath.Join(rota, rotatree.DesignsDir, e.ID+".md"))
		if err != nil {
			return nil, err
		}
		itemPlans, _, err := plans()
		if err != nil {
			return nil, err
		}
		if name, ok := itemPlans[e.ID]; ok {
			it.plan, err = readOpt(filepath.Join(rota, rotatree.PlansDir, name))
			if err != nil {
				return nil, err
			}
		}
		items = append(items, it)
	}
	// Related and Depends on refs to IDs that are not migrated (completed or
	// archived items) would dangle and could collide with future issue numbers:
	// drop them there and keep them as one body line each.
	migrating := map[string]bool{}
	for _, it := range items {
		migrating[it.id] = true
	}
	for _, it := range items {
		if it.body != nil {
			b := mapDepends(*it.body, func(id string) string {
				if migrating[id] {
					return id
				}
				if !slices.Contains(it.unmappedDeps, id) {
					it.unmappedDeps = append(it.unmappedDeps, id)
				}
				return ""
			})
			it.body = &b
			it.noteUnmapped("Depends on", it.unmappedDeps)
		}
		rel := it.fields["Related"]
		var toks []string
		seen := map[string]bool{}
		for _, t := range tokenMatches(rel) {
			if !seen[t.id] {
				seen[t.id] = true
				toks = append(toks, t.id)
			}
		}
		for _, t := range toks {
			if !migrating[t] {
				it.unmapped = append(it.unmapped, t)
			}
		}
		if len(it.unmapped) == 0 {
			continue
		}
		var kept []string
		for _, t := range toks {
			if migrating[t] {
				kept = append(kept, "["+t+"]")
			}
		}
		if len(kept) > 0 {
			it.fields["Related"] = strings.Join(kept, ", ")
		} else {
			delete(it.fields, "Related")
		}
		it.noteUnmapped("Related", it.unmapped)
	}
	return items, nil
}

// noteUnmapped keeps dropped refs as a line above the body: below it, the line
// would join the last section, and Depends on reads every ID in it as a ref.
func (it *migItem) noteUnmapped(where string, ids []string) {
	if len(ids) == 0 {
		return
	}
	text := where + " before migration (not migrated): " + strings.Join(ids, ", ")
	if it.body != nil {
		text += "\n\n" + *it.body
	}
	it.body = &text
}

var (
	dependsIDRe  = regexp.MustCompile(`\b` + itemid.IDPattern(1) + `\b`)
	dependsRefRe = regexp.MustCompile(`\[?` + dependsIDRe.String() + `\]?(?:,[ \t]*)?`)
)

// mapDepends replaces every item ID in the Depends on section of body with
// to(ID), and drops the ones to gives "" with the bullet they leave empty. It
// reads IDs inside paths too, as the readiness check does.
func mapDepends(body string, to func(id string) string) string {
	sec, ok := itembody.Section(body, itembody.DependsHeadRe)
	if !ok || !dependsIDRe.MatchString(sec) {
		return body
	}
	var kept []string
	for _, line := range strings.Split(sec, "\n") {
		out := dependsRefRe.ReplaceAllStringFunc(line, func(ref string) string {
			id := dependsIDRe.FindString(ref)
			if n := to(id); n != "" {
				return strings.Replace(ref, id, n, 1)
			}
			return ""
		})
		if out != line {
			out = strings.TrimRight(out, ", \t")
			if !strings.ContainsFunc(out, pystr.IsWord) {
				continue
			}
		}
		kept = append(kept, out)
	}
	content := strings.Trim(strings.Join(kept, "\n"), "\n")
	if content == "" {
		content = "None."
	}
	return itembody.SetSection(body, "Depends on", content)
}

// planMilestones is the planned and active milestones of .rota/milestones with
// their slice plans.
func planMilestones(root string, plans planFiles) ([]*migMilestone, error) {
	rota := rotatree.Dir(root)
	entries, err := readDirOpt(filepath.Join(rota, rotatree.MilestonesDir))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, "M") && strings.HasSuffix(n, ".md") {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var out []*migMilestone
	for _, name := range names {
		text := ""
		t, err := readOpt(filepath.Join(rota, rotatree.MilestonesDir, name))
		if err != nil {
			return nil, err
		}
		if t != nil {
			text = *t
		}
		fm, body := frontmatter.Parse(text)
		mid := frontmatter.Str(fm, "id")
		if mid == "" {
			mid = strings.TrimSuffix(name, ".md")
		}
		status := frontmatter.Str(fm, "status")
		if status != "planned" && status != "active" {
			continue
		}
		title := frontmatter.Str(fm, "title")
		if title == "" {
			if hm := migHeadingRe.FindStringSubmatch(body); hm != nil {
				title = pystr.Strip(hm[1])
			} else {
				title = mid
			}
		}
		summary := title
		if gm := migGoalRe.FindStringSubmatch(body); gm != nil {
			summary = strings.Join(strings.FieldsFunc(gm[1], pystr.IsSpace), " ")
		}
		ms := &migMilestone{id: mid, title: title, summary: summary, status: status, text: text}
		switch d := fm["depends"].(type) {
		case string:
			ms.depends = milestone.IDs(d)
		case []string:
			ms.depends = milestone.IDs(strings.Join(d, ", "))
		}
		_, slicePlans, err := plans()
		if err != nil {
			return nil, err
		}
		for _, p := range slicePlans[mid] {
			t, err := readOpt(filepath.Join(rota, rotatree.PlansDir, p.text))
			if err != nil {
				return nil, err
			}
			txt := ""
			if t != nil {
				txt = *t
			}
			ms.slices = append(ms.slices, migSlice{p.unit, txt})
		}
		out = append(out, ms)
	}
	return out, nil
}

// ---- item ID tokens ---------------------------------------------------------

type tokenMatch struct {
	start, end int
	id         string
}

// tokenMatches finds the item IDs in s the way the old TOKEN pattern did:
// (?<![\w/-])(IDPattern)(?!\w)(?!\.md), IDPattern being the central grammar.
func tokenMatches(s string) []tokenMatch {
	var out []tokenMatch
	for i := 0; i < len(s); {
		_, n := utf8.DecodeRuneInString(s[i:])
		if n == 1 && strings.IndexByte(itemid.ItemLetters, s[i]) >= 0 {
			prev, _ := utf8.DecodeLastRuneInString(s[:i])
			if i == 0 || !(pystr.IsWord(prev) || prev == '/' || prev == '-') {
				j := i + 1
				for j < len(s) {
					d, dn := utf8.DecodeRuneInString(s[j:])
					if !pystr.IsDigit(d) {
						break
					}
					j += dn
				}
				if j > i+1 {
					next, _ := utf8.DecodeRuneInString(s[j:])
					if (j == len(s) || !pystr.IsWord(next)) && !strings.HasPrefix(s[j:], ".md") {
						out = append(out, tokenMatch{i, j, s[i:j]})
						i = j
						continue
					}
				}
			}
		}
		i += n
	}
	return out
}

var bracketedRe = itemid.BracketedIDRe

package knowledge

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/l4ci/rota/internal/bulletfmt"
	"github.com/l4ci/rota/internal/pathglob"
	"github.com/l4ci/rota/internal/section"
)

var pathsField = regexp.MustCompile(`<!-- paths: (.*?) -->`)

// PathField encodes optional path scope without changing the dated bullet
// format. Patterns follow pathglob.Valid: slash-separated path.Match segments, ** as a whole segment spans directories.
func PathField(patterns []string) (string, error) {
	if len(patterns) == 0 {
		return "", nil
	}
	for _, p := range patterns {
		if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.Contains(p, "-->") {
			return "", fmt.Errorf("invalid relative path glob %q", p)
		}
		for _, part := range strings.Split(p, "/") {
			if part == ".." {
				return "", fmt.Errorf("path glob cannot leave its root: %q", p)
			}
		}
		if err := pathglob.Valid(p); err != nil {
			return "", fmt.Errorf("invalid path glob %q: %w", p, err)
		}
	}
	b, _ := json.Marshal(patterns)
	return "<!-- paths: " + string(b) + " -->", nil
}

// PathEntry is a complete knowledge bullet or active decision with its source.
type PathEntry struct{ ID, Text string }

func scopedMatch(block, file string) bool {
	m := pathsField.FindStringSubmatch(block)
	if m == nil {
		return false
	}
	var patterns []string
	if json.Unmarshal([]byte(m[1]), &patterns) != nil {
		return false
	}
	if _, err := PathField(patterns); err != nil {
		return false
	}
	for _, pattern := range patterns {
		if pathglob.Match(pattern, file) {
			return true
		}
	}
	return false
}

func relativeFile(root, file string) (string, bool) {
	rel, err := filepath.Rel(root, file)
	return filepath.ToSlash(rel), err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// PathEntries reads umbrella and applicable repo-local knowledge, plus the
// umbrella's active decisions. Umbrella patterns are relative to Root; repo
// patterns are relative to the registered repo. No tier or hit files are written.
//
// Each source fails alone: the entries of every readable one are returned beside
// the joined errors of the rest. Tiers are read only for a scope with a matching
// tiered bullet, and a bullet whose tier cannot be read is left out, since it may
// be deprecated.
func (s Store) PathEntries(file string) ([]PathEntry, error) {
	rel, inside := relativeFile(s.Root, file)
	if !inside {
		return nil, nil
	}
	var entries []PathEntry
	var errs []error
	readKnowledge := func(scope, relative string) error {
		p, err := s.KnowledgePath(scope)
		if err != nil {
			return err
		}
		content, err := ReadFile(p)
		if err != nil {
			return err
		}
		var tiers *Sidecar
		var tiersErr error
		loadTiers := sync.OnceFunc(func() { tiers, tiersErr = s.effectiveBackfilled(scope) })
		for _, topic := range section.Topics(content) {
			for _, b := range bulletfmt.Bullets(topic.Body) {
				title := b.Title
				block := strings.TrimSpace(topic.Body[b.Start:bulletfmt.EndOffset(topic.Body, b.Start)])
				if !scopedMatch(block, relative) {
					continue
				}
				tier := ""
				if tiered(topic.Name) {
					loadTiers()
					if tiersErr != nil {
						continue
					}
					e, _, err := tiers.Get(topic.Name, title)
					if err != nil {
						errs = append(errs, err)
						continue
					}
					tier = e.Tier
				}
				if tier != Deprecated {
					entries = append(entries, PathEntry{p + "::" + key(topic.Name, title), "Knowledge: " + topic.Name + "\n" + block})
				}
			}
		}
		return tiersErr
	}
	errs = append(errs, readKnowledge(Umbrella, rel))
	var names []string
	for name := range s.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if local, ok := relativeFile(s.Repos[name], file); ok {
			errs = append(errs, readKnowledge(name, local))
		}
	}
	content, err := ReadFile(s.decisionsPath())
	if err != nil {
		errs = append(errs, err) // content is "", so no decision matches
	}
	content = ActiveDecisions(content)
	for _, topic := range decisionTopics(content) {
		for _, entry := range topic.entries {
			block := content[entry.start:entry.end]
			if scopedMatch(block, rel) {
				entries = append(entries, PathEntry{s.decisionsPath() + "::" + topic.name + "::" + entry.title, "Decision (hard boundary): " + topic.name + "\n" + strings.TrimSpace(block)})
			}
		}
	}
	return entries, errors.Join(errs...)
}

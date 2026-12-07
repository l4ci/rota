package round

import (
	"regexp"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/labels"
)

// Decision types of a decision item (a `decision:<type>` label, a `Decision:`
// field on a file bullet).
const (
	DecisionResearch = labels.DecisionResearch
	DecisionGrilling = labels.DecisionGrilling
)

// Pick is the harness and model an item asks for; "" is no request.
type Pick struct{ Harness, Model string }

// modelID is what a model id may look like. The id lands in a shell launch
// line, and a label is typed by anyone who can triage the issue, so nothing
// else (spaces, quotes, `;`, `$`, backticks, a leading `-`) gets through.
var modelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,99}$`)

// ValidModel reports whether v is a usable model id.
func ValidModel(v string) bool { return modelID.MatchString(v) }

// CheckWorkerFlags validates explicit model and harness overrides without
// reading round state or the tracker. Empty values keep the caller's defaults.
func CheckWorkerFlags(model, kind string) error {
	if model != "" && !ValidModel(model) {
		return usage("--model %q is not a valid model id (letters, digits, . _ : / @ -)", model)
	}
	if kind != "" && !harness.Valid(kind) {
		return usage("--kind must be one of %s", strings.Join(harness.Kinds(), ", "))
	}
	return nil
}

// fileField reads a trailing `Harness:`/`Model:` field off a file-backend
// bullet; the value is one token.
var fileField = map[string]*regexp.Regexp{
	"Harness":  regexp.MustCompile(`\bHarness:\s*(\S+)`),
	"Model":    regexp.MustCompile(`\bModel:\s*(\S+)`),
	"Decision": regexp.MustCompile(`\bDecision:\s*(\S+)`),
}

// PickOf reads what an item asks for: the harness:<kind> and model:<id>
// labels of an issue, the Harness:/Model: fields of a file bullet. A harness
// value rota does not know, or two of either key on one issue, is a refusal
// naming the label.
func PickOf(caps backlog.Capabilities, it backlog.Item) (Pick, error) {
	var p Pick
	if !caps.IssueIDs {
		if m := fileField["Harness"].FindStringSubmatch(it.Line); m != nil {
			if !harness.Valid(m[1]) {
				return p, blocked(blockedby.HarnessLabel, "%s has Harness: %s: harness must be one of %s", it.ID, m[1], strings.Join(harness.Kinds(), ", "))
			}
			p.Harness = m[1]
		}
		if m := fileField["Model"].FindStringSubmatch(it.Line); m != nil {
			if !ValidModel(m[1]) {
				return p, blocked(blockedby.ModelLabel, "%s has Model: %s: not a valid model id", it.ID, m[1])
			}
			p.Model = m[1]
		}
		return p, nil
	}
	hs, ms := it.LabelsWithPrefix(harness.LabelPrefix), it.LabelsWithPrefix(labels.ModelPrefix)
	if len(hs) > 1 {
		return p, blocked(blockedby.HarnessLabel, "%s has more than one harness: label (%s): keep one", it.ID, strings.Join(hs, ", "))
	}
	if len(ms) > 1 {
		return p, blocked(blockedby.ModelLabel, "%s has more than one model: label (%s): keep one", it.ID, strings.Join(ms, ", "))
	}
	if len(hs) == 1 {
		v := ""
		for _, kind := range harness.Kinds() {
			if it.HasLabel(harness.LabelPrefix + kind) {
				v = kind
				break
			}
		}
		if v == "" {
			return p, blocked(blockedby.HarnessLabel, "%s has label %s: harness must be one of %s", it.ID, hs[0], strings.Join(harness.Kinds(), ", "))
		}
		p.Harness = v
	}
	if len(ms) == 1 {
		v, _ := it.CutLabelPrefix(ms[0], labels.ModelPrefix)
		if !ValidModel(v) {
			return p, blocked(blockedby.ModelLabel, "%s has label %s: not a valid model id (letters, digits, . _ : / @ -)", it.ID, ms[0])
		}
		p.Model = v
	}
	return p, nil
}

// DecisionOf reads an item's decision type: DecisionResearch, DecisionGrilling
// or "" for an ordinary item. An unknown type, or two decision: labels on one
// issue, is a refusal naming the label.
func DecisionOf(caps backlog.Capabilities, it backlog.Item) (string, error) {
	var v string
	if !caps.IssueIDs {
		m := fileField["Decision"].FindStringSubmatch(it.Line)
		if m == nil {
			return "", nil
		}
		v = m[1]
	} else {
		ds := it.LabelsWithPrefix(labels.DecisionPrefix)
		switch len(ds) {
		case 0:
			return "", nil
		case 1:
			v, _ = it.CutLabelPrefix(ds[0], labels.DecisionPrefix)
			for _, kind := range []string{DecisionResearch, DecisionGrilling} {
				if it.HasLabel(labels.DecisionPrefix + kind) {
					v = kind
					break
				}
			}
		default:
			return "", blocked(blockedby.DecisionLabel, "%s has more than one decision: label (%s): keep one", it.ID, strings.Join(ds, ", "))
		}
	}
	if v != DecisionResearch && v != DecisionGrilling {
		return "", blocked(blockedby.DecisionLabel, "%s has decision %s: must be %s or %s", it.ID, v, DecisionResearch, DecisionGrilling)
	}
	return v, nil
}

// String lists the pick as labels, for messages.
func (p Pick) String() string {
	var out []string
	if p.Harness != "" {
		out = append(out, labels.HarnessPrefix+p.Harness)
	}
	if p.Model != "" {
		out = append(out, labels.ModelPrefix+p.Model)
	}
	return strings.Join(out, " ")
}

// Where a worker's kind came from, as resolveKind reports it.
const (
	KindFromFlag  = harness.AuthorFromFlag
	KindFromLabel = harness.AuthorFromLabel
	// KindFromHarnesses is the first entry of round.harnesses, the project default.
	KindFromHarnesses = harness.AuthorFromProject
	KindFromSlot      = harness.AuthorFromSlot
	// KindFromSlotResume is the slot's kind kept because it resumes its own
	// issue, ahead of the project default.
	KindFromSlotResume = harness.AuthorFromResume
	KindFromDefault    = harness.AuthorFromDefault
	// KindFromUsage is the harness of the account with the most headroom
	// (round.harnesses and round.accounts).
	KindFromUsage = "usage"
)

// resolveKind is the harness and where it came from: --kind, else the item's
// label, else the first round.harnesses entry, else the slot's recorded kind, else claude.
// A slot resuming its own issue keeps its kind ahead of the project default.
func resolveKind(flag, label, project, slot string, resuming bool) (kind, source string) {
	s := harness.AuthorSources{Flag: flag, Labels: []string{harness.LabelPrefix + label}, Project: project, PriorSlot: slot}
	if resuming {
		s.ResumeSlot, s.PriorSlot = slot, ""
	}
	return harness.ResolveAuthor(s)
}

// resolveModel is the model: --model, else the item's label, else the tier
// map's entry; "" leaves the harness its own default.
func resolveModel(flag, label, tier string) string {
	for _, m := range []string{flag, label, tier} {
		if m != "" {
			return m
		}
	}
	return ""
}

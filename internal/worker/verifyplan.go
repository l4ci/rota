package worker

import (
	"errors"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/change"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/rotatree"
)

// tierPlan answers which commands verify one landing. The gate and the train
// each classify their change and hand the tier here, so the reduced list, the
// freeze override, the CI case and the GATE-TIER note have one owner (#5150).
type tierPlan struct {
	Tier   change.Tier
	Reason string
	// Cfg is the reduced config for the scratch tree; nil when the configured
	// test.full and test.e2e run.
	Cfg *GateConfig
	// Ran names the reduced tier's list ("test.docs"); "" when Cfg is nil.
	Ran     string
	Skipped []string
	// Note is the GATE-TIER line to add; "" when the tier is full.
	Note string
}

// tierPlanInput is a classified change and the facts that bound its tier.
type tierPlanInput struct {
	Subject string // the gate's slot, or "train"
	Base    string
	Span    string // the diff the files come from, for the failure reason
	Cfg     GateConfig
	Tier    change.Tier
	Reason  string
	// CI says test.fullWhere is ci: the tier is recorded, not applied.
	CI bool
	// ListFiles lists the files {files} stands for in a reduced list. It is
	// called only when that list uses {files}; deleted files stay in.
	ListFiles func() ([]string, error)
	// Frozen says a landing freeze binds Base, so the repair runs full tiers.
	Frozen func() bool
}

// tierFiles is what {files} stands for in a reduced list, paths from the
// project folder. A file outside it is an error: the list could not check it.
func tierFiles(root string, files []string) ([]string, error) {
	in := rotatree.ProjectFiles(root, files)
	if len(in) != len(files) {
		return nil, errors.New("a changed file lies outside the project folder")
	}
	return in, nil
}

// planTier builds the one plan. It fails closed: a file list it cannot read
// makes the tier full.
func planTier(in tierPlanInput) tierPlan {
	p := tierPlan{Tier: in.Tier, Reason: in.Reason}
	if in.CI {
		if in.Tier != change.TierFull {
			p.Note = fmt.Sprintf("GATE-TIER %s — %s (%s); not applied: test.fullWhere is ci, so CI runs its own checks", in.Subject, in.Tier, in.Reason)
		}
		return p
	}
	var files []string
	if (in.Tier == change.TierSmall && proof.HasFiles(in.Cfg.Small)) || (in.Tier == change.TierDocs && proof.HasFiles(in.Cfg.Docs)) {
		var err error
		if files, err = in.ListFiles(); err != nil {
			p.Tier, p.Reason = change.TierFull, fmt.Sprintf("could not list the files of %s for test.%s: %v", in.Span, in.Tier, err)
			return p
		}
	}
	cfg, ran, skipped := in.Cfg.forTier(in.Tier, files)
	if len(skipped) == 0 {
		return p
	}
	if in.Frozen() {
		p.Note = tierKeptNote(in.Subject, in.Tier, in.Reason, in.Base)
		return p
	}
	p.Cfg, p.Ran, p.Skipped = &cfg, ran, skipped
	p.Note = fmt.Sprintf("GATE-TIER %s — %s (%s); ran %s; skipped %s", in.Subject, in.Tier, in.Reason, ran, strings.Join(skipped, ", "))
	return p
}

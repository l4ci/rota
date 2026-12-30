package postgate

import (
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/landing"
	"time"
)

type GateResult = landing.GateResult
type TrainResult = landing.TrainResult

// GateTarget is the identity bookkeeping needs after execution.
type GateTarget struct{ Name, Branch, PR, Issue string }

// Approval checks the merge policy using lazily resolved files and thread.
type Approval interface {
	Check(string, func() ([]string, error), func() (landing.ApprovalThread, error)) (*exitcode.Refusal, error)
}

// GateOpts are the flags of `rota worker gate`.
type GateOpts struct {
	// NoWait is the autopilot's landing mode: defer if any gate or train is
	// running or queued, without entering the gate or waiting on the land lock.
	NoWait    bool
	Slot      string
	Base      string
	CheckOnly bool
	NoVerify  bool
	// PRBase is the branch the PR is expected to target when that is not Base:
	// a member of a stacked integration branch (#3098) merges onto the branch
	// under it but its PR targets the base that branch lands on.
	PRBase string
	// FinalSlice marks the PR as the last slice of a partial-slice issue, the
	// one PR allowed to close it (--final-slice). Without it a PR the forge
	// says closes a partial-slice issue is refused (stepCloses).
	FinalSlice bool
	// Prune makes a pass that releases an adopted slot also remove its
	// worktree and branch.
	Prune bool
	// Round reads the round lease for the gate's ledger entries; the gate makes
	// one when nil. A caller that writes more entries after the gate shares it.
	Round *landing.RoundMemo
	// LandVerified marks a landing step of a merge train (see Train): the
	// train merged the PRs together and verified that tree once, so this gate
	// only lands. It does not verify (no NO-VERIFY note either: the train
	// reports its own) and does not refuse a branch behind the base only
	// because an earlier train member landed.
	// LandTier records the member tier already selected by the train.
	LandTier     string
	LandVerified bool
	// LandVerifiedTip binds an integration PR's LandVerified to the tip its
	// train verified (#3096): a head pinned anywhere else refuses the merge,
	// since the skipped verify never saw it.
	LandVerifiedTip string
	// LandVerifiedBase is the base commit that verify merged: a base that moved
	// since refuses the merge for the same reason.
	LandVerifiedBase string
	// Integration is the record of the integration branch this PR lands, nil for
	// any other PR: its members' issues end with it.
	Integration *landing.Integration
	// HoldsLandLock says the caller already holds the repository's land lock
	// (the train does, through its landing steps), so the gate does not retake
	// it. Without it a gate takes the lock itself unless it is CheckOnly.
	HoldsLandLock bool
	// LandStarted and LandQueued are this landing's ledger facts: when it got
	// the land lock, and whether it had to queue for it. The gate fills them
	// when it takes the lock; a train passes its own to its landing steps.
	LandStarted time.Time
	LandQueued  bool
	// The review-verdict gate (B3) runs after provenance, also under CheckOnly.
	// It reads the verdict store itself (verdict.BlockingGate); a blocking
	// record stops the gate with verdict verdict-blocked and is returned as is.
	// NoVerdict is the only way past it, for a run another gate already judged.
	NoVerdict bool
	// VerdictRepo is the sub-repo name keying the store in an umbrella, else "".
	VerdictRepo string
	// CheckReviews makes the gate refuse a branch lacking the review verdicts
	// its resolved review depth needs, read with verdict.Recorded at the
	// checked tip (the full sha). Unset skips that check.
	CheckReviews bool
	// ReviewsOnly asks only whether the head has the review verdicts its depth
	// needs: a read-only run (CheckOnly with CheckReviews) that skips the stages
	// judging the branch itself (freshness, provenance, closes, claim, the
	// recorded verdict). It ends review-missing, fresh, or the verdict of a
	// stage before them (the forge, the slot, the PR). The autopilot asks it
	// before it gates, since the gate's freshness check runs first and reads a
	// done awaiting review as stale.
	ReviewsOnly bool
	// Observe is ReviewsOnly with no writes at all, for a read-only autopilot
	// preview: it judges the remote refs as last fetched instead of fetching,
	// and reads local verdicts only, without recovering PR verdict reports
	// into the store. Execution's own ReviewsOnly run does both.
	Observe bool
	// Approval is the merge-approval gate (B1), run after provenance and right
	// before the merge, never under CheckOnly. Its thread comes from the
	// resolved target. A refusal or an error stops the gate with verdict
	// approval-required; the refusal lands in GateResult.Refusal
	// and its error, or an adapter's own, is returned as is. Nil skips approval.
	Approval Approval
	// ItemBody reads the body of an item (#899), whose `## Try it` steps the
	// gate runs on the scratch merge after test.full and test.e2e. found is
	// false for an item the backend does not know. nil leaves the behaviour
	// run out: callers that did not wire it.
	ItemBody func(issue string) (body string, found bool, err error)
	// BehaviourDir turns a CheckOnly gate into the train's behaviour step
	// (#915): once the checks pass, the item's Try it steps run in this
	// directory, the train's scratch tree with the member merged. A failing step
	// ends the gate with verify-failed, as at the gate's own merge.
	BehaviourDir string
}

// TrainOpts are the flags of `rota worker train`.
type TrainOpts struct {
	// NoWait is GateOpts.NoWait for an autopilot train.
	NoWait bool
	// LandStarted and LandQueued are GateOpts' landing facts for the train.
	LandStarted time.Time
	LandQueued  bool
	Targets     []string // slot names or PR refs, in merge order
	// Round reads the round lease for the train's ledger entries; Train makes
	// one when nil, so the whole train reads the lease once.
	Round *landing.RoundMemo
	Base  string
	// SyncBase is the project base branch to merge into Base before the
	// members, when Base is a milestone branch; "" for a train on the base.
	SyncBase string
	// LandGreen lands the verified prefix before the culprit when the train
	// fails verification.
	LandGreen bool
	// OnFail is what a red tier does next: OnFailBisect (the default, "") bisects
	// growing prefixes to name a culprit; OnFailStop ends the train at once with
	// the failure as evidence and no attribution.
	OnFail string
	// NoVerify lets the train run with an empty test.full (it is refused
	// otherwise); a set test.full is still run.
	NoVerify bool
	// FinalSlice names the targets that are the last slice of their
	// partial-slice issue (GateOpts.FinalSlice, per member).
	FinalSlice []string
	// Approve is the merge-approval check for the whole train: files lists the
	// union of the paths the members change.
	Approve func(thread func() (landing.ApprovalThread, error), files func() ([]string, error)) (*exitcode.Refusal, error)
	// VerdictRepo is GateOpts.VerdictRepo, used for every member's check.
	VerdictRepo string
	// CheckReviews is GateOpts.CheckReviews, run for every member's check.
	CheckReviews bool
	// Order replaces the computed merge order; see orderTrain.
	Order []string
	// Say receives each line of the order report before the scratch merge.
	Say func(string)
	// Plan previews the train: it checks the members and maps their conflicts,
	// then answers with TrainResult.Plan. No tests run, nothing is pushed and the
	// land lock is not taken.
	Plan bool
	// ItemBody is GateOpts.ItemBody for every member's behaviour run (#915);
	// nil leaves the run out.
	ItemBody func(issue string) (body string, found bool, err error)
	// Integration names the integration branch of the round
	// (integration/r<round>-<name>): the members merge into it, it is pushed
	// and verified, and nothing lands on Base. "" is a plain train.
	Integration string
	// Onto stacks the integration branch on another open one (by name): the
	// branch is built on that branch's tip and its PR targets it, until it
	// lands (#3098). "" is an integration branch on Base.
	Onto string
	// RequestID is the receipt id of this call. When set, the train writes a
	// live marker under it (see TrainRun) so `rota worker train cancel` can
	// find and stop it; "" writes none.
	RequestID string
}

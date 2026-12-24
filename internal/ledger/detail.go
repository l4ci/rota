package ledger

import (
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/tracker"
)

// Detail keys. Each entry kind's keys are listed here and nowhere else (the
// fields of one verification suite are VerificationSuite's tags): the
// constructors below write them and the accessors on Entry read them, so a
// rename is a compile error and a typo cannot read as absent. The jsonl spelling
// is the on-disk format and does not change.
const (
	keyHeadroom    = "headroom"  // assign, done, park, held rows: quota left on the account
	keyBundle      = "bundle"    // assign: the bundled issue ids, comma-joined
	keyPlacement   = "placement" // assign: where the slot was placed and why
	keyVerdict     = "verdict"   // gate, train
	keyBase        = "base"
	keyMergeCommit = "mergeCommit"
	keyChecks      = "checks"
	keySHA         = "sha"       // gate: the head the gate judged
	keyTier        = "tier"      // gate, train, verification
	keySkipped     = "skipped"   // gate, train
	keyRequestID   = "requestId" // train
	keyTrain       = "train"     // gate: the row is a train member
	keyCulprit     = "culprit"   // gate: the train member that broke it
	keyBy          = "by"        // merge: who merged
	keyWall        = "wallSeconds"
	keySuites      = "suites"
	keyPRs         = "prs"
	keyCount       = "count"     // bounce
	keyFrom        = "from"      // transfer: the slot the issue left
	keyCapReason   = "capReason" // transfer
	keyLoser       = "loser"     // pick
	keyTitle       = "title"     // create
	keyTarget      = "target"    // create
	keyBranch      = "branch"    // adopt
	keyMerged      = "merged"    // park
	keyResetsAt    = "resetsAt"  // limited
	keyWindow      = "window"    // limited
	keySeq         = "seq"       // review-reply and every-row worker events
	keyEvent       = "event"
	keyBody        = "body"
	keyFromAcct    = "fromAccount" // switch
	keyFromKind    = "fromHarness"
	keyCheckpoint  = "checkpoint"
	keyCause       = "cause"     // bounce
	keySeverity    = "severity"  // bounce
	keyKind        = "kind"      // bounce: the verdict kind
	keyHead        = "head"      // bounce
	keyForced      = "forced"    // bounce
	keyStartedAt   = "startedAt" // gate, train: when the landing began
	keyReadyAt     = "readyAt"   // gate: when the PR became ready; train: per PR
	keyWaited      = "waited"    // gate, train: why the PR waited
	keyReason      = "reason"    // hold

	// Session keys (SessionDetail, SetUnavailable).
	keySession        = "session"
	keyTranscript     = "transcript"
	keyTokens         = "tokens"
	keySubagents      = "subagents"
	keyTranscriptCopy = "transcriptCopy"
)

// detail builds a Detail object from key, value pairs. A nil value, a nil
// *float64 and an empty string are skipped: absent means unknown.
func detail(kv ...any) *jsonx.Object {
	o := jsonx.NewObject()
	for i := 0; i+1 < len(kv); i += 2 {
		v := kv[i+1]
		switch t := v.(type) {
		case nil:
			continue
		case *float64:
			if t == nil {
				continue
			}
			v = *t
		case *bool:
			if t == nil {
				continue
			}
			v = *t
		case string:
			if t == "" {
				continue
			}
		}
		o.Set(kv[i].(string), v)
	}
	return o
}

// HeadroomDetail is the detail of a done row, or the start of an assign, park
// or held row's: the account's headroom when known.
func HeadroomDetail(headroom *float64) *jsonx.Object { return detail(keyHeadroom, headroom) }

// AssignDetail is the detail of an assign row.
func AssignDetail(headroom *float64, bundle, placement string) *jsonx.Object {
	return detail(keyHeadroom, headroom, keyBundle, bundle, keyPlacement, placement)
}

// GateDetailAt is the detail of a gate row. skipped is a []any of tier names or
// nil; sha is the head the gate judged ("" when unknown): it lets a later
// reader tell a verdict on an older head from one on the current head.
func GateDetailAt(verdict, tier string, skipped any, sha string, mergeCommit ...string) *jsonx.Object {
	d := detail(keyVerdict, verdict, keyTier, tier, keySkipped, skipped, keySHA, sha)
	if len(mergeCommit) > 0 && mergeCommit[0] != "" {
		d.Set(keyMergeCommit, mergeCommit[0])
	}
	return d
}

// TrainDetail is the detail of a train row.
func TrainDetail(verdict, tier string, skipped any, requestID string) *jsonx.Object {
	return detail(keyVerdict, verdict, keyTier, tier, keySkipped, skipped, keyRequestID, requestID)
}

// TrainMemberDetail is the detail of a gate row a train wrote for a member
// that was not gated on its own. verdict is empty for a member that passed.
func TrainMemberDetail(verdict, culprit string) *jsonx.Object {
	return detail(keyVerdict, verdict, keyTrain, true, keyCulprit, culprit)
}

// MergeRemoteDetail is the detail of a merge row for a PR merged outside rota.
func MergeRemoteDetail() *jsonx.Object { return detail(keyBy, "remote") }

// VerificationDetail is the detail of a verification row; prs may be empty.
func VerificationDetail(tier string, wallSeconds float64, suites []VerificationSuite, prs []string) *jsonx.Object {
	d := detail(keyTier, tier, keyWall, wallSeconds, keySuites, suites)
	if len(prs) > 0 {
		d.Set(keyPRs, prs)
	}
	return d
}

// Bounce causes.
const (
	CauseReviewVerdict  = "review-verdict"  // a failing review verdict at the head
	CauseReviewComments = "review-comments" // review input on the PR was relayed
	CauseFollowUp       = "follow-up"       // a person asked for more on a queued PR
	CauseOrchestrator   = "orchestrator"    // sent back with no failing verdict at the head
)

// BounceFacts is why one bounce happened. Severity and Kind come from the
// review verdicts at Head and stay empty when there are none.
type BounceFacts struct {
	Cause, Severity, Kind, Head string
	Forced                      bool
}

// BounceDetail is the detail of a bounce row: the item's bounce count and why.
func BounceDetail(count int, f BounceFacts) *jsonx.Object {
	return detail(keyCount, count, keyCause, f.Cause, keySeverity, f.Severity, keyKind, f.Kind, keyHead, f.Head, keyForced, f.Forced)
}

// Reasons a PR waited to land. The set is open: a reader keeps a value it
// does not know.
const (
	WaitTrainFill = "train-fill"
	WaitLandLock  = "land-lock"
	WaitCap       = "cap"
)

// LandingFacts is what a landing row says beyond its verdict. A zero StartedAt
// or ReadyAt is unknown and left out.
type LandingFacts struct {
	StartedAt, ReadyAt time.Time
	Waited             []string
}

// AddTo writes the facts on a gate row's detail.
func (f LandingFacts) AddTo(d *jsonx.Object) {
	if !f.StartedAt.IsZero() {
		d.Set(keyStartedAt, stamp.Format(f.StartedAt))
	}
	if !f.ReadyAt.IsZero() {
		d.Set(keyReadyAt, stamp.Format(f.ReadyAt))
	}
	if len(f.Waited) > 0 {
		d.Set(keyWaited, jsonx.Strings(f.Waited))
	}
}

// AddTrainLanding writes a train row's facts: one start, the ready time of
// each PR that has one, and every reason any of them waited.
func AddTrainLanding(d *jsonx.Object, started time.Time, readyAt map[string]time.Time, waited []string) {
	LandingFacts{StartedAt: started, Waited: waited}.AddTo(d)
	if len(readyAt) == 0 {
		return
	}
	o := jsonx.NewObject()
	for _, pr := range sortedKeys(readyAt) {
		o.Set(pr, stamp.Format(readyAt[pr]))
	}
	d.Set(keyReadyAt, o)
}

// ReviewDetail is the detail of a review row: the head under review.
func ReviewDetail(sha string) *jsonx.Object { return detail(keySHA, sha) }

// HoldDetail is the detail of a hold row.
func HoldDetail(reason string) *jsonx.Object { return detail(keyReason, reason) }

// HoldReason reads a hold row's reason.
func (e Entry) HoldReason() string { return e.detailStr(keyReason) }

// BounceCause reads a bounce row's cause, "" on rows written before it.
func (e Entry) BounceCause() string { return e.detailStr(keyCause) }

// Waited reads why a landing row's PR waited.
func (e Entry) Waited() []string {
	if e.Detail == nil {
		return nil
	}
	v, _ := e.Detail.Get(keyWaited)
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// StartedAt and ReadyAt read a gate row's times; ok is false when unknown.
func (e Entry) StartedAt() (time.Time, bool) { return e.detailTime(keyStartedAt) }

// ReadyAt reads when the landed PR became ready.
func (e Entry) ReadyAt() (time.Time, bool) { return e.detailTime(keyReadyAt) }

func (e Entry) detailTime(key string) (time.Time, bool) {
	t, err := stamp.Parse(e.detailStr(key))
	return t, err == nil
}

// TransferDetail is the detail of a transfer row.
func TransferDetail(from, capReason string) *jsonx.Object {
	return detail(keyFrom, from, keyCapReason, capReason)
}

// PickDetail is the detail of a pick row: the slot whose attempt lost.
func PickDetail(loser string) *jsonx.Object { return detail(keyLoser, loser) }

// CreateDetail is the detail of a create row.
func CreateDetail(title, target string) *jsonx.Object {
	return detail(keyTitle, title, keyTarget, target)
}

// AdoptDetail is the detail of an adopt row: the branch taken over.
func AdoptDetail(branch string) *jsonx.Object { return detail(keyBranch, branch) }

// ParkDetail is the detail of a park row before its session keys are added;
// a nil merged is left out (unknown).
func ParkDetail(merged *bool) *jsonx.Object { return detail(keyMerged, merged) }

// LimitedDetail is the detail of a limited row.
func LimitedDetail(resetsAt, window string) *jsonx.Object {
	return detail(keyResetsAt, resetsAt, keyWindow, window)
}

// SwitchDetail is the detail of a switch row.
func SwitchDetail(fromAccount, fromHarness, checkpoint string) *jsonx.Object {
	return detail(keyFromAcct, fromAccount, keyFromKind, fromHarness, keyCheckpoint, checkpoint)
}

// ReplyDetail is the detail of a worker-event row that is kept every time;
// event and body are empty for an event with no row body.
func ReplyDetail(event, body string, seq int) *jsonx.Object {
	return detail(keyEvent, event, keyBody, body, keySeq, seq)
}

// Verdict reads a gate or train row's verdict, "" when absent.
func (e Entry) Verdict() string { return e.detailStr(keyVerdict) }

// GateSHA reads the head a gate row judged, "" when the row has none.
func (e Entry) GateSHA() string { return e.detailStr(keySHA) }

// Tier reads a gate, train or verification row's tier, "" when absent.
func (e Entry) Tier() string { return e.detailStr(keyTier) }

// IsTrainMember reports whether a gate row was written for a train member.
func (e Entry) IsTrainMember() bool { return e.Detail != nil && jsonx.Bool(e.Detail, keyTrain) }

// RequestID reads a train row's request id.
func (e Entry) RequestID() string { return e.detailStr(keyRequestID) }

// Headroom reads the headroom a row recorded; ok is false when unknown.
func (e Entry) Headroom() (float64, bool) { return e.detailFloat(keyHeadroom) }

// CapReason reads a transfer row's cap reason.
func (e Entry) CapReason() string { return e.detailStr(keyCapReason) }

// TransferFrom reads the slot a transfer row's issue left.
func (e Entry) TransferFrom() string { return e.detailStr(keyFrom) }

// CreateTitle reads a create row's normalized title.
func (e Entry) CreateTitle() string { return e.detailStr(keyTitle) }

// CreateTarget reads a create row's target.
func (e Entry) CreateTarget() string { return e.detailStr(keyTarget) }

// AdoptedBranch reads an adopt row's branch.
func (e Entry) AdoptedBranch() string { return e.detailStr(keyBranch) }

// detailStr reads a string field of the entry's detail, "" when absent.
func (e Entry) detailStr(key string) string {
	if e.Detail == nil {
		return ""
	}
	return jsonx.Str(e.Detail, key)
}

// detailFloat reads a numeric field of the entry's detail; ok is false when
// absent, so "unknown" never reads as 0.
func (e Entry) detailFloat(key string) (float64, bool) {
	if e.Detail == nil {
		return 0, false
	}
	switch v, _ := e.Detail.Get(key); t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case interface{ Float64() (float64, error) }:
		f, err := t.Float64()
		return f, err == nil
	}
	return 0, false
}

// MergeCommit is the commit that actually landed, distinct from the checked head.
func (e Entry) MergeCommit() string { return e.detailStr(keyMergeCommit) }

// BaseCheckDetail records a full check of the base tree.
func BaseCheckDetail(base, verdict, sha string, checks []string) *jsonx.Object {
	return detail(keyBase, base, keyVerdict, verdict, keySHA, sha, keyChecks, checks)
}

// EscapeDetail records the landed commit and failed checks of an escape.
func EscapeDetail(sha string, checks []string) *jsonx.Object {
	return detail(keySHA, sha, keyChecks, checks)
}

// Base is the branch a base-check row verified; old baseless rows are unproven.
func (e Entry) Base() string { return e.detailStr(keyBase) }

// CulpritKey identifies one escaped PR or hand-pushed commit across ref spellings.
func CulpritKey(pr, sha string) string {
	pr = strings.TrimSpace(pr)
	sha = strings.ToLower(strings.TrimSpace(sha))
	if !(len(pr) >= 7 && strings.HasPrefix(sha, strings.ToLower(pr))) {
		if n, ok := tracker.PRNumber(pr); ok {
			return "pr:" + strconv.Itoa(n)
		}
	}
	if sha != "" {
		return "sha:" + sha
	}
	if pr != "" {
		return "sha:" + strings.ToLower(pr)
	}
	return ""
}

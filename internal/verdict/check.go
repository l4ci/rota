package verdict

import "github.com/l4ci/rota/internal/git"

// BlockedError is an explicit landing hold, a recorded FAIL, or a review at the gate's head with a
// blocking finding, that stops branch from shipping (B3). Stale is set when the
// branch has moved past the reviewed commit. Finding is the title of the
// blocking finding when that is what blocks.
type BlockedError struct {
	Hold    bool
	Repo    string
	Branch  string
	Record  Record
	Stale   bool
	Finding string
}

func (e *BlockedError) Error() string {
	if e.Hold {
		return "CONCERNS hold on " + e.Branch + " at " + e.Record.Sha + "; waiting for an independent review at a new head or release with `" + e.ReleaseCommand() + "`; not shipped"
	}
	if e.Finding != "" {
		return e.Record.Kind + " " + e.Record.Verdict + " recorded for " + e.Branch + " with a blocking finding (" + e.Finding + "); not shipped"
	}
	return e.Record.Kind + " " + e.Record.Verdict + " recorded for " + e.Branch + "; not shipped"
}

// Runner runs git in one checkout.
type Runner interface {
	Run(args ...string) (git.Result, error)
}

// Check reads the verdict store for one checkout. It is the one owner of the
// ship blocking rule. The worker gate and train tick use BlockingGate instead.
type Check struct {
	Git   Runner
	Store Store
	Repo  string // sub-repo name in an umbrella, else ""
	// StoreErr is the LoadStrict error for Store; set, every check refuses.
	StoreErr error
}

// Block returns a *BlockedError when a recorded FAIL blocks branch, nil
// when nothing does.
func (v Check) Block(branch string) error {
	return v.blockAt(branch, "", false)
}

// Head is the short sha of branch in the checkout, "" when it cannot be read.
// Block and the callers that refresh the store before it share this lookup.
func (v Check) Head(branch string) string {
	if v.Git == nil {
		return ""
	}
	head, _ := ResolveHead(v.Git, branch)
	return head
}

// BlockAt uses the known PR head when the branch is absent or stale locally.
// An empty head keeps Block's existing local-ref behavior.
func (v Check) BlockAt(branch, head string) error {
	return v.blockAt(branch, head, true)
}

// blockAt keeps opening a PR possible while enforcing holds on landing.
func (v Check) blockAt(branch, head string, landing bool) error {
	if v.StoreErr != nil {
		return v.StoreErr
	}
	list := v.Store.Branch(v.Repo, branch)
	if landing {
		if held, ok := Held(list); ok {
			if head == "" {
				head = v.Head(branch)
			}
			return &BlockedError{Branch: branch, Record: held, Hold: true, Repo: v.Repo, Stale: !AtHead(held, head)}
		}
	}
	// Keep local records' old stale semantics, but bind recovered reports to
	// the supplied PR head (or the branch tip on the ordinary ship path).
	r, ok := Blocking(list)
	hasReports := false
	for _, record := range list {
		hasReports = hasReports || record.FromReport
	}
	if !ok && !hasReports {
		return nil
	}
	if head == "" {
		head = v.Head(branch)
	}
	list = ForHead(list, head)
	r, ok = Blocking(list)
	if !ok {
		return nil
	}
	return &BlockedError{Branch: branch, Record: r, Stale: !AtHead(r, head)}
}

// ReleaseCommand names the exact scoped command that ends this hold.
func (e *BlockedError) ReleaseCommand() string {
	repo := e.Repo
	if repo == "" {
		repo = e.Record.Repo
	}
	return ReleaseCommand(repo, e.Branch)
}

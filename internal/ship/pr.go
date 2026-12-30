package ship

import (
	"context"
	"strings"

	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
)

// Forge is the part of the tracker adapter opening a PR needs.
type Forge interface {
	Provider() string
	PRNeedsBase() bool
	OpenPRs(ctx context.Context) ([]tracker.PR, error)
	PRCreate(ctx context.Context, s tracker.PRSpec) (string, error)
}

// PRRequest is one PR to open. Body is the text as given; the Closes lines
// are appended to it, except for an issue the body names on a Refs line.
type PRRequest struct {
	Branch, Title, Body string
	Items               []string
}

// PRPorts are what OpenPR cannot decide itself. Closes turns item IDs into
// the `Closes #n` lines (empty in file mode and on a key-based tracker) and
// the items the PR described by src will not close; Verdict is the B3 gate; Base
// resolves the base branch for a forge that needs one. Their errors pass
// through unchanged.
type PRPorts struct {
	Git     Git
	Forge   Forge
	Closes  func(ids []string, src tracker.ClosingSource) (lines string, unlinked []string, err error)
	Verdict func(branch string) error
	Base    func() (string, error)
	// Remote is the git remote the branch is pushed to; empty means origin.
	Remote string
}

// PR is the branch's pull request. Number is 0 when the URL carries none.
// Unlinked lists the --items this PR will not close. Existing means the branch
// already had it open; Changed is false when that PR had every commit already.
type PR struct {
	URL, Provider     string
	Number            int
	Unlinked          []string
	Existing, Changed bool
}

// OpenPR pushes the branch and opens the PR, or returns the branch's open one
// with its text untouched: a forge refuses a second PR for one head. The Closes
// lines, the verdict gate and the PR lookup come before the push, so a bad item
// ID or a blocked branch leaves nothing pushed.
func OpenPR(ctx context.Context, p PRPorts, r PRRequest) (PR, error) {
	body := r.Body
	lines, unlinked, err := p.Closes(r.Items, tracker.ClosingSource{Body: r.Body, Title: r.Title, Branch: r.Branch})
	if err != nil {
		return PR{}, err
	}
	if lines = dropReferenced(lines, r.Body); lines != "" {
		body += "\n\n" + lines
	}
	if err := p.Verdict(r.Branch); err != nil {
		return PR{}, err
	}
	prs, err := p.Forge.OpenPRs(ctx)
	if err != nil {
		return PR{}, err
	}
	open, existing := tracker.BranchPR(prs, r.Branch)
	var base string
	if existing {
		// The open PR's own title and body decide what its merge closes.
		if _, unlinked, err = p.Closes(r.Items, tracker.ClosingSource{Body: open.Body, Title: open.Title, Branch: r.Branch}); err != nil {
			return PR{}, err
		}
	} else if p.Forge.PRNeedsBase() {
		if base, err = p.Base(); err != nil {
			return PR{}, err
		}
	}
	remote := p.Remote
	if remote == "" {
		remote = "origin"
	}
	push, err := p.Git.Run("push", "--porcelain", "-u", remote, r.Branch)
	if err != nil {
		return PR{}, err
	}
	if push.ExitCode != 0 {
		return PR{}, &GitError{Msg: "git push -u " + remote + " " + r.Branch + " failed: " + strutil.FirstLine(push.Stderr)}
	}
	if existing {
		// --porcelain marks a ref that was up to date with "=".
		changed := !strings.HasPrefix(push.Stdout, "=\t") && !strings.Contains(push.Stdout, "\n=\t")
		return PR{URL: open.URL, Provider: p.Forge.Provider(), Number: open.Number, Unlinked: unlinked, Existing: true, Changed: changed}, nil
	}
	url, err := p.Forge.PRCreate(ctx, tracker.PRSpec{Title: r.Title, Body: body, Head: r.Branch, Base: base})
	if err != nil {
		return PR{}, err
	}
	pr := PR{URL: url, Provider: p.Forge.Provider(), Unlinked: unlinked, Changed: true}
	if ref, ok := tracker.ParsePRURL(url); ok {
		pr.Number = ref.Number
	}
	return pr, nil
}

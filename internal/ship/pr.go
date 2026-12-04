package ship

import (
	"context"

	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
)

// Forge is the part of the tracker adapter opening a PR needs.
type Forge interface {
	Provider() string
	PRNeedsBase() bool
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

// PR is the opened pull request. Number is 0 when the URL carries none.
// Unlinked lists the --items this PR will not close.
type PR struct {
	URL, Provider string
	Number        int
	Unlinked      []string
}

// OpenPR pushes the branch and opens the PR. The Closes lines and the verdict
// gate come before the push, so a bad item ID or a blocked branch leaves
// nothing pushed.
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
	var base string
	if p.Forge.PRNeedsBase() {
		if base, err = p.Base(); err != nil {
			return PR{}, err
		}
	}
	remote := p.Remote
	if remote == "" {
		remote = "origin"
	}
	push, err := p.Git.Run("push", "-u", remote, r.Branch)
	if err != nil {
		return PR{}, err
	}
	if push.ExitCode != 0 {
		return PR{}, &GitError{Msg: "git push -u " + remote + " " + r.Branch + " failed: " + strutil.FirstLine(push.Stderr)}
	}
	url, err := p.Forge.PRCreate(ctx, tracker.PRSpec{Title: r.Title, Body: body, Head: r.Branch, Base: base})
	if err != nil {
		return PR{}, err
	}
	pr := PR{URL: url, Provider: p.Forge.Provider(), Unlinked: unlinked}
	if ref, ok := tracker.ParsePRURL(url); ok {
		pr.Number = ref.Number
	}
	return pr, nil
}

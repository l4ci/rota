// Package forgeconfirm owns the bounded confirmation of an accepted forge
// merge. It has no tracker dependency so adapters and landing callers can
// share the rule without depending on each other.
package forgeconfirm

import "fmt"

// NotMergedError means the forge still reports an unmerged PR after waiting.
// A provider may distinguish a pending merge (for example a locked GitLab MR)
// from a refusal when translating this error.
type NotMergedError struct{ State string }

func (e *NotMergedError) Error() string {
	return fmt.Sprintf("PR is %s after the merge call; nothing was merged", e.State)
}

// Await reads the state and merge SHA up to five times, waiting between reads
// until both MERGED and a SHA appear. A merged PR with no SHA is returned with
// an empty SHA: callers can confirm a fast-forward using its verified head.
// wait supplies the caller's clock and interval. The final unmerged read keeps
// the gate's final wait; merged-without-SHA waits only between reads.
func Await(read func() (state, sha string, err error), wait func() error) (string, error) {
	var state, sha string
	for i := 0; i < 5; i++ {
		var err error
		state, sha, err = read()
		if err != nil {
			return "", err
		}
		if state == "MERGED" && sha != "" {
			return sha, nil
		}
		if state != "MERGED" || i < 4 {
			if err := wait(); err != nil {
				return "", err
			}
		}
	}
	if state != "MERGED" {
		return "", &NotMergedError{State: state}
	}
	return sha, nil
}

package pushhook

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/l4ci/rota/internal/git"
)

// Check judges the actual updates git supplied, independent of shell or harness.
func Check(ctx context.Context, run git.Runner, wt, own string, bases []string, input io.Reader) error {
	scanner := bufio.NewScanner(input)
	for scanner.Scan() {
		row := strings.Fields(scanner.Text())
		if len(row) != 4 {
			return fmt.Errorf("malformed pre-push ref update")
		}
		local, remote, old := row[1], row[2], row[3]
		if !objectID(local) || !objectID(old) || !strings.HasPrefix(remote, "refs/") {
			return fmt.Errorf("malformed pre-push ref update")
		}
		for _, base := range append([]string{"main", "master"}, bases...) {
			if base != "" && remote == "refs/heads/"+base {
				return fmt.Errorf("workers never push to base branch %s; open a PR", base)
			}
		}
		if remote == "refs/heads/"+own {
			continue
		}
		if zeroID(local) {
			return fmt.Errorf("workers cannot delete non-own ref %s", remote)
		}
		if zeroID(old) {
			continue
		}
		r, err := run(ctx, wt, "merge-base", "--is-ancestor", old, local)
		if err != nil {
			return fmt.Errorf("check ancestry for %s: %w", remote, err)
		}
		if r.ExitCode != 0 {
			return fmt.Errorf("workers cannot rewrite non-own ref %s (ancestry check exited %d)", remote, r.ExitCode)
		}
	}
	return scanner.Err()
}

func zeroID(s string) bool { return strings.Trim(s, "0") == "" }
func objectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

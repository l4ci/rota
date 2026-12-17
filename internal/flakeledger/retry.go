package flakeledger

import (
	_ "embed"
	"regexp"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/gotestout"
)

// infrastructureMarkers lists one regexp alternative per line. It is the single
// owner of the rule: test/gate-go.py reads the same file for the gate's package
// retry, so a marker added here reaches both retry loops.
//
//go:embed infrastructure-markers.txt
var infrastructureMarkers string

// Unknown output stays red. Even an assertion summary must not hide a
// process/infrastructure failure in another package of the same command.
var retryInfrastructure = regexp.MustCompile(`(?im)` + strings.ReplaceAll(strings.TrimSpace(infrastructureMarkers), "\n", "|"))

// FailureNames carries the named failures and their runner's naming rules.
type FailureNames struct {
	Tests []string
	Go    bool // Go names may use parent/subtest coverage; JS names match exactly.
}

// RetryEligible reports whether a red check may be rerun once: exit 1, a
// named assertion failure (go test, Playwright, Vitest or node --test output), not excused by the test ledger (excused) and no
// infrastructure signature. It returns the failing tests the entry names. The
// clean-tree and cancellation checks need the environment and stay with the caller.
func RetryEligible(exitCode int, output string, excused bool) (tests []string, ok bool) {
	if exitCode != 1 || excused {
		return nil, false
	}
	failures, ok := AssertionFailures(output)
	return failures.Tests, ok
}

// AssertionFailures names failures from recognised Go and JS runners. Unknown
// output and known infrastructure failures cannot be covered by test names,
// whether the caller is considering a retry or a ledger exclusion.
func AssertionFailures(output string) (failures FailureNames, ok bool) {
	if retryInfrastructure.MatchString(output) {
		return FailureNames{}, false
	}
	if tests, assertion := gotestout.FailingTests(output); assertion {
		return FailureNames{Tests: tests, Go: true}, true
	}
	tests, ok := gotestout.JSFailures(output)
	return FailureNames{Tests: tests}, ok
}

// NewEntry builds the recovery record shared by the wrapper retry and the
// gate sub-check path.
func NewEntry(check string, tests []string, tree string, ts time.Time, first, retry Run) Entry {
	return Entry{RetryScope: "full", Check: check, Tests: tests, Tree: tree, TS: ts.UTC(), First: first, Retry: retry}
}

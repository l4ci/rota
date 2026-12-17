package config

import (
	"fmt"
	"regexp"
)

// agentRe is a name usable in a branch and a worktree directory.
var agentRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// ValidName reports whether n is usable as an agent or support machine name.
func ValidName(n string) bool { return agentRe.MatchString(n) }

// CheckName returns a field-prefixed error for a name unusable in a branch.
func CheckName(field, n string) error {
	if ValidName(n) {
		return nil
	}
	return fmt.Errorf("%s: %q is not a lowercase name usable in a branch (letters, digits, -)", field, n)
}

// ParseRoundRoster trims names and drops blanks before checking names,
// duplicates and an empty roster. Entry types are checked before name rules.
func ParseRoundRoster(value any) ([]string, error) {
	names, err := StringList("round.roster", value)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, n := range names {
		if err := CheckName(RoundRosterKey, n); err != nil {
			return nil, err
		}
		if seen[n] {
			return nil, fmt.Errorf("round.roster: %q is listed twice", n)
		}
		seen[n] = true
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("round.roster is empty")
	}
	return names, nil
}

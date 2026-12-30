package proof

import (
	"regexp"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/shlex"
)

const filesToken = "{files}"

// HasFiles reports whether a shell line or any argument uses {files}. Callers
// choose and collect their own changed-file set, only when this is true.
func HasFiles(cmds []string) bool {
	for _, cmd := range cmds {
		if strings.Contains(cmd, filesToken) {
			return true
		}
	}
	return false
}

// QuoteFiles is what {files} expands to: each path single-quoted. A path that
// starts with "-" gets a leading ./, or the command would read an option.
func QuoteFiles(files []string) string {
	quoted := make([]string, len(files))
	for i, file := range files {
		if strings.HasPrefix(file, "-") {
			file = "./" + file
		}
		quoted[i] = shlex.QuoteAlways(file)
	}
	return strings.Join(quoted, " ")
}

// Commands spells commands as the shell lines that run and that proof rows
// store. One argument is already a shell line; several are quoted separately,
// and only where the shell needs it, so a user can paste the line back.
// Every {files} expands to the supplied paths, each single-quoted. A whole
// {files} argument stays a list (and disappears for an empty file set).
// Selecting the files belongs to the caller, not to proof.
func Commands(files []string, cmds ...[]string) []string {
	list := QuoteFiles(files)
	out := make([]string, len(cmds))
	for i, args := range cmds {
		out[i] = recordedCommand(args, list)
	}
	return out
}

// ShellLines wraps each line as one command argument, preserving its shell
// syntax when passed to Commands.
func ShellLines(cmds []string) [][]string {
	out := make([][]string, len(cmds))
	for i, cmd := range cmds {
		out[i] = []string{cmd}
	}
	return out
}

// recordedCommand is the shell line that ran: one argument is a shell line
// already; several are quoted one by one where needed. {files} expands to list,
// which is already quoted, and stays unquoted when it is a whole argument.
func recordedCommand(args []string, list string) string {
	if len(args) == 1 {
		return strings.ReplaceAll(args[0], filesToken, list)
	}
	parts := make([]string, 0, len(args))
	for _, a := range args {
		switch {
		case a == filesToken:
			if list != "" {
				parts = append(parts, list)
			}
		default:
			parts = append(parts, shlex.Quote(strings.ReplaceAll(a, filesToken, list)))
		}
	}
	return strings.Join(parts, " ")
}

// plainCommand matches a line whose quotes only delimit words: nothing outside
// them is shell syntax, and no double quotes hold an expansion or escape.
// Every quote it matches is closed, so shlex.Split cannot fail on it.
var plainCommand = regexp.MustCompile(`^(?:[\w@%+=:,./\s-]|\\.|'[^']*'|"[^"$\\\x60]*")*$`)

// sameCheck is the one rule for whether two checks are the same command: equal
// text with whitespace collapsed, or equal words however they were quoted. A
// line with shell syntax equals only itself, since '&&' in quotes is a word and
// && is not.
func sameCheck(a, b string) bool {
	a, b = one(a), one(b)
	if a == b {
		return true
	}
	if !plainCommand.MatchString(a) || !plainCommand.MatchString(b) {
		return false
	}
	aw, _ := shlex.Split(a)
	bw, _ := shlex.Split(b)
	return slices.Equal(aw, bw)
}

// FastTierCheck is the check `rota proof record <ID> -- rota test run fast`
// writes: the tier run as one command, which the worker contract recommends.
const FastTierCheck = "rota test run fast"

// MissingFastProof lists the fast commands without a PASS at head, unless a
// row proves the whole tier. The latest row for each check decides; FAIL rows
// and rows at another sha prove nothing.
func MissingFastProof(rows []Row, head string, want []string) (missing []string) {
	if Proves(rows, head, FastTierCheck) {
		return nil
	}
	for _, check := range want {
		if !Proves(rows, head, check) {
			missing = append(missing, check)
		}
	}
	return missing
}

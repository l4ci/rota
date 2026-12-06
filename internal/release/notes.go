package release

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/strutil"
)

// LogFormat is the `git log --pretty` format CommitNotes parses.
const LogFormat = "format:%H%x09%s%x09%b%x1e"

var bucketOrder = []string{"Breaking", "New", "Fixed", "Performance", "Changed", "Documentation", "Other"}

type prefixRule struct {
	re     *regexp.Regexp
	bucket string // "" skips the commit
}

var prefixRules = []prefixRule{
	{regexp.MustCompile(`^feat(?:ure)?(\(.+?\))?!?:`), "New"},
	{regexp.MustCompile(`^fix(\(.+?\))?!?:`), "Fixed"},
	{regexp.MustCompile(`^perf(\(.+?\))?!?:`), "Performance"},
	{regexp.MustCompile(`^refactor(\(.+?\))?!?:`), "Changed"},
	{regexp.MustCompile(`^chore(\(.+?\))?!?:`), "Changed"},
	{regexp.MustCompile(`^style(\(.+?\))?!?:`), "Changed"},
	{regexp.MustCompile(`^docs(\(.+?\))?!?:`), "Documentation"},
	{regexp.MustCompile(`^test(\(.+?\))?!?:`), ""},
}

var (
	breakingRe = regexp.MustCompile(`(?i)BREAKING CHANGE:`)
	// bangRe: the Conventional Commits `!` marker, on any type.
	bangRe = regexp.MustCompile(`^[A-Za-z][\w-]*(\([^)]*\))?!:`)
)

// CommitNotesResult includes the draft and its bucketing coverage. Total counts
// all valid commits, including test commits omitted from the draft.
type CommitNotesResult struct {
	Markdown   string
	Other      int
	Total      int
	Unbucketed bool
}

// CommitNotes buckets a `git log --pretty=LogFormat` dump by Conventional
// Commits prefix. Markdown is empty when nothing is worth listing, and uses
// `## X` headings as the old helper did.
func CommitNotes(raw string) CommitNotesResult {
	buckets := map[string][]string{}
	var result CommitNotesResult
	for _, rec := range strings.Split(raw, "\x1e") {
		rec = pystr.Strip(rec)
		if rec == "" {
			continue
		}
		parts := strings.SplitN(rec, "\t", 3)
		if len(parts) < 2 {
			continue
		}
		hash, subject := pystr.Strip(parts[0]), pystr.Strip(parts[1])
		body := ""
		if len(parts) > 2 {
			body = pystr.Strip(parts[2])
		}
		if hash == "" || subject == "" {
			continue
		}
		result.Total++
		short := strutil.ShortSHA(hash)
		bucket, desc, scope, skipped := "Other", subject, "", false
		breaking := bangRe.MatchString(subject) || breakingRe.MatchString(subject) || breakingRe.MatchString(body)
		for _, r := range prefixRules {
			m := r.re.FindStringSubmatchIndex(subject)
			if m == nil {
				continue
			}
			if skipped = r.bucket == ""; !skipped {
				bucket = r.bucket
			}
			desc = pystr.Strip(subject[m[1]:])
			if m[2] >= 0 {
				scope = strings.Trim(subject[m[2]:m[3]], "()")
			}
			break
		}
		// A skipped type is still listed when it is breaking, by `!` or a
		// BREAKING CHANGE footer.
		if skipped && !breaking {
			continue
		}
		line := fmt.Sprintf("- %s (`%s`)", desc, short)
		if scope != "" {
			line = fmt.Sprintf("- %s (%s) (`%s`)", desc, scope, short)
		}
		if !skipped {
			buckets[bucket] = append(buckets[bucket], line)
			if bucket == "Other" {
				result.Other++
			}
		}
		if breaking {
			buckets["Breaking"] = append(buckets["Breaking"], line)
		}
	}
	result.Unbucketed = result.Other > result.Total/2
	var parts []string
	for _, b := range bucketOrder {
		if len(buckets[b]) > 0 {
			parts = append(parts, "## "+b+"\n\n"+strings.Join(buckets[b], "\n"))
		}
	}
	if len(parts) == 0 {
		return result
	}
	result.Markdown = strings.Join(parts, "\n\n") + "\n" + fmt.Sprintf("\n## Stats\n\n%d commits.\n", result.Total)
	return result
}

var h2Re = regexp.MustCompile(`(?m)^## `)

// ToH3 turns `## X` headings into `### X`, as the notes go under the
// `## v<version>` changelog heading.
func ToH3(markdown string) string { return h2Re.ReplaceAllString(markdown, "### ") }

// Package marker is the one place that writes and recognises the hidden
// `<!-- rota:... -->` line rota puts on every comment it posts, and parses each kind back. It depends only on the leaf
// pystr so any package can use it.
package marker

import (
	"encoding/base64"
	"regexp"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/pystr"
)

// Prefix opens every marker rota writes. LegacyPrefix opens the ones hv wrote
// before the rename (#236): comments already on issues still carry it, so
// readers accept both.
const (
	Prefix       = "<!-- rota:"
	LegacyPrefix = "<!-- hv:"
)

// Line renders `<!-- rota:<kind>[ <arg>...] -->`.
func Line(kind string, args ...string) string {
	s := Prefix + kind
	for _, a := range args {
		s += " " + a
	}
	return s + " -->"
}

// Has reports whether body carries a rota marker, or a legacy hv one, so rota
// (or hv before it) posted it.
func Has(body string) bool {
	return strings.Contains(body, Prefix) || strings.Contains(body, LegacyPrefix)
}

// The marker kinds with a grammar beyond Line: durable notes, context
// comments, claims and releases, handoffs and the issue-body fields block.
// Each has a writer here and a parser here, so the two cannot drift. Parsers
// for older kinds accept the legacy hv prefix.
const (
	KindComment = "comment"
	KindClaim   = "claim"
	KindRelease = "release"
	// KindHandRelease rides on a release comment a person posted on purpose
	// (`rota item release`), so reconcile does not post the claim again.
	KindHandRelease = "hand-release"
	KindHandoff     = "handoff"
	KindFields      = "fields"
	// KindBounce is one bounce counted on an issue, or the reset that zeroes
	// the count (#1598). KindReviewBounce is a bounce posted on the PR for the
	// machine whose worker holds it.
	KindBounce       = "bounce"
	KindReviewBounce = "review-bounce"
	// KindRelay is an orchestrator relay carried to the issue thread (#1827);
	// KindSupportOffer is the comment `round support offer` leaves.
	KindRelay        = "relay"
	KindSupportOffer = "support-offer"
	// KindPRPointer is the issue comment that points at a PR post (#1827);
	// KindFrom stamps the posting machine's role on a comment.
	KindPRPointer     = "pr-pointer"
	KindFrom          = "from"
	KindSupportReturn = "support-return"
	// KindReviewMinted is the comment main leaves on an architecture-review
	// item it minted, so a support machine can tell it from a lookalike title.
	KindReviewMinted = "review-minted"
	// KindReport identifies a rendered verdict or gate report, keyed by kind and SHA.
	KindReport = "report"
)

// Report is the identity of one rendered report on a PR or item.
func Report(kind, sha string) string { return Line(KindReport, kind, "sha="+sha) }

// ReportHarness is Report for a kind whose records coexist per reviewer
// harness: the harness joins the identity, so a second harness's report at the
// same head gets its own comment instead of replacing the first. An empty
// harness yields the plain Report marker.
func ReportHarness(kind, sha, harness string) string {
	if harness == "" {
		return Report(kind, sha)
	}
	return Line(KindReport, kind, "sha="+sha, "harness="+harness)
}

// ReportHarnessName reports whether name can ride in a report marker.
func ReportHarnessName(name string) bool { return harnessNameRe.MatchString(name) }

var harnessNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// ReportPrefix opens a report marker, including the space before its arguments.
// File-backed report sections use it to find the next report boundary.
const ReportPrefix = Prefix + KindReport + " "

// IsReportKey checks the marker envelope used to key report upserts. It keeps
// posting independent of verdict-specific kind and SHA validation.
func IsReportKey(key string) bool {
	return strings.HasPrefix(key, ReportPrefix) && strings.HasSuffix(key, " -->")
}

var reportRe = regexp.MustCompile(`^<!-- rota:report ([a-z-]+) sha=([0-9a-f]{4,64})(?: harness=([a-z0-9][a-z0-9._-]*))? -->$`)

// ParseReport reads one complete report marker line into its kind, SHA and
// the harness of a per-harness report ("" for the plain marker).
// Reports use the rota prefix only, matching the original verdict reader.
func ParseReport(line string) (kind, sha, harness string, ok bool) {
	m := reportRe.FindStringSubmatch(line)
	if m == nil {
		return "", "", "", false
	}
	return m[1], m[2], m[3], true
}

// opener matches `<!-- ` plus either prefix's name, up to the kind.
const opener = `\A<!-- (?:rota|hv):`

var (
	noteRe    = regexp.MustCompile(opener + `(proof|design|acceptance|plan(?::S\p{Nd}+)?)(?: (\p{Nd}+)/(\p{Nd}+))? -->(?:\n|\z)`)
	commentRe = regexp.MustCompile(opener + `comment ([\p{L}\p{N}_]+) -->(?:\n|\z)`)
	claimRe   = regexp.MustCompile(opener + `(claim|release) ([^` + pystr.SpaceClass + `]+) -->`)
	bounceRe  = regexp.MustCompile(opener + `(bounce|review-bounce)(?: (reset|head=[0-9a-fA-F]*))? -->`)
	fieldsRe  = regexp.MustCompile(`(?s)\n*<!-- (?:rota|hv):fields\n(.*?)\n?-->[ \t]*\n*\z`)
)

// NoteHeader is the first line of a durable-note comment: `<!-- rota:kind -->`
// for a note in one comment, `<!-- rota:kind i/n -->` for part i of n. It ends
// in a newline, ahead of the text.
func NoteHeader(kind string, i, n int) string {
	if n <= 1 {
		return Line(kind) + "\n"
	}
	return Line(kind, strconv.Itoa(i)+"/"+strconv.Itoa(n)) + "\n"
}

// Note is a parsed note comment. Kind is proof, design, acceptance, plan or plan:S<n>.
// Part is the digits before the slash of an `i/n` header, "" for a note in one
// comment (the caller owns the integer conversion and its overflow). Total is
// the digits after the slash, "" likewise. Rest is the text after the header line.
type Note struct{ Kind, Part, Total, Rest string }

// ParseNote reads a note comment, which must start with its marker.
func ParseNote(body string) (Note, bool) {
	body = pystr.UniversalNewlines(body)
	m := noteRe.FindStringSubmatchIndex(body)
	if m == nil {
		return Note{}, false
	}
	n := Note{Kind: body[m[2]:m[3]], Rest: body[m[1]:]}
	if m[4] >= 0 {
		n.Part, n.Total = body[m[4]:m[5]], body[m[6]:m[7]]
	}
	return n, true
}

// CommentHeader is the first line of a context comment, ahead of the text.
func CommentHeader(kind string) string { return Line(KindComment, kind) + "\n" }

// ParseComment reads a context comment into its kind and the text after the
// header line.
func ParseComment(body string) (kind, rest string, ok bool) {
	body = pystr.UniversalNewlines(body)
	m := commentRe.FindStringSubmatchIndex(body)
	if m == nil {
		return "", "", false
	}
	return body[m[2]:m[3]], body[m[1]:], true
}

// Claim and Release render the comments that take and give back a claim.
func Claim(id string) string   { return Line(KindClaim, id) }
func Release(id string) string { return Line(KindRelease, id) }

// HandRelease renders the release of claim id that a person chose to make.
func HandRelease(id string) string { return Release(id) + "\n" + Line(KindHandRelease, id) }

// IsHandRelease reports whether body is a release of claim id that carries the
// hand-release marker.
func IsHandRelease(body, id string) bool {
	return strings.Contains(pystr.UniversalNewlines(body), Line(KindHandRelease, id))
}

// ParseClaim reads a claim or release comment: verb is KindClaim or
// KindRelease.
func ParseClaim(body string) (verb, id string, ok bool) {
	m := claimRe.FindStringSubmatch(pystr.UniversalNewlines(body))
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// Handoff renders the marker that ends a handoff comment: who handed over, in
// which round.
func Handoff(from string, round int) string {
	return Line(KindHandoff, from+"@"+strconv.Itoa(round))
}

// HasHandoff reports whether body carries a handoff marker.
func HasHandoff(body string) bool {
	return strings.Contains(body, Prefix+KindHandoff+" ") || strings.Contains(body, LegacyPrefix+KindHandoff+" ")
}

// FieldsOpen opens the fields block that ends an issue body, which carries one
// `Name: value` per line and closes with `-->`.
const FieldsOpen = Prefix + KindFields

// FieldsBlock renders a fields marker around the already-joined lines.
func FieldsBlock(lines []string) string {
	return FieldsOpen + "\n" + strings.Join(lines, "\n") + "\n-->"
}

// JoinFields appends a rendered fields block to text, with one blank line
// between them. An empty block leaves text as it is.
func JoinFields(text, block string) string {
	if strings.TrimSpace(block) == "" {
		return text
	}
	block = strings.TrimLeft(block, "\n")
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return block
	}
	return text + "\n\n" + block
}

// SplitFields cuts the trailing fields block off a body. It accepts LF and
// CRLF delimiters. Without a block it returns the body unchanged and ok is
// false; with a block, text and lines use LF endings.
func SplitFields(body string) (text, lines string, ok bool) {
	original := body
	body = strings.ReplaceAll(body, "\r\n", "\n")
	loc := fieldsRe.FindStringSubmatchIndex(body)
	if loc == nil {
		return original, "", false
	}
	return body[:loc[0]], body[loc[2]:loc[3]], true
}

// Bounce renders the marker of one bounce at PR head (head "" when the head is
// not known); BounceReset the one that zeroes an issue's count; ReviewBounce
// the marker of a bounce posted on the PR itself.
func Bounce(head string) string       { return Line(KindBounce, "head="+head) }
func BounceReset() string             { return Line(KindBounce, "reset") }
func ReviewBounce(head string) string { return Line(KindReviewBounce, "head="+head) }

// ParseBounce reads a comment that opens with a bounce or review-bounce marker: kind is
// KindBounce or KindReviewBounce, reset reports a reset, head the sha after
// head= ("" for a reset or an unknown head).
func ParseBounce(body string) (kind, head string, reset, ok bool) {
	m := bounceRe.FindStringSubmatch(pystr.UniversalNewlines(body))
	if m == nil {
		return "", "", false, false
	}
	if m[2] == "reset" {
		return m[1], "", true, true
	}
	return m[1], strings.TrimPrefix(m[2], "head="), false, true
}

var (
	// relayRe finds the relay marker on the first or second line: the tracker
	// puts its own `<!-- rota:comment <kind> -->` line ahead of the text.
	relayRe        = regexp.MustCompile(`\A(?:<!-- (?:rota|hv):comment [\p{L}\p{N}_]+ -->\n)?<!-- (?:rota|hv):relay round=(\p{Nd}+) -->(?:\n|\z)`)
	reviewMintedRe = regexp.MustCompile(`\A(?:<!-- (?:rota|hv):comment [\p{L}\p{N}_]+ -->\n)?<!-- (?:rota|hv):review-minted round=\p{Nd}+ -->(?:\n|\z)`)
	offerRe        = regexp.MustCompile(`\A(?:<!-- (?:rota|hv):comment [\p{L}\p{N}_]+ -->\n)?<!-- (?:rota|hv):support-offer -->(?:\n|\z)`)
)

// RelayLine renders `<!-- rota:relay round=<n> -->`.
func RelayLine(round int) string { return Line(KindRelay, "round="+strconv.Itoa(round)) }

// SupportOfferLine renders `<!-- rota:support-offer -->`.
func SupportOfferLine() string { return Line(KindSupportOffer) }

// ParseRelay reads a relay comment: its round and the relayed text after the
// marker line.
func ParseRelay(body string) (round int, text string, ok bool) {
	body = pystr.UniversalNewlines(body)
	m := relayRe.FindStringSubmatchIndex(body)
	if m == nil {
		return 0, "", false
	}
	n, err := strconv.Atoi(body[m[2]:m[3]])
	if err != nil {
		return 0, "", false
	}
	return n, body[m[1]:], true
}

// IsSupportOffer reports whether body is a support-offer comment.
func IsSupportOffer(body string) bool {
	return offerRe.MatchString(pystr.UniversalNewlines(body))
}

// ReviewMintedLine renders `<!-- rota:review-minted round=<n> -->`.
func ReviewMintedLine(round int) string {
	return Line(KindReviewMinted, "round="+strconv.Itoa(round))
}

// IsReviewMinted reports whether body is a review-minted comment.
func IsReviewMinted(body string) bool {
	return reviewMintedRe.MatchString(pystr.UniversalNewlines(body))
}

// PointerLine renders `<!-- rota:pr-pointer <kind> -->`.
func PointerLine(kind string) string { return Line(KindPRPointer, kind) }

// FromLine renders `<!-- rota:from <role> -->`, the machine role (main or
// support) that posted the comment it sits in.
func FromLine(role string) string { return Line(KindFrom, role) }

var fromRe = regexp.MustCompile(`(?m)^<!-- (?:rota|hv):from (main|support) -->[ \t]*$`)

// SideOf says which machine posted a comment, "main", "support" or "" when
// the body does not say. The stamp is the `rota:from` line; the comments only
// one machine posts name it by kind: the support-offer comment is main's,
// the support-return and relay comments the support machine's.
func SideOf(body string) string {
	body = pystr.UniversalNewlines(body)
	if m := fromRe.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	switch {
	case IsSupportOffer(body):
		return "main"
	case supportReturnRe.MatchString(body):
		return "support"
	}
	if _, _, ok := ParseRelay(body); ok {
		return "support"
	}
	return ""
}

var supportReturnRe = regexp.MustCompile(`\A(?:<!-- (?:rota|hv):comment [\p{L}\p{N}_]+ -->\n)?<!-- (?:rota|hv):support-return -->(?:\n|\z)`)

// ReportProse keeps producer prose from introducing a sibling file section or
// a second report marker in a rendered report.
func ReportProse(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "# ") {
			lines[i] = "\\" + line
		} else if strings.HasPrefix(line, "<!-- rota:report ") {
			lines[i] = "&lt;" + line[1:]
		}
	}
	return strings.Join(lines, "\n")
}

// KindFollowup frames one deferred review finding inside a follow-up item body.
const KindFollowup = "followup"

// FollowupHeader opens a finding block: `<!-- rota:followup <key> <size> -->`
// and a newline. key is the finding's identity, size the byte length of the
// block that follows, so marker-looking prose inside it cannot start a second
// block.
func FollowupHeader(key string, size int) string {
	return Line(KindFollowup, base64.RawURLEncoding.EncodeToString([]byte(key)), strconv.Itoa(size)) + "\n"
}

var followupRe = regexp.MustCompile(`(?m)^<!-- rota:followup ([A-Za-z0-9_-]+) ([0-9]+) -->\n`)

// FollowupFrame is one parsed finding header. Start and End bound the header
// line, newline included. Valid is false for an edited or malformed header
// (undecodable key, key without the NUL that joins title and file, unreadable
// size or a size past the end of the body).
type FollowupFrame struct {
	Start, End int
	Key        string
	Size       int
	Valid      bool
}

// FindFollowupFrame returns the first finding header in body.
func FindFollowupFrame(body string) (FollowupFrame, bool) {
	m := followupRe.FindStringSubmatchIndex(body)
	if m == nil {
		return FollowupFrame{}, false
	}
	f := FollowupFrame{Start: m[0], End: m[1]}
	key, err := base64.RawURLEncoding.DecodeString(body[m[2]:m[3]])
	n, sizeErr := strconv.Atoi(body[m[4]:m[5]])
	f.Valid = err == nil && sizeErr == nil && n <= len(body)-m[1] && strings.ContainsRune(string(key), '\x00')
	if f.Valid {
		f.Key, f.Size = string(key), n
	}
	return f, true
}

// SupportReturn is the first line of the comment `round support return` posts
// on an issue it hands back to main.
func SupportReturn() string { return Line(KindSupportReturn) }

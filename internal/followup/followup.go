// Package followup files deferred verdict findings as backlog items.
package followup

import (
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/l4ci/rota/internal/acceptance"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/section"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
)

// Backend is the backlog surface needed to find and file follow-up items.
// Appending also requires backlog.DetailWriter.
type Backend interface {
	List(includeClosed bool) ([]backlog.Item, error)
	Detail(ref string) (text string, ok bool, err error)
	Create(in backlog.CreateInput) (backlog.CreateResult, error)
}

// neutralAC is the one criterion of a deferred finding that carries no fix.
const neutralAC = "the problem above no longer reproduces, and a test or check that failed before the fix passes after it"

// prKey is the PR number of a --pr or Related ref, so `77`, `#77` and a PR URL
// name the same PR; a ref with no number is its own key.
func prKey(ref string) string {
	if n, ok := tracker.PRRefNumber(ref); ok {
		return n
	}
	return strings.TrimSpace(ref)
}

// relatesTo is whether a Related field names the PR.
func relatesTo(related, pr string) bool {
	want := prKey(pr)
	for _, ref := range strings.FieldsFunc(related, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if prKey(ref) == want {
			return true
		}
	}
	return false
}

// followUpTitle names the one item that collects a PR's deferred findings.
func followUpTitle(pr string) string {
	k := prKey(pr)
	if _, ok := tracker.PRRefNumber(k); ok {
		return verdict.FollowUpTitlePrefix + " #" + k
	}
	return verdict.FollowUpTitlePrefix + " " + k
}

// followUp is one deferred finding as it is written into the item: its Problem
// block and its acceptance criterion.
type followUp struct {
	key   string
	block string
	ac    string
}

func findingKey(title, file string) string { return strings.TrimSpace(title) + "\x00" + file }

func newFollowUp(f verdict.Finding, pr, kind, v string) followUp {
	title := strings.TrimSpace(f.Title)
	var b strings.Builder
	fmt.Fprintf(&b, "### %s\n", title)
	if f.Detail != "" {
		b.WriteString("\n" + f.Detail + "\n")
	}
	if f.File != "" {
		loc := f.File
		if f.Line > 0 {
			loc += ":" + strconv.Itoa(f.Line)
		}
		fmt.Fprintf(&b, "\nWhere: `%s`\n", loc)
	}
	b.WriteString("\n" + verdict.DeferredLine(f.Severity, kind, v, pr) + "\n")
	if patch := strings.TrimRight(f.Patch, "\n"); patch != "" {
		fence := "```"
		for strings.Contains(patch, fence) {
			fence += "`"
		}
		fmt.Fprintf(&b, "\nPatch:\n\n%sdiff\n%s\n%s\n", fence, patch, fence)
	}
	ac := neutralAC
	if fix := strings.Join(strings.Fields(f.Fix), " "); fix != "" {
		ac = fix
	}
	key := findingKey(title, f.File)
	// Frame the raw Markdown by byte length: headings, Where lines and even
	// marker-looking prose inside it cannot become independent identities.
	block := fmt.Sprintf("<!-- rota:followup %s %d -->\n%s", base64.RawURLEncoding.EncodeToString([]byte(key)), b.Len(), b.String())
	return followUp{key: key, block: block, ac: ac}
}

var (
	findingFrameRe = regexp.MustCompile(`(?m)^<!-- rota:followup ([A-Za-z0-9_-]+) ([0-9]+) -->\n`)
	whereRe        = regexp.MustCompile("(?m)^Where: `([^`]+)`$")
)

// presentFindings is the findings (title and file) an item body already holds.
func presentFindings(body string) map[string]bool {
	have := map[string]bool{}
	for {
		m := findingFrameRe.FindStringSubmatchIndex(body)
		if m == nil {
			break
		}
		key, err := base64.RawURLEncoding.DecodeString(body[m[2]:m[3]])
		n, sizeErr := strconv.Atoi(body[m[4]:m[5]])
		if err != nil || sizeErr != nil || n > len(body)-m[1] || !strings.ContainsRune(string(key), '\x00') {
			// An edited or malformed frame still gets the legacy best effort.
			legacyFindings(body[:m[1]], have)
			body = body[m[1]:]
			continue
		}
		legacyFindings(body[:m[0]], have)
		have[string(key)] = true
		body = body[m[1]+n:]
	}
	legacyFindings(body, have)
	return have
}

// legacyFindings retains identities from bodies written before framing.
func legacyFindings(body string, have map[string]bool) {
	for _, blk := range strings.Split("\n"+body, "\n### ")[1:] {
		title, rest, _ := strings.Cut(blk, "\n")
		if i := strings.Index(rest, "\n## "); i >= 0 {
			rest = rest[:i]
		}
		file := ""
		if m := whereRe.FindStringSubmatch(rest); m != nil {
			file = m[1]
			if i := strings.LastIndex(file, ":"); i >= 0 {
				if _, err := strconv.Atoi(file[i+1:]); err == nil {
					file = file[:i]
				}
			}
		}
		have[findingKey(title, file)] = true
	}
}

const acceptanceHead = "\n## Acceptance\n"

// followUpHead is the body of a new follow-up item, with no findings yet.
func followUpHead(pr string) string {
	return "## Problem\n\nDeferred review findings from " + strings.TrimPrefix(followUpTitle(pr), "Review follow-ups from ") + ".\n" + acceptanceHead
}

// addFollowUps writes fs into body: the blocks end the Problem section, the
// criteria end the Acceptance section, numbered after the highest AC id.
// ok is false when the body has no Acceptance section to extend.
func addFollowUps(body string, fs []followUp) (out string, ok bool) {
	i, _, _, found := section.Locate(body, "Acceptance")
	if !found {
		return body, false
	}
	var blocks strings.Builder
	acs := make([]string, 0, len(fs))
	for _, f := range fs {
		blocks.WriteString("\n" + f.block)
		acs = append(acs, f.ac)
	}
	head, tail := strings.TrimRight(body[:i], "\n"), body[i:]
	return acceptance.Append(head+"\n"+blocks.String()+"\n"+tail, acs...)
}

// FileFollowUps maps findings (the deferred ones a verdict carries) to follow-up
// criteria and files them under the PR's one item, appending to the open item
// or creating it. A finding the PR's items already hold (same title and file)
// is not added again. kind and v name the verdict they came from. It runs under
// a lock keyed by the PR: two verdicts for one PR can be recorded together, and
// the read-modify-write of the item must not interleave. It returns the item id
// ("" when nothing was added and no item exists; also on an error once the item
// was found) and how many criteria it added.
func FileFollowUps(be Backend, root string, findings []verdict.Finding, pr, kind, v string) (id string, added int, err error) {
	fs := make([]followUp, 0, len(findings))
	for _, f := range findings {
		fs = append(fs, newFollowUp(f, pr, kind, v))
	}
	lock := rotatree.File(root, "followup-"+prKey(pr))
	err = fsio.Locked(lock, fsio.LockTimeout, func() error {
		var e error
		id, added, e = fileFollowUps(be, fs, pr)
		return e
	})
	return id, added, err
}

// fileFollowUps is FileFollowUps without the lock.
func fileFollowUps(be Backend, fs []followUp, pr string) (id string, added int, err error) {
	if len(fs) == 0 {
		return "", 0, nil
	}
	title := followUpTitle(pr)
	items, err := be.List(true)
	if err != nil {
		return "", 0, err
	}
	have := map[string]bool{}
	var open *backlog.Item
	for _, it := range items {
		if it.Title != title || !relatesTo(it.Fields.Related, pr) {
			continue
		}
		body, _, err := be.Detail(it.ID)
		if err != nil { // a partial dedup set would file its findings again
			return "", 0, fmt.Errorf("reading follow-up %s: %w", it.ID, err)
		}
		for k := range presentFindings(body) {
			have[k] = true
		}
		if !it.Closed && open == nil {
			it := it
			open = &it
		}
	}
	var fresh []followUp
	for _, f := range fs {
		if !have[f.key] {
			have[f.key] = true // two findings with one title and file add once
			fresh = append(fresh, f)
		}
	}
	if open != nil {
		id = open.ID
	}
	if len(fresh) == 0 {
		return id, 0, nil
	}
	if open != nil {
		dw, ok := be.(backlog.DetailWriter)
		if !ok {
			return id, 0, fmt.Errorf("this backlog backend cannot append to %s", open.ID)
		}
		noSection := exitcode.Errf(exitcode.ExitUsage, "follow-up %s has no ## Acceptance section to add to; add the findings by hand or close it", open.ID)
		err := dw.UpdateDetail(open.ID, func(body string) (string, error) {
			merged, ok := addFollowUps(body, fresh)
			if !ok {
				return "", noSection
			}
			return merged, nil
		})
		if errors.Is(err, backlog.ErrNoDetail) { // no detail text, so no section either
			err = noSection
		}
		if err != nil {
			return id, 0, err
		}
		return id, len(fresh), nil
	}
	created, _ := addFollowUps(followUpHead(pr), fresh)
	in, err := backlog.BuildCreateInput(backlog.CaptureRequest{Kind: "tasks", Title: title, Desc: title,
		Fields: map[string]string{"related": pr}, Given: map[string]bool{"related": true},
		Body: []byte(created), HasBody: true})
	if err != nil {
		return "", 0, exitcode.Errf(exitcode.ExitUsage, "cannot file the follow-up item: %v", err)
	}
	res, err := be.Create(in)
	if err != nil {
		return "", 0, err
	}
	return res.ID, len(fresh), nil
}

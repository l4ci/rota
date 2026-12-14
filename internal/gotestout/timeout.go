package gotestout

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	timeoutMessage        = regexp.MustCompile(`^(?:Error: Test timed out in [0-9]+ms\.?|(?:Error: )?Test timeout of [0-9]+ms exceeded\.?)$`)
	errorMessage          = regexp.MustCompile(`(?m)^\s*(?:[A-Za-z]*Error:|Test timeout of )[^\n]*`)
	vitestFailedCount     = regexp.MustCompile(`(?m)^\s*Tests\s+([1-9][0-9]*) failed`)
	playwrightFailedCount = regexp.MustCompile(`(?m)^\s*([1-9][0-9]*) failed\s*$`)
	goTimeout             = regexp.MustCompile(`(?m)^panic: test timed out after [^\n]+`)
	goFailedPackage       = regexp.MustCompile(`(?m)^FAIL[ \t]+\S+[ \t]+[0-9.]+s(?:\s|$)`)
)

// TimeoutOnly recognises explicit runner timeout failures, never a bare timeout
// substring. Every named Vitest/Playwright failure needs a timeout detail
// (Vitest can group adjacent headings), and the runner's count must agree.
// Unknown or mixed failures stay diagnostic. Every failed Go package needs a
// timeout panic, without another panic or assertion failure.
func TimeoutOnly(output string) bool {
	if strings.Contains(output, "[build failed]") || strings.Contains(output, "[setup failed]") || strings.Contains(output, "Unhandled Error") {
		return false
	}
	if goTimeout.MatchString(output) {
		return !failLine.MatchString(output) && endsInFail(output) &&
			len(goTimeout.FindAllStringIndex(output, -1)) == len(goFailedPackage.FindAllStringIndex(output, -1)) &&
			!strings.Contains(goTimeout.ReplaceAllString(output, ""), "panic:")
	}
	var headings [][]int
	var count []string
	grouped := false
	if vitestSummary.MatchString(output) {
		headings = vitestFail.FindAllStringIndex(output, -1)
		count = vitestFailedCount.FindStringSubmatch(output)
		grouped = true
	} else if playwrightSummary.MatchString(output) {
		headings = playwrightFail.FindAllStringIndex(output, -1)
		count = playwrightFailedCount.FindStringSubmatch(output)
	}
	if len(count) != 2 || len(headings) == 0 {
		return false
	}
	n, _ := strconv.Atoi(count[1])
	if n != len(headings) {
		return false
	}
	errors := errorMessage.FindAllString(output, -1)
	if len(errors) == 0 {
		return false
	}
	for _, msg := range errors {
		if !timeoutMessage.MatchString(strings.TrimSpace(msg)) {
			return false
		}
	}
	for i, h := range headings {
		end := len(output)
		if i+1 < len(headings) {
			end = headings[i+1][0]
		}
		block := output[h[1]:end]
		if grouped && i+1 < len(headings) && strings.TrimSpace(block) == "" {
			continue // adjacent Vitest headings share the following error detail
		}
		if len(errorMessage.FindAllString(block, -1)) != 1 {
			return false
		}
	}
	return true
}

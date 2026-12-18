package worker

import (
	"regexp"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/flakeledger"
	"github.com/l4ci/rota/internal/gotestout"
	"github.com/l4ci/rota/internal/shlex"
)

type rerunTemplates struct{ Go, Playwright, Vitest string }

var playwrightLocation = regexp.MustCompile(`^(?:\[[^\]]+\] › )?(.+?):([1-9]\d*):[1-9]\d* › `)

var (
	// These failures are outside the named tests. Keep them on the full retry
	// path without changing which failures are eligible for a retry at all.
	nonTestFailure = regexp.MustCompile(`(?im)^[ \t]*Errors[ \t]+[1-9]\d* errors?\b|\bunhandled\b|\bnot a part of any test\b`)
	// Anchor the entire reporter footer to the end of the command output.
	vitestEnd        = regexp.MustCompile(`(?m)^[ \t]*Tests[ \t]+[1-9]\d* failed(?:[ \t]*\|[ \t]*\d+ (?:passed|skipped|todo))*(?:[ \t]+\(\d+\))?[ \t]*(?:\n[ \t]*Start at[ \t]+\d{2}:\d{2}:\d{2})?(?:\n[ \t]*Duration[ \t]+[\d.]+(?:ms|s)(?:[ \t]+\([^\n]*\))?)?\z`)
	playwrightEnd    = regexp.MustCompile(`(?m)^[ \t]*[1-9]\d* failed[ \t]*(?:\n[ \t]*(?:\d+ (?:passed|skipped|did not run|flaky)(?: \([\d.]+(?:ms|s|m|h)\))?|(?:\[[^\]\n]+\] › )?[^\n]+:[1-9]\d*:[1-9]\d* › [^\n]+))*\z`)
	retryLockTrailer = regexp.MustCompile(`\nrota test lock: [^\n]+ exited \d+$`)
)

// narrowCommands selects every failed runner or none: a partial selection
// cannot answer whether the original command's failures recovered.
func narrowCommands(output string, t rerunTemplates) ([]string, bool) {
	if _, ok := flakeledger.AssertionFailures(output); !ok {
		return nil, false
	}
	if nonTestFailure.MatchString(output) {
		return nil, false
	}
	var commands []string
	if len(gotestout.GoFailureNames(output)) > 0 {
		// Raw names also detect Go failures before another runner's summary;
		// they must never bypass the guard against a later non-test failure.
		failing, ok := gotestout.FailingTests(output)
		if !ok {
			return nil, false
		}
		command, ok := goTestsCommand(output, t.Go, failing)
		if !ok {
			return nil, false
		}
		commands = append(commands, command)
	} else {
		// Permit only known reporter footers after the failure summary. An
		// arbitrary later step's output means named tests cannot explain red.
		end := strings.TrimSpace(strings.ReplaceAll(output, "\r\n", "\n"))
		end = strings.TrimSpace(retryLockTrailer.ReplaceAllString(end, ""))
		if !vitestEnd.MatchString(end) && !playwrightEnd.MatchString(end) {
			return nil, false
		}
	}
	selectors := map[string][]string{}
	for _, f := range gotestout.JSFailureDetails(output) {
		var selector string
		switch f.Runner {
		case "playwright":
			m := playwrightLocation.FindStringSubmatch(f.Name)
			if m == nil {
				return nil, false
			}
			selector = m[1] + ":" + m[2]
		case "vitest":
			file, _, ok := strings.Cut(f.Name, " > ")
			if !ok || strings.TrimSpace(file) == "" {
				return nil, false
			}
			selector = file
		default:
			return nil, false // node names do not carry a file selector
		}
		if !slices.Contains(selectors[f.Runner], selector) {
			selectors[f.Runner] = append(selectors[f.Runner], selector)
		}
	}
	for _, runner := range []struct{ name, template string }{{"playwright", t.Playwright}, {"vitest", t.Vitest}} {
		files := selectors[runner.name]
		if len(files) == 0 {
			continue
		}
		if !strings.Contains(runner.template, "{tests}") || strings.Contains(runner.template, "{files}") || strings.Contains(runner.template, "{packages}") {
			return nil, false
		}
		quoted := make([]string, len(files))
		for i, file := range files {
			quoted[i] = shlex.QuoteAlways(file)
		}
		commands = append(commands, strings.ReplaceAll(runner.template, "{tests}", strings.Join(quoted, " ")))
	}
	return commands, len(commands) > 0
}

// testsCommand retains the Go-only train seam through the shared selector.
func testsCommand(output, template string) (string, bool) {
	commands, ok := narrowCommands(output, rerunTemplates{Go: template})
	if !ok {
		return "", false
	}
	return commands[0], true
}

// failPackage matches go test's per-package FAIL line: "FAIL\t<pkg>\t0.01s".
var failPackage = regexp.MustCompile(`(?m)^FAIL\t(\S+)\t`)

func goTestsCommand(out, template string, failing []string) (string, bool) {
	if !strings.Contains(template, "{tests}") || strings.Contains(template, "{files}") {
		return "", false
	}
	var names, packages []string
	for _, n := range failing {
		top, _, _ := strings.Cut(n, "/") // -run splits on '/': select the top-level test
		if !slices.Contains(names, top) {
			names = append(names, top)
		}
	}
	for _, m := range failPackage.FindAllStringSubmatch(out, -1) {
		if !slices.Contains(packages, m[1]) {
			packages = append(packages, m[1])
		}
	}
	if strings.Contains(template, "{packages}") && len(packages) == 0 {
		return "", false
	}
	return expandTestTemplate(template, nil, packages, names), true
}

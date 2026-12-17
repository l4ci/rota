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

// narrowCommands selects every failed runner or none: a partial selection
// cannot answer whether the original command's failures recovered.
func narrowCommands(output string, t rerunTemplates) ([]string, bool) {
	if _, ok := flakeledger.AssertionFailures(output); !ok {
		return nil, false
	}
	var commands []string
	if failing := gotestout.GoFailureNames(output); len(failing) > 0 {
		command, ok := goTestsCommand(output, t.Go, failing)
		if !ok {
			return nil, false
		}
		commands = append(commands, command)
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

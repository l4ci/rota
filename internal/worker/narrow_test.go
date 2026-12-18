package worker

import (
	"reflect"
	"testing"
)

func TestNarrowCommands(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		templates    rerunTemplates
		want         []string
	}{
		{"vitest", " FAIL  tests/unit file.test.ts > adds\n FAIL  tests/unit file.test.ts > removes\n      Tests  2 failed | 3 passed\n", rerunTemplates{Vitest: "vitest run {tests}"}, []string{"vitest run 'tests/unit file.test.ts'"}},
		{"vitest_footer", " FAIL  a.test.ts > fails\n Tests  1 failed | 2 passed (3)\n Start at  12:34:56\n Duration  1.23s (transform 50ms, setup 0ms)\n", rerunTemplates{Vitest: "vt {tests}"}, []string{"vt 'a.test.ts'"}},
		{"playwright_footer", "  1) [chromium] › a.ts:2:1 › fails\n  1 failed\n    [chromium] › a.ts:2:1 › fails ───\n  7 skipped\n  15 passed (15.1m)\n", rerunTemplates{Playwright: "pw {tests}"}, []string{"pw 'a.ts:2'"}},
		{"lock_footer", "  1) a.ts:2:1 › fails\n  1 failed\nrota test lock: check exited 1\n", rerunTemplates{Playwright: "pw {tests}"}, []string{"pw 'a.ts:2'"}},
		{"mixed", "  1) a.ts:2:1 › fails\n  1 failed\n FAIL  b.test.ts > fails\n Tests  1 failed\n", rerunTemplates{Playwright: "pw {tests}", Vitest: "vt {tests}"}, []string{"pw 'a.ts:2'", "vt 'b.test.ts'"}},
		{"mixed_missing_template", "  1) a.ts:2:1 › fails\n  1 failed\n FAIL  b.test.ts > fails\n Tests  1 failed\n", rerunTemplates{Playwright: "pw {tests}"}, nil},
		{"go_rerunTests", "--- FAIL: TestA/sub (0s)\n--- FAIL: TestA (0s)\n--- FAIL: TestB (0s)\nFAIL\texample/pkg\t0.1s\nFAIL\n", rerunTemplates{Go: "gotest {packages} -run {tests}"}, []string{"gotest 'example/pkg' -run '^(TestA|TestB)$'"}},
		{"mixed_go_without_template", "--- FAIL: TestA (0s)\nFAIL\texample/pkg\t0.1s\nFAIL\n  1) a.ts:2:1 › fails\n  1 failed\n", rerunTemplates{Playwright: "pw {tests}"}, nil},
		{"mixed_go_first_no_final_go_summary", "--- FAIL: TestA (0s)\nFAIL\texample/pkg\t0.1s\nFAIL\n  1) a.ts:2:1 › fails\n  1 failed\n", rerunTemplates{Go: "gotest {packages} -run {tests}", Playwright: "pw {tests}"}, nil},
		{"go_files_template", "--- FAIL: TestA (0s)\nFAIL\n", rerunTemplates{Go: "gotest {files} {tests}"}, nil},
		{"go_missing_package", "--- FAIL: TestA (0s)\nFAIL\n", rerunTemplates{Go: "gotest {packages} {tests}"}, nil},
		{"go_missing_tests_placeholder", "--- FAIL: TestA (0s)\nFAIL\n", rerunTemplates{Go: "gotest"}, nil},
		{"vitest_missing_selector", " FAIL  unknown-name\n Tests  1 failed\n", rerunTemplates{Vitest: "vt {tests}"}, nil},
		{"mixed_node", "not ok 1 - fails\n# fail 1\n  1) a.ts:2:1 › fails\n  1 failed\n", rerunTemplates{Playwright: "pw {tests}"}, nil},

		{"playwright_project_column", "  1) [chromium] › tests/a.spec.ts:12:3 › pays ───\n  1 failed\n", rerunTemplates{Playwright: "pw {tests}"}, []string{"pw 'tests/a.spec.ts:12'"}},
		{"playwright_spaces_shell", "  1) tests/it's $(danger).spec.ts:12:3 › pays\n  1 failed\n", rerunTemplates{Playwright: "pw {tests}"}, []string{`pw 'tests/it'\''s $(danger).spec.ts:12'`}},
		{"playwright_duplicates", "  1) [chromium] › a.ts:2:1 › first\n  2) [webkit] › a.ts:2:1 › second\n  3) b.ts:5:4 › third\n  3 failed\n", rerunTemplates{Playwright: "pw {tests}"}, []string{"pw 'a.ts:2' 'b.ts:5'"}},
		{"missing_location", "  1) a failure without location\n  1 failed\n", rerunTemplates{Playwright: "pw {tests}"}, nil},
		{"no_template", "  1) a.ts:1:1 › fails\n  1 failed\n", rerunTemplates{}, nil},
		{"no_placeholder", "  1) a.ts:1:1 › fails\n  1 failed\n", rerunTemplates{Playwright: "pw"}, nil},
		{"no_tests", "  1 failed\n", rerunTemplates{Playwright: "pw {tests}"}, nil},
		{"infrastructure", "panic: test timed out after 1m\n  1) a.ts:1:1 › fails\n  1 failed\n", rerunTemplates{Playwright: "pw {tests}"}, nil},
		{"node", "not ok 1 - a.ts:1:1 › fails\n# fail 1\n", rerunTemplates{Playwright: "pw {tests}"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := narrowCommands(tc.output, tc.templates)
			if !reflect.DeepEqual(got, tc.want) || ok != (len(tc.want) > 0) {
				t.Fatalf("got %q, %v; want %q", got, ok, tc.want)
			}
		})
	}
}

func TestNarrowCommandsConfiguredGo(t *testing.T) {
	cfg := ParseGateConfig(parseCfg(`{"test":{"rerunTests":{"go":"custom-go {packages} -run {tests}"},"vacuousCommand":"legacy {tests}"}}`))
	got, ok := narrowCommands("--- FAIL: TestA (0s)\nFAIL\texample/pkg\t0.1s\nFAIL\n", cfg.rerunTests)
	if !ok || !reflect.DeepEqual(got, []string{"custom-go 'example/pkg' -run '^(TestA)$'"}) {
		t.Fatalf("explicit Go retry template must take precedence: %q, %v", got, ok)
	}
}

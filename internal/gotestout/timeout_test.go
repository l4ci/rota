package gotestout

import "testing"

func TestTimeoutOnly(t *testing.T) {
	const timeout = " FAIL  a.test.ts > saves\nError: Test timed out in 5000ms.\n"
	for _, tc := range []struct {
		name, output string
		want         bool
	}{
		{"vitest", timeout + " Tests  1 failed | 2 passed (3)\n", true},
		{"multiple timeouts", timeout + " FAIL  b.test.ts > loads\nError: Test timed out in 5000ms.\n Tests  2 failed (2)\n", true},
		{"mixed", timeout + " FAIL  b.test.ts > loads\nAssertionError: expected 1 to be 2\n Tests  2 failed (2)\n", false},
		{"missing failure detail", timeout + " Tests  2 failed (2)\n", false},
		{"no summary", timeout, false},
		{"text mentions timeout", "Error: Test timed out in 5000ms.\n", false},
		{"timeout in assertion", " FAIL  a.test.ts > saves\nAssertionError: expected 'Test timed out in 5000ms'\n Tests  1 failed (1)\n", false},
		{"unknown error", timeout + "TypeError: cannot load module\n Tests  1 failed (1)\n", false},
		{"playwright", "  1) [chromium] › a.spec.ts:1:1 › saves\n    Test timeout of 30000ms exceeded.\n  1 failed\n", true},
		{"go timeout", "panic: test timed out after 10m0s\n\trunning tests:\n\t\tTestSlow (10m0s)\nFAIL\tpkg\t600s\nFAIL\n", true},
		{"go mixed", "--- FAIL: TestReal (0.01s)\npanic: test timed out after 10m0s\nFAIL\tpkg\t600s\nFAIL\n", false},
		{"go build and timeout", "FAIL\tother [build failed]\npanic: test timed out after 10m0s\nFAIL\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := TimeoutOnly(tc.output); got != tc.want {
				t.Fatalf("TimeoutOnly = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTimeoutOnlyGoUnknownFailure(t *testing.T) {
	out := "exit status 1\nFAIL\tother/package\t0.01s\npanic: test timed out after 10m0s\nFAIL\tslow/package\t600s\nFAIL\n"
	if TimeoutOnly(out) {
		t.Fatal("an unnamed failure in another package is not timeout-only")
	}
}

func TestTimeoutOnlyVitestGrouped(t *testing.T) {
	out := " FAIL  a.test.ts > saves\n FAIL  a.test.ts > loads\nError: Test timed out in 5000ms.\n Tests  2 failed (2)\n"
	if !TimeoutOnly(out) {
		t.Fatal("consecutive Vitest failure headings can share one timeout detail")
	}
}

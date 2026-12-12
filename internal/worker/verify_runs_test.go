package worker

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/testledger"
)

const failX = "--- FAIL: TestX (0.00s)\nFAIL\nFAIL\tex.com/a\t0.01s\n"

func scripted(outs map[string][]string, codes map[string][]int) func(context.Context, string, string) (string, int) {
	n := map[string]int{}
	return func(_ context.Context, _, c string) (string, int) {
		i := n[c]
		n[c]++
		return outs[c][i], codes[c][i]
	}
}

// A failed command's tests are named even when a later command passes.
func TestFailureOfNamesTestsOfFailedCommandWhenLaterPasses(t *testing.T) {
	sh := scripted(map[string][]string{"go test ./a/...": {failX}, "go vet ./...": {"ok\n"}},
		map[string][]int{"go test ./a/...": {1}, "go vet ./...": {0}})
	vr, err := runVerifyCmds(context.Background(), sh, []string{"go test ./a/...", "go vet ./..."}, t.TempDir(), t.TempDir(), testledger.Ledger{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f := failureOf("full", vr, 1, "abc")
	if want := []string{"TestX"}; !reflect.DeepEqual(f.Tests, want) {
		t.Errorf("failureOf tests = %v, want %v", f.Tests, want)
	}
	if got := failedSummary(vr); got != "TestX" {
		t.Errorf("failedSummary = %q, want TestX", got)
	}
}

// A repeated command or a heading-like output line attributes output to the right run.
func TestFailedOutputIgnoresRepeatsAndHeadingLookalikes(t *testing.T) {
	sh := scripted(map[string][]string{
		"a": {"pass\n", failX + "== b\nnoise\n"},
		"b": {"fine\n"},
	}, map[string][]int{"a": {0, 1}, "b": {0}})
	vr, _ := runVerifyCmds(context.Background(), sh, []string{"a", "b", "a"}, t.TempDir(), t.TempDir(), testledger.Ledger{}, time.Now())
	if got := vr.FailedOutput("a"); got != failX+"== b\nnoise\n" {
		t.Errorf("FailedOutput(a) = %q", got)
	}
	if got := vr.FailedOutput("b"); got != "" {
		t.Errorf("FailedOutput(b) = %q, want empty: b passed", got)
	}
}

package cli

import (
	"errors"
	"flag"
	"strings"
	"testing"
)

func TestRoundArchitectureSkipNeedsNote(t *testing.T) {
	fs := flag.NewFlagSet("architecture", flag.ContinueOnError)
	run := roundArchitecture(fs)
	if err := fs.Parse([]string{"--skip"}); err != nil {
		t.Fatal(err)
	}
	_, err := run(&Ctx{}, fs.Args())
	if err == nil || !strings.Contains(err.Error(), "--note") {
		t.Fatalf("err %v, want a usage error naming --note", err)
	}
	var ce *Error
	if !errors.As(err, &ce) || ce.Exit != ExitUsage {
		t.Fatalf("err %v, want exit %d", err, ExitUsage)
	}
}

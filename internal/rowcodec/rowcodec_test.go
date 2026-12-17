package rowcodec

import (
	"reflect"
	"testing"
)

func TestFormatSplitRoundTrip(t *testing.T) {
	in := [Fields]string{"a", "b", "c", "d", "e · tail"}
	line := Format(in)
	if want := "- a · b · c · d · e · tail"; line != want {
		t.Fatalf("Format = %q, want %q", line, want)
	}
	if got := Split(line); !reflect.DeepEqual(got, in[:]) {
		t.Fatalf("Split = %q, want %q", got, in)
	}
}

func TestSplitShortAndBare(t *testing.T) {
	if got := Split("- a · b · c · d"); len(got) != 4 {
		t.Fatalf("4-field row split into %d fields", len(got))
	}
	if got := Split("a · b"); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("bare line = %q", got)
	}
}

package keepstate

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWriteStatePreservesJSONAndEmptyCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "keepalive.json")
	// Stopped state can have no owner; writing must not apply live-read rules.
	st := State{Status: StatusStopped, StopReason: "done"}
	if err := WriteState(path, st); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(b, []byte("\n")) || !bytes.Contains(b, []byte("\n  \"command\": []")) {
		t.Fatalf("state must remain indented JSON with an empty command array and trailing newline: %s", b)
	}
	got, found, err := ReadState(path)
	want := State{Status: StatusStopped, StopReason: "done", Command: []string{}}
	if err != nil || !found || !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadState = %+v, %v, %v; want %+v", got, found, err, want)
	}
}

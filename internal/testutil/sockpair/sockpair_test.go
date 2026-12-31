package sockpair

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Every message length must leave the writer free to go on, wherever the
// decoder's buffer ends.
func TestWriteNeedsNoReaderForTheFinalNewline(t *testing.T) {
	for n := 1; n < 4200; n++ {
		a, b, err := New()
		if err != nil {
			t.Fatal(err)
		}
		msg := `{"x":"` + strings.Repeat("a", n) + "\"}\n"
		a.SetDeadline(time.Now().Add(10 * time.Second))
		b.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := a.Write([]byte(msg)); err != nil {
			t.Fatalf("%d bytes: %v", len(msg), err)
		}
		var v struct{ X string }
		if err := json.NewDecoder(b).Decode(&v); err != nil || len(v.X) != n {
			t.Fatalf("%d bytes: read %d, %v", len(msg), len(v.X), err)
		}
		a.Close()
		b.Close()
	}
}

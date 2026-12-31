package bufpipe

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Wherever the decoder's buffer ends, one Decode must let the writer go on.
func TestDecodeFreesTheWriter(t *testing.T) {
	for n := 1; n < 4200; n++ {
		a, b := New()
		a.SetDeadline(time.Now().Add(10 * time.Second))
		msg := `{"x":"` + strings.Repeat("a", n) + "\"}\n"
		wrote := make(chan error, 1)
		go func() { _, err := a.Write([]byte(msg)); wrote <- err }()
		var v struct{ X string }
		if err := json.NewDecoder(b).Decode(&v); err != nil || len(v.X) != n {
			t.Fatalf("%d bytes: read %d, %v", len(msg), len(v.X), err)
		}
		if err := <-wrote; err != nil {
			t.Fatalf("%d bytes: %v", len(msg), err)
		}
		a.Close()
		b.Close()
	}
}

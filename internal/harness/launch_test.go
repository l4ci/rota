package harness

import "testing"

func TestScanLaunch(t *testing.T) {
	for _, c := range []struct {
		name, cmd, want string
		parseError      bool
	}{
		{"empty", "", "", false},
		{"no match", "agent --model x", "", false},
		{"after binary", "agent --resume", "--resume", false},
		{"first match", "agent --resume --resume=second", "--resume", false},
		{"wrapper flags", "wrap --resume agent --model x", "", false},
		{"absolute binary", "A=1 /opt/bin/agent --resume", "--resume", false},
		{"different binary", "other-agent --resume", "", false},
		{"quoted command", `sh -c "agent --resume"`, "--resume", false},
		{"quoted no match", `sh -c "agent --model x"`, "", false},
		{"nested wrapper", `sh -c 'sh -c "agent --resume"'`, "--resume", false},
		{"later quoted command", `sh -c "other --model x" "agent --resume"`, "--resume", false},
		{"arguments after binary stay whole", `agent "other --resume"`, "", false},
		{"top-level parse error", `agent "oops`, "", true},
		{"nested parse error", `sh -c 'agent "oops'`, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := scanLaunch(c.cmd, "agent", func(token string) bool {
				return token == "--resume" || token == "--resume=second"
			})
			if got != c.want || (err != nil) != c.parseError {
				t.Fatalf("scanLaunch(%q) = %q, %v; want %q, parse error %v", c.cmd, got, err, c.want, c.parseError)
			}
		})
	}
	for _, whitespace := range []string{" ", "\t", "\n", "\r"} {
		t.Run("quoted whitespace "+whitespace, func(t *testing.T) {
			got, err := scanLaunch("sh -c 'agent"+whitespace+"--resume'", "agent", func(token string) bool {
				return token == "--resume"
			})
			if err != nil || got != "--resume" {
				t.Fatalf("quoted whitespace %q: got %q, %v", whitespace, got, err)
			}
		})
	}
}

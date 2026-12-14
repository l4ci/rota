package pidlive

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// scanner fakes the machine: tools maps a scanner name to its stdout, a tool
// absent from it is not installed; failing names exit non-zero.
func scanner(tools map[string]string, failing ...string) ScanFunc {
	return func(_ context.Context, name string, args ...string) (string, bool) {
		out, ok := tools[name]
		return out, ok && !slices.Contains(failing, name)
	}
}

func TestListenersRetainsEveryOwner(t *testing.T) {
	ss := `LISTEN 0 511 127.0.0.1:20042 0.0.0.0:* users:(("node",pid=77,fd=19),("node",pid=77,fd=20),("node",pid=78,fd=21))
LISTEN 0 511 [::]:20042 [::]:* users:(("node",pid=77,fd=19),("node",pid=78,fd=21))
LISTEN 0 511 *:20150 *:* users:(("node",pid=78,fd=22))
LISTEN 0 128 0.0.0.0:22 0.0.0.0:*
garbage
LISTEN 0 128 invalid 0.0.0.0:* users:(("node",pid=99,fd=3))
`
	lsof := "n*:22\np77\nn127.0.0.1:20042\nn127.0.0.1:20042\nn[::]:20042\np78\nn127.0.0.1:20042\nn[::]:20042\nn*:20150\nninvalid\nn*:invalid\n"
	want := []Listener{{20042, 77}, {20042, 78}, {20150, 78}, {22, 0}}
	for name, scan := range map[string]ScanFunc{
		"ss preferred": scanner(map[string]string{"ss": ss, "lsof": "p99\nn*:9999\n"}),
		"ss missing":   scanner(map[string]string{"lsof": lsof}),
		"ss failed":    scanner(map[string]string{"ss": ss, "lsof": lsof}, "ss"),
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := (Real{Scan: scan}).Listeners(context.Background())
			owners := 0
			for _, l := range got {
				if l.Port == 20042 {
					owners++
				}
			}
			t.Logf("shared port 20042: %d owners", owners)
			if !ok || len(got) != len(want) {
				t.Errorf("Listeners = %v, %v; want %v", got, ok, want)
			}
			for _, l := range want {
				if !slices.Contains(got, l) {
					t.Errorf("Listeners = %v; missing %v", got, l)
				}
			}
		})
	}
}

func TestListenersNotOKWhenNoScannerWorks(t *testing.T) {
	for name, s := range map[string]ScanFunc{
		"none installed": scanner(nil),
		"both fail":      scanner(map[string]string{"ss": "x", "lsof": "x"}, "ss", "lsof"),
	} {
		if got, ok := (Real{Scan: s}).Listeners(context.Background()); ok || got != nil {
			t.Errorf("%s: Listeners = %v, %v; want nil, false", name, got, ok)
		}
	}
}

func TestListenersSuccessfulSSDoesNotFallBack(t *testing.T) {
	for _, out := range []string{"", "garbage\n" + strings.Repeat("x ", 4) + "\n"} {
		got, ok := Real{Scan: scanner(map[string]string{"ss": out, "lsof": "p99\nn*:9999\n"})}.Listeners(context.Background())
		if !ok || len(got) != 0 {
			t.Errorf("Listeners for ss %q = %v, %v; want none, true", out, got, ok)
		}
	}
}

func TestListenersResolvesToolsThroughLookAndPassesCtx(t *testing.T) {
	// Look reports no ss and no lsof: nothing is run, the scan is not ok.
	var looked []string
	r := Real{Look: func(n string) (string, bool) { looked = append(looked, n); return "", false }}
	if _, ok := r.Listeners(context.Background()); ok || !slices.Equal(looked, []string{"ss", "lsof"}) {
		t.Errorf("Listeners ok=%v, looked up %v; want not ok after looking up ss then lsof", ok, looked)
	}
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "x")
	var seen context.Context
	Real{Scan: func(c context.Context, _ string, _ ...string) (string, bool) { seen = c; return "", false }}.Listeners(ctx)
	if seen != ctx {
		t.Errorf("scanner got ctx %v, want the caller's", seen)
	}
}

func TestListenersStopsWhenCtxIsCancelled(t *testing.T) {
	script := filepath.Join(t.TempDir(), "ss")
	body := "#!/bin/sh\nsleep 1\necho 'LISTEN 0 1 *:20150 *:* users:((\"x\",pid=7,fd=1))'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	r := Real{Look: func(n string) (string, bool) { return script, n == "ss" }}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, ok := r.Listeners(ctx); ok {
		t.Errorf("Listeners = %v on a cancelled ctx, want not ok", got)
	}
	if got, ok := r.Listeners(context.Background()); !ok || len(got) != 1 {
		t.Errorf("Listeners = %v, %v with a live ctx, want the one listener", got, ok)
	}
}

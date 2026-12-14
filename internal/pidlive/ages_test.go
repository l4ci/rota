package pidlive

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/proc"
)

func TestStartClockLinux(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "uptime"), []byte("100000.75 200000.00\n"), 0600); err != nil {
		t.Fatal(err)
	}
	clock, err := readStartClock(context.Background(), root, func(_ context.Context, c proc.Cmd) (proc.Result, error) {
		if c.Name != "getconf" || len(c.Args) != 1 || c.Args[0] != "CLK_TCK" || c.Timeout == 0 {
			t.Fatalf("unexpected clock probe: %+v", c)
		}
		// Deliberately use a rate other than 100 to catch hard-coded ticks.
		return proc.Result{Stdout: "250\n"}, nil
	}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	// Start 2800.5 seconds after boot; age is 97200.25 seconds (27h).
	if age, ok := clock.Age(700125); !ok || age != 27*time.Hour {
		t.Fatalf("age = %s, %v; want 27h", age, ok)
	}
	for _, start := range []uint64{0, 25000188, math.MaxUint64} {
		if age, ok := clock.Age(start); ok {
			t.Errorf("start %d: invented age %s", start, age)
		}
	}
}

func TestStartClockWithoutProc(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	clock, err := readStartClock(context.Background(), filepath.Join(t.TempDir(), "no-proc"), func(context.Context, proc.Cmd) (proc.Result, error) {
		t.Fatal("clock without /proc must not run a process-table reader")
		return proc.Result{}, nil
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if age, ok := clock.Age(uint64(now.Add(-27 * time.Hour).Unix())); !ok || age != 27*time.Hour {
		t.Fatalf("ps start age = %s, %v; want 27h", age, ok)
	}
	for _, start := range []uint64{0, uint64(now.Unix() + 1), math.MaxUint64} {
		if age, ok := clock.Age(start); ok {
			t.Errorf("start %d: invented age %s", start, age)
		}
	}
	if _, ok := (StartClock{}).Age(1); ok {
		t.Fatal("zero clock invented an age")
	}
}

func TestStartClockUnreadable(t *testing.T) {
	for _, tc := range []struct {
		name, uptime, ticks string
		code                int
		err                 error
	}{
		{name: "missing uptime"},
		{name: "empty uptime", uptime: " "},
		{name: "malformed uptime", uptime: "bad"},
		{name: "negative uptime", uptime: "-1"},
		{name: "infinite uptime", uptime: "Inf"},
		{name: "nan uptime", uptime: "NaN"},
		{name: "overflow uptime", uptime: "10000000000"},
		{name: "missing getconf", uptime: "100 0", err: errors.New("not installed")},
		{name: "failed getconf", uptime: "100 0", code: 1, ticks: "100"},
		{name: "empty ticks", uptime: "100 0"},
		{name: "malformed ticks", uptime: "100 0", ticks: "bad"},
		{name: "zero ticks", uptime: "100 0", ticks: "0"},
		{name: "negative ticks", uptime: "100 0", ticks: "-1"},
		{name: "overflow ticks", uptime: "100 0", ticks: "18446744073709551615"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.uptime != "" {
				if err := os.WriteFile(filepath.Join(root, "uptime"), []byte(tc.uptime), 0600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := readStartClock(context.Background(), root, func(context.Context, proc.Cmd) (proc.Result, error) {
				return proc.Result{Stdout: tc.ticks, ExitCode: tc.code}, tc.err
			}, time.Time{})
			if err == nil {
				t.Fatal("unreadable time base accepted")
			}
		})
	}
}

package pidlive

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/proc"
)

func TestReadAges(t *testing.T) {
	rows, err := ReadAges(context.Background(), func(_ context.Context, c proc.Cmd) (proc.Result, error) {
		if c.Timeout != time.Second {
			t.Fatalf("timeout missing: %+v", c)
		}
		return proc.Result{Stdout: "42 1-03:00:00 S /opt/Agent App/claude\n43 04:05 S+ codex\n44 02:03:04 Z bash"}, nil
	}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].PID != 42 || rows[0].Age != 27*time.Hour || rows[0].Comm != "/opt/Agent App/claude" || rows[1].Age != 245*time.Second || rows[2].Age != 7384*time.Second {
		t.Fatalf("ages = %+v", rows)
	}
}

func TestReadAgesUnavailable(t *testing.T) {
	for _, output := range []string{"", "42 00:01", "42 bad S claude", "bad 00:01 S claude", "42 00:61 S claude", "42 -1-00:00:01 S claude"} {
		_, err := ReadAges(context.Background(), func(context.Context, proc.Cmd) (proc.Result, error) { return proc.Result{Stdout: output}, nil }, time.Second)
		if err == nil {
			t.Errorf("%q accepted", output)
		}
	}
	for _, result := range []struct {
		code int
		err  error
	}{{1, nil}, {0, errors.New("no ps")}} {
		_, err := ReadAges(context.Background(), func(context.Context, proc.Cmd) (proc.Result, error) {
			return proc.Result{ExitCode: result.code}, result.err
		}, time.Second)
		if err == nil {
			t.Fatal("failed ps accepted")
		}
	}
}

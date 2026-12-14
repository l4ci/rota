package debugctr

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
)

func TestClearOrdersAfterSessionWriter(t *testing.T) {
	for _, operation := range []string{"init", "record", "fail", "pass"} {
		t.Run(operation, func(t *testing.T) {
			c, err := Open(repo(t), nil)
			if err != nil {
				t.Fatal(err)
			}
			if operation != "init" {
				if _, err := c.Init("B07"); err != nil {
					t.Fatal(err)
				}
			}
			if operation == "fail" || operation == "pass" {
				if _, err := c.RecordAttempt("old hypothesis", "abc"); err != nil {
					t.Fatal(err)
				}
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			resume := func() { once.Do(func() { close(release) }) }
			c.Now = func() time.Time {
				close(entered)
				<-release
				return time.Date(2031, 7, 9, 23, 59, 1, 0, time.UTC)
			}
			written := make(chan error, 1)
			go func() {
				var err error
				switch operation {
				case "init":
					_, err = c.Init("B07")
				case "record":
					_, err = c.RecordAttempt("old hypothesis", "abc")
				case "fail":
					_, err = c.Fail()
				case "pass":
					_, err = c.Pass()
				}
				written <- err
			}()
			t.Cleanup(resume)
			<-entered // The writer holds the real path lock at its clock boundary.
			type result struct {
				changed bool
				err     error
			}
			cleared := make(chan result, 1)
			clearing := make(chan struct{})
			go func() {
				close(clearing)
				changed, err := c.Clear()
				cleared <- result{changed, err}
			}()
			<-clearing
			// The clock and channels fix the order; this deadline only detects
			// a clear returning while the writer is still paused.
			select {
			case got := <-cleared:
				resume()
				<-written
				t.Fatalf("clear returned before the active %s finished: %+v", operation, got)
			case <-time.After(200 * time.Millisecond):
			}
			resume()
			writeErr := <-written
			if got := <-cleared; got.err != nil || !got.changed {
				t.Fatalf("clear after %s: %+v", operation, got)
			}
			if writeErr != nil {
				t.Fatal(writeErr)
			}
			if _, err := os.Stat(c.Path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("session survived clear: %v", err)
			}
			if changed, err := c.Clear(); err != nil || changed {
				t.Fatalf("repeated clear: %v, %v", changed, err)
			}
			c.Now = nil
			if created, err := c.Init("B08"); err != nil || !created {
				t.Fatalf("fresh init: %v, %v", created, err)
			}
			if created, err := c.Init("B09"); err != nil || created {
				t.Fatalf("repeated init: %v, %v", created, err)
			}
			if s, err := c.Load(); err != nil || s.BugID != "B08" || len(s.Attempts) != 0 || s.FailedFixes != 0 {
				t.Fatalf("fresh session: %+v, %v", s, err)
			}
		})
	}
}

func TestAttemptAfterClearChecksSessionUnderLock(t *testing.T) {
	for _, operation := range []string{"record", "fail", "pass"} {
		t.Run(operation, func(t *testing.T) {
			c, err := Open(repo(t), nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Init("B07"); err != nil {
				t.Fatal(err)
			}
			if changed, err := c.Clear(); err != nil || !changed {
				t.Fatalf("clear: %v, %v", changed, err)
			}
			// Hold the real lock after clear. Even the missing-session decision
			// must wait for this critical section, rather than precede the lock.
			release, ok, err := fsio.TryLock(fsio.LockPath(c.Path))
			if err != nil || !ok {
				t.Fatalf("hold state lock: %v, %v", ok, err)
			}
			t.Cleanup(release)
			finished := make(chan error, 1)
			started := make(chan struct{})
			go func() {
				close(started)
				var err error
				switch operation {
				case "record":
					_, err = c.RecordAttempt("stale hypothesis", "abc")
				case "fail":
					_, err = c.Fail()
				case "pass":
					_, err = c.Pass()
				}
				finished <- err
			}()
			<-started
			select {
			case err := <-finished:
				t.Fatalf("%s decided session existence before acquiring the lock: %v", operation, err)
			case <-time.After(200 * time.Millisecond):
			}
			release()
			err = <-finished
			var ae *exitcode.Error
			if !errors.As(err, &ae) || ae.Exit != 3 || ae.Hint != "run: rota debug counter init <bugId>" {
				t.Fatalf("missing-session refusal: %v", err)
			}
			if _, err := os.Stat(c.Path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("attempt recreated cleared session: %v", err)
			}
		})
	}
}

func TestAttemptUpdatesKeepStrictFileHandling(t *testing.T) {
	for _, operation := range []string{"record", "fail", "pass"} {
		for _, state := range []string{"blank", "corrupt", "unreadable"} {
			t.Run(operation+"/"+state, func(t *testing.T) {
				c := &Counter{Session: "session", Path: filepath.Join(t.TempDir(), "state.json")}
				body := " \n\t"
				if state == "corrupt" {
					body = `{"attempts": [`
				}
				if state == "unreadable" {
					if err := os.Mkdir(c.Path, 0o700); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(c.Path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				var n int
				var err error
				switch operation {
				case "record":
					n, err = c.RecordAttempt("hypothesis", "abc")
				case "fail":
					n, err = c.Fail()
				case "pass":
					n, err = c.Pass()
				}
				if state != "blank" {
					if !errors.Is(err, fsio.ErrUnreadable) {
						t.Fatalf("unreadable-session refusal: %v", err)
					}
				} else if operation == "record" {
					if err != nil || n != 1 {
						t.Fatalf("record in blank file: %d, %v", n, err)
					}
					s, err := c.Load()
					if err != nil || s.Session != "session" || s.BugID != "" || s.StartedAt != "" || s.FailedFixes != 0 || len(s.Attempts) != 1 {
						t.Fatalf("blank-file default: %+v, %v", s, err)
					}
					return
				} else if exitOf(err) != 4 || err.Error() != "no attempts recorded yet" {
					t.Fatalf("blank-file close refusal: %v", err)
				}
				if state == "unreadable" {
					if info, err := os.Stat(c.Path); err != nil || !info.IsDir() {
						t.Fatalf("unreadable session replaced: %v", err)
					}
				} else if got, err := os.ReadFile(c.Path); err != nil || string(got) != body {
					t.Fatalf("refused mutation changed session: %q, %v", got, err)
				}
			})
		}
	}
}

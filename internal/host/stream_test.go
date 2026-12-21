package host

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

type writeSignalConn struct {
	net.Conn
	writing chan struct{}
}

func (c *writeSignalConn) Write(b []byte) (int, error) {
	close(c.writing)
	return c.Conn.Write(b)
}

func TestSubscribeAtBlockedWriteContext(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		name := "canceled"
		want := context.Canceled
		if deadline {
			name, want = "deadline", context.DeadlineExceeded
		}
		t.Run(name, func(t *testing.T) {
			cli, peer := net.Pipe()
			t.Cleanup(func() { cli.Close(); peer.Close() })
			conn := &writeSignalConn{Conn: cli, writing: make(chan struct{})}
			d := Deps{Dial: func(context.Context, string) (net.Conn, error) { return conn, nil }}
			ctx, cancel := context.WithCancel(context.Background())
			if deadline {
				cancel()
				ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			}
			defer cancel()
			result := make(chan error, 1)
			go func() {
				s, err := (&herdr{d: d}).subscribeAt(ctx, "unused", "test", nil, 1)
				if s != nil {
					s.Close()
				}
				result <- err
			}()
			select {
			case <-conn.writing: // The peer never reads: Write cannot finish.
			case err := <-result: // An expired context may be checked before Write.
				if !errors.Is(err, want) {
					t.Fatalf("subscribeAt = %v, want %v", err, want)
				}
				return
			case <-time.After(5 * time.Second):
				t.Fatal("subscribeAt did not reach Write or return")
			}
			cancel()
			select {
			case err := <-result:
				if !errors.Is(err, want) {
					t.Fatalf("subscribeAt = %v, want %v", err, want)
				}
			case <-time.After(5 * time.Second):
				conn.Close() // Release the old implementation before failing.
				select {
				case <-result:
				case <-time.After(5 * time.Second):
					t.Fatal("subscribeAt blocked after closing the connection")
				}
				t.Fatal("subscribeAt blocked on Write after setup context ended")
			}
		})
	}
}

func TestSubscribeAtSetupCancellationKeepsStream(t *testing.T) {
	d, server, _ := pipeDeps(t, "herdr 0.9.3", nil)
	server.serve(t, ack)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, err := (&herdr{d: d}).subscribeAt(ctx, "unused", "test", nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cancel()
	nextCtx, nextCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer nextCancel()
	if _, err := s.next(nextCtx); err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(server.conn, event("pane", "done")+"\n")
		written <- err
	}()
	f, err := s.next(nextCtx)
	if err != nil || f.Data.PaneID != "pane" {
		t.Errorf("next after setup cancellation = %+v, %v", f, err)
	}
	s.Close()
	select {
	case err := <-written:
		if err != nil {
			t.Errorf("server write after setup cancellation = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server write blocked after closing the stream")
	}
}

func TestSubscribeAtWriteError(t *testing.T) {
	d, server, _ := pipeDeps(t, "herdr 0.9.3", nil)
	server.conn.Close()
	s, err := (&herdr{d: d}).subscribeAt(context.Background(), "unused", "test", nil, 1)
	if s != nil {
		defer s.Close()
	}
	if !errors.Is(err, io.ErrClosedPipe) || !strings.Contains(err.Error(), "herdr socket:") {
		t.Fatalf("subscribeAt = %v, %v; want wrapped write error", s, err)
	}
}

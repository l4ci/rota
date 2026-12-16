package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// herdrServer is the far end of the socket: it reads the subscribe request,
// answers it, and plays recorded event lines. Shapes follow `herdr api schema`
// (protocol 22, herdr 0.9.3).
type herdrServer struct {
	conn net.Conn
	req  chan map[string]any
}

func pipeDeps(t *testing.T, version string, panes map[string]string) (Deps, *herdrServer, *fake) {
	t.Helper()
	cli, srv := net.Pipe()
	s := &herdrServer{conn: srv, req: make(chan map[string]any, 1)}
	t.Cleanup(func() { cli.Close(); srv.Close() })
	f := &fake{handler: func(_ string, a []string) Result {
		switch {
		case len(a) == 1 && a[0] == "--version":
			return Result{Stdout: version + "\n"}
		case len(a) >= 3 && a[0] == "agent" && a[1] == "get":
			if p, ok := panes[a[2]]; ok {
				return Result{Stdout: `{"id":"cli","result":{"agent":{"pane_id":"` + p + `","agent_status":"working"}}}`}
			}
			return Result{ExitCode: 1, Stderr: `{"error":{"code":"agent_not_found"}}`}
		}
		return Result{ExitCode: 1}
	}}
	d := deps(f, map[string]string{"HERDR_SOCKET_PATH": "/fake/herdr.sock"}, &clock{})
	d.Dial = func(context.Context, string) (net.Conn, error) { return cli, nil }
	return d, s, f
}

// serve reads the request and writes the ack followed by lines.
func (s *herdrServer) serve(t *testing.T, lines ...string) {
	t.Helper()
	go func() {
		line, err := bufio.NewReader(s.conn).ReadBytes('\n')
		if err != nil {
			return
		}
		var m map[string]any
		json.Unmarshal(line, &m)
		s.req <- m
		for _, l := range lines {
			if _, err := s.conn.Write([]byte(l + "\n")); err != nil {
				return
			}
		}
	}()
}

const ack = `{"id":"rota-round-wait","result":{"type":"subscription_started"}}`

func event(pane, status string) string {
	return `{"event":"pane.agent_status_changed","data":{"pane_id":"` + pane + `","workspace_id":"w1","agent_status":"` + status + `"}}`
}

var targets = []WatchTarget{{"w1", "w1:t1"}, {"w2", "w1:t2"}, {"w3", "w1:t3"}}

func panes() map[string]string {
	return map[string]string{AgentName("w1", "w1:t1"): "w1:p1", AgentName("w2", "w1:t2"): "w1:p2"}
}

func TestWatchRefusesTransientTargetLookupFailure(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		name := "only target"
		watched := targets[:1]
		if mixed {
			name = "after resolved target"
			watched = targets[:2]
		}
		t.Run(name, func(t *testing.T) {
			d, s, f := pipeDeps(t, "herdr 0.9.3", panes())
			target := watched[len(watched)-1]
			run := f.handler
			failNext := true
			f.handler = func(bin string, args []string) Result {
				if len(args) >= 3 && args[0] == "agent" && args[1] == "get" && args[2] == AgentName(target.Slot, target.Handle) && failNext {
					failNext = false
					return Result{ExitCode: 1, Stderr: `{"error":{"code":"connection_failed"}}`}
				}
				return run(bin, args)
			}
			s.serve(t, ack, event(panes()[AgentName(target.Slot, target.Handle)], "done"))
			h := New("herdr", d)
			w, err := h.(Watcher).Watch(context.Background(), watched)
			if w != nil {
				defer w.Close()
			}
			if status := h.Status(context.Background(), target.Slot, target.Handle); status.State != StatusWorking {
				t.Fatalf("subsequent Status = %+v, want working", status)
			}
			if err == nil || w != nil {
				t.Fatalf("Watch = %v, %v; transient lookup must refuse construction even though Status recovered", w, err)
			}
			if !strings.Contains(err.Error(), target.Slot) || !strings.Contains(err.Error(), "connection_failed") {
				t.Fatalf("Watch error lost target or failure evidence: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			w, err = h.(Watcher).Watch(ctx, watched)
			if err != nil {
				t.Fatalf("Watch after recovery: %v", err)
			}
			defer w.Close()
			if slot, err := w.Next(ctx); err != nil || slot != target.Slot {
				t.Fatalf("Next after recovery = %q, %v; want %s", slot, err, target.Slot)
			}
		})
	}
}

func TestWatchRefusesUnverifiableTargetLookups(t *testing.T) {
	for name, result := range map[string]Result{
		"tab stale":          {ExitCode: 1, Stderr: `{"error":{"code":"tab_not_found"}}`},
		"pane stale":         {ExitCode: 1, Stderr: `{"error":{"code":"pane_not_found"}}`},
		"agent pane stale":   {ExitCode: 1, Stderr: `{"error":{"code":"agent_pane_not_found"}}`},
		"execution failure":  {ExitCode: 127, Stderr: "cannot run herdr"},
		"failure with pane":  {ExitCode: 1, Stdout: `{"result":{"agent":{"pane_id":"w1:p1"}}}`},
		"missing pane":       {Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
		"empty pane":         {Stdout: `{"result":{"agent":{"pane_id":""}}}`},
		"non-string pane":    {Stdout: `{"result":{"agent":{"pane_id":42}}}`},
		"null agent":         {Stdout: `{"result":{"agent":null}}`},
		"malformed response": {Stdout: "not json"},
	} {
		t.Run(name, func(t *testing.T) {
			d, _, f := pipeDeps(t, "herdr 0.9.3", panes())
			run := f.handler
			f.handler = func(bin string, args []string) Result {
				if len(args) >= 3 && args[0] == "agent" && args[1] == "get" {
					return result
				}
				return run(bin, args)
			}
			d.Dial = func(context.Context, string) (net.Conn, error) {
				t.Error("dialled before resolving target")
				return nil, errors.New("unexpected dial")
			}
			w, err := New("herdr", d).(Watcher).Watch(context.Background(), targets[:1])
			if w != nil {
				defer w.Close()
			}
			if err == nil || w != nil || !strings.Contains(err.Error(), "w1") {
				t.Fatalf("Watch = %v, %v; want target lookup error", w, err)
			}
		})
	}
}

func TestWatchSubscribesPerPaneAndFiltersEvents(t *testing.T) {
	d, s, _ := pipeDeps(t, "herdr 0.9.3", panes())
	s.serve(t, ack,
		event("w1:p9", "idle"), // not watched
		`{"event":"pane.scroll_changed","data":{"pane_id":"w1:p1"}}`, // not a status change
		`not json`,
		event("w1:p2", "done"),
		`{"event":"pane_agent_status_changed","data":{"pane_id":"w1:p1","agent_status":"idle"}}`)
	w, err := New("herdr", d).(Watcher).Watch(context.Background(), targets)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	slot, err := w.Next(ctx)
	if err != nil || slot != "w2" {
		t.Fatalf("Next = %q, %v; want w2", slot, err)
	}
	if slot, err := w.Next(ctx); err != nil || slot != "w1" {
		t.Fatalf("Next (alternate spelling) = %q, %v; want w1", slot, err)
	}
	req := <-s.req
	if req["method"] != "events.subscribe" {
		t.Errorf("request = %v", req)
	}
	subs := req["params"].(map[string]any)["subscriptions"].([]any)
	if len(subs) != 2 { // w3's agent is gone: no pane to subscribe to
		t.Fatalf("subscriptions = %v", subs)
	}
	for i, pane := range []string{"w1:p1", "w1:p2"} {
		m := subs[i].(map[string]any)
		if m["type"] != "pane.agent_status_changed" || m["pane_id"] != pane {
			t.Errorf("subscription %d = %v", i, m)
		}
	}
}

func TestWatchRefusesOtherHerdrVersions(t *testing.T) {
	for _, v := range []string{"herdr 0.10.0", "herdr 1.0.0", "herdr 0.8.9", "herdr dev", ""} {
		d, _, f := pipeDeps(t, v, panes())
		_, err := New("herdr", d).(Watcher).Watch(context.Background(), targets)
		if !errors.Is(err, ErrUnsupportedHerdr) {
			t.Errorf("version %q: err = %v", v, err)
		}
		if f.count("herdr agent") != 0 {
			t.Errorf("version %q: touched agents before the version check", v)
		}
	}
	for _, v := range []string{"herdr 0.9.0", "herdr 0.9.12"} {
		if err := checkHerdrVersion(v); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
}

func TestWatchNeedsTheSocketPath(t *testing.T) {
	d, _, _ := pipeDeps(t, "herdr 0.9.3", panes())
	d.Getenv = func(string) string { return "" }
	if _, err := New("herdr", d).(Watcher).Watch(context.Background(), targets); err == nil || !strings.Contains(err.Error(), "HERDR_SOCKET_PATH") {
		t.Errorf("err = %v", err)
	}
}

func TestWatchSurfacesAnErrorReply(t *testing.T) {
	d, s, _ := pipeDeps(t, "herdr 0.9.3", panes())
	s.serve(t, `{"id":"rota-round-wait","error":{"code":"invalid_request","message":"bad subscription"}}`)
	_, err := New("herdr", d).(Watcher).Watch(context.Background(), targets)
	if err == nil || !strings.Contains(err.Error(), "bad subscription") {
		t.Errorf("err = %v", err)
	}
}

func TestWatchStreamClosedIsAnError(t *testing.T) {
	d, s, _ := pipeDeps(t, "herdr 0.9.3", panes())
	s.serve(t, ack)
	w, err := New("herdr", d).(Watcher).Watch(context.Background(), targets)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	s.conn.Close() // herdr went away
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := w.Next(ctx); !errors.Is(err, ErrStreamLost) || ctx.Err() != nil {
		t.Errorf("Next = %v, want ErrStreamLost before the deadline", err)
	}
}

func TestWatchEventsLostFrameIsAStreamLoss(t *testing.T) {
	for name, frame := range map[string]string{
		"event": `{"event":"events_lost","data":{}}`,
		"error": `{"error":{"code":"events_lost","message":"subscriber lagged"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			d, s, _ := pipeDeps(t, "herdr 0.9.3", panes())
			s.serve(t, ack, frame)
			w, err := New("herdr", d).(Watcher).Watch(context.Background(), targets)
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := w.Next(ctx); !errors.Is(err, ErrStreamLost) {
				t.Errorf("Next = %v, want ErrStreamLost", err)
			}
		})
	}
}

func TestWatchNextEndsWithItsContext(t *testing.T) {
	d, s, _ := pipeDeps(t, "herdr 0.9.3", panes())
	s.serve(t, ack)
	w, err := New("herdr", d).(Watcher).Watch(context.Background(), targets)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := w.Next(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Next = %v", err)
	}
}

func TestWatchCloseReleasesStream(t *testing.T) {
	d, s, _ := pipeDeps(t, "herdr 0.9.3", panes())
	s.serve(t, ack)
	w, err := New("herdr", d).(Watcher).Watch(context.Background(), targets)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	w.Close()
	var b [1]byte
	if _, err := s.conn.Read(b[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("server read after Close = %v, want EOF", err)
	}
}

func TestWatchWithNoLivePaneNeverDials(t *testing.T) {
	d, _, _ := pipeDeps(t, "herdr 0.9.3", map[string]string{})
	d.Dial = func(context.Context, string) (net.Conn, error) { t.Fatal("dialled"); return nil, nil }
	w, err := New("herdr", d).(Watcher).Watch(context.Background(), targets)
	if err != nil {
		t.Fatal(err)
	}
	if w == nil {
		t.Fatal("Watch returned no watch for positively absent agents")
	}
	defer w.Close()
}

func TestWatchWithNoLivePaneBlocksUntilCancelled(t *testing.T) {
	d, _, _ := pipeDeps(t, "herdr 0.9.3", map[string]string{})
	w, err := New("herdr", d).(Watcher).Watch(context.Background(), targets)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := w.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Next = %v", err)
	}
}

func TestTmuxIsNotAWatcher(t *testing.T) {
	if _, ok := New("tmux", deps(&fake{}, nil, &clock{})).(Watcher); ok {
		t.Error("tmux has no event stream; the caller polls it")
	}
}

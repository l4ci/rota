package worker

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/host"
)

// Record per-slot ordering without assuming which reader starts first.
type pollProbe struct {
	*fakeHost
	parallel bool
	mu       sync.Mutex
	log      map[string]string
	calls    []string
	onRead   func(context.Context, string, int)
}

func (p *pollProbe) Capabilities() host.Capabilities {
	return host.Capabilities{ParallelPoll: p.parallel, TurnReader: p}
}

func (p *pollProbe) record(slot, step string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, slot+step)
	p.log[slot] += step
	return p.log[slot]
}

func (p *pollProbe) Turn(_ context.Context, slot, handle string) (host.Turn, bool) {
	p.record(slot, "T")
	return host.Turn{Status: host.StatusDone, CompletionSeq: 2}, slot == "finished"
}

func (p *pollProbe) ReadPane(ctx context.Context, slot, handle string, lines int) (host.PaneRead, error) {
	n := strings.Count(p.record(slot, "R"), "R")
	if p.onRead != nil {
		p.onRead(ctx, slot, n)
	}
	if slot == "gone" {
		if n == 1 {
			return host.PaneRead{}, host.ErrPaneGone
		}
		return host.PaneRead{}, nil
	}
	return host.PaneRead{Text: "ROTA-DONE " + slot + " evidence-" + handle}, nil
}

func (p *pollProbe) Status(_ context.Context, slot, handle string) host.AgentStatus {
	p.record(slot, "S")
	return host.AgentStatus{}
}

func TestClassifyParallel(t *testing.T) {
	for _, cancelPhase := range []int{0, 1, 2} {
		t.Run(fmt.Sprintf("cancelPhase=%d", cancelPhase), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var targets []pollTarget
			for _, name := range []string{"a", "b", "gone", "d", "finished", "unsent", "g", "h", "i"} {
				targets = append(targets, pollTarget{name: name, handle: "tab-" + name, turnSeq: 1, unsent: name == "unsent"})
			}
			p := &pollProbe{parallel: true, log: map[string]string{}}
			var active, reads, settles int
			barriers := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
			p.onRead = func(ctx context.Context, slot string, n int) {
				p.mu.Lock()
				active++
				reads++
				if active > 4 || n != settles+1 {
					t.Errorf("%s read %d with %d active after %d settles", slot, n, active, settles)
				}
				barrier := barriers[n-1]
				if active == 4 && barrier != nil {
					if n == cancelPhase {
						cancel()
					}
					close(barrier)
					barriers[n-1] = nil
				}
				p.mu.Unlock()
				if barrier != nil {
					select {
					case <-barrier:
					case <-ctx.Done():
					}
				}
				p.mu.Lock()
				active--
				p.mu.Unlock()
			}
			e := Env{Sleep: func(time.Duration) {
				p.mu.Lock()
				defer p.mu.Unlock()
				if active != 0 || reads != len(targets) {
					t.Errorf("settle with %d active after %d reads", active, reads)
				}
				settles++
			}}
			rows, _, slept := e.classify(ctx, p, targets, 0, 50, nil)
			if ctx.Err() == context.DeadlineExceeded {
				t.Fatal("four captures did not overlap")
			}
			if active != 0 {
				t.Fatalf("returned with %d readers", active)
			}
			if cancelPhase != 0 {
				if rows != nil || reads != 4+(cancelPhase-1)*len(targets) || settles != cancelPhase-1 || strings.Contains(strings.Join(p.calls, ""), "S") {
					t.Fatalf("after cancellation rows=%v settles=%d calls=%v", rows, settles, p.calls)
				}
				return
			}
			if !slept || settles != 1 || len(rows) != len(targets) {
				t.Fatalf("slept=%t settles=%d rows=%v", slept, settles, rows)
			}
			for i, target := range targets {
				slot := target.name
				want, state := "TRRS", StateDone
				switch slot {
				case "gone":
					state = StateDead
				case "finished":
					want = "TR"
				case "unsent":
					want, state = "TR", StateBlocked
				}
				if got := rows[i]; got.Name != slot || got.State != state || (state == StateDone && got.Evidence != "evidence-"+target.handle) || p.log[slot] != want {
					t.Errorf("%s row=%+v calls=%s, want %s %s", slot, got, p.log[slot], state, want)
				}
			}
		})
	}
}

func TestClassifySerialFallback(t *testing.T) {
	for _, parallel := range []bool{false, true} {
		p := &pollProbe{parallel: parallel, log: map[string]string{}}
		targets := []pollTarget{{name: "a", handle: "1"}, {name: "b", handle: "2"}}
		if parallel {
			targets[1].handle = targets[0].handle
		}
		e := Env{Sleep: func(time.Duration) { p.record("", "-") }}
		e.classify(context.Background(), p, targets, 0, 50, nil)
		if got := strings.Join(p.calls, " "); got != "aR bR - aR aS bR bS" {
			t.Errorf("parallel=%t calls=%q", parallel, got)
		}
	}
}

// Both workers finish in one poll, but the second slot answers first.
type outOfOrderHost struct {
	*waitHost
	second  chan struct{}
	answers []string
}

func (h *outOfOrderHost) Capabilities() host.Capabilities {
	return host.Capabilities{ParallelPoll: true}
}

func (h *outOfOrderHost) Status(ctx context.Context, slot, handle string) host.AgentStatus {
	if slot == "w1" {
		select {
		case <-h.second:
		case <-ctx.Done():
		}
	}
	status := h.waitHost.Status(ctx, slot, handle)
	h.mu.Lock()
	h.answers = append(h.answers, slot)
	h.mu.Unlock()
	if slot == "w2" {
		select {
		case h.second <- struct{}{}:
		case <-ctx.Done():
		}
	}
	return status
}

func TestWaitParallelReadsKeepWakeAndRecordingOrder(t *testing.T) {
	dir := waitProject(t, 2, map[string]string{"w1": "one", "w2": "two"})
	h := &outOfOrderHost{waitHost: newWaitHost("tmux"), second: make(chan struct{})}
	for _, name := range []string{"w1", "w2"} {
		h.set(name, "ROTA-BLOCKED "+name+": question from "+name, host.AgentStatus{})
	}
	e := envWith(h)
	for _, name := range []string{"w1", "w2"} {
		got, err := e.Wait(bg, dir, WaitOpts{Timeout: 5 * time.Second})
		if err != nil || got.Slot != name || got.State != StateBlocked || got.Evidence != "question from "+name {
			t.Fatalf("want %s next, got %+v, %v", name, got, err)
		}
		if strings.Join(h.answers, ",") != "w2,w1" {
			t.Fatalf("host response order = %v", h.answers)
		}
		h.answers = nil
		reg := LoadRegistryTolerant(dir)
		if !IsBlocked(reg.Slot(name).State()) || reg.Slot(name).Seen() == "" {
			t.Fatalf("missing recorded wake for %s", name)
		}
		if name == "w1" && (!IsBusy(reg.Slot("w2").State()) || reg.Slot("w2").Seen() != "") {
			t.Fatal("consumed the second wake before returning it")
		}
	}
}

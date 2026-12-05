package escalation

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/tracker"
)

// countingForge counts thread reads and comment URL lookups.
type countingForge struct {
	deliveryForge
	reads, urls int
}

func (f *countingForge) Comments(ctx context.Context, k tracker.IssueKey) ([]tracker.Comment, error) {
	f.reads++
	return f.deliveryForge.Comments(ctx, k)
}

func (f *countingForge) CommentURL(ctx context.Context, k tracker.IssueKey, id string) (string, error) {
	f.urls++
	return f.deliveryForge.CommentURL(ctx, k, id)
}

type notifyingHost struct {
	host.Host
	raised *int
}

func (h notifyingHost) Capabilities() host.Capabilities { return host.Capabilities{Notifier: h} }
func (notifyingHost) Require() error                    { return nil }
func (h notifyingHost) Notify(context.Context, string, string) {
	*h.raised++
}

func hostEnv(t *testing.T, f Forge, dispatch string, h host.Host) Env {
	t.Helper()
	v, err := jsonx.Decode([]byte(`{"round":{"dispatch":"` + dispatch + `"}}`))
	if err != nil {
		t.Fatal(err)
	}
	env := deliveryEnv(f)
	env.Config = func(string) any { return v }
	env.LookPath = func(name string) (string, error) { return "/bin/" + name, nil }
	env.Host = func(host.Kind) host.Host { return h }
	return env
}

func noNotificationWarnings(warns []string) int {
	n := 0
	for _, w := range warns {
		if strings.HasPrefix(w, "no notification") {
			n++
		}
	}
	return n
}

// sendOne posts one escalation and makes the fake thread hold its comment.
func sendOne(t *testing.T, env Env, root string, f *countingForge) SendResult {
	t.Helper()
	var posted []tracker.Comment
	f.create = func(body string) (string, error) {
		posted = []tracker.Comment{{ID: "77", Body: body}}
		return "77", nil
	}
	f.read = func() ([]tracker.Comment, error) { return posted, nil }
	res, err := Send(context.Background(), env, root, SendOpts{Number: 3, Title: "t", Body: "b"})
	if err != nil {
		t.Fatal(err)
	}
	f.reads, f.urls = 0, 0
	return res
}

func TestCheckOnlyReadsTheThreadWithoutANotifier(t *testing.T) {
	for _, dispatch := range []string{"tmux", "subagent"} {
		t.Run(dispatch, func(t *testing.T) {
			root, f := t.TempDir(), &countingForge{}
			env := hostEnv(t, f, dispatch, bareHost{})
			if n := noNotificationWarnings(sendOne(t, env, root, f).Warnings); n != 1 {
				t.Fatalf("send no-notification warnings = %d, want 1", n)
			}
			res, err := Check(context.Background(), env, root, nil)
			if err != nil {
				t.Fatal(err)
			}
			if f.reads != 1 || f.urls != 0 || len(res.Warnings) != 0 || res.Changed {
				t.Fatalf("reads=%d urls=%d changed=%v warnings=%q", f.reads, f.urls, res.Changed, res.Warnings)
			}
		})
	}
}

func TestCheckRaisesAMissedNotification(t *testing.T) {
	root, f, raised := t.TempDir(), &countingForge{}, 0
	sendOne(t, hostEnv(t, f, "tmux", bareHost{}), root, f)
	env := hostEnv(t, f, "herdr", notifyingHost{raised: &raised})
	res, err := Check(context.Background(), env, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if raised != 1 || !res.Changed || !res.Reports[0].Entry.Notified || !Load(root)[0].Notified {
		t.Fatalf("raised=%d changed=%v reports=%+v", raised, res.Changed, res.Reports)
	}
}

func TestCheckRecoversAnUndeliveredEscalationWithoutANotifier(t *testing.T) {
	root, f := t.TempDir(), &countingForge{}
	env := hostEnv(t, f, "tmux", bareHost{})
	var posted []tracker.Comment
	f.create = func(body string) (string, error) {
		posted = []tracker.Comment{{ID: "77", Body: body}}
		return "", context.DeadlineExceeded
	}
	f.read = func() ([]tracker.Comment, error) { return posted, nil }
	if _, err := Send(context.Background(), env, root, SendOpts{Number: 3, Title: "t", Body: "b"}); err == nil {
		t.Fatal("send with a lost create response succeeded")
	}
	// The unknown outcome is reconciled by a passive check, once the retry is due.
	env.Now = func() time.Time { return time.Now().Add(time.Hour) }
	if _, err := Check(context.Background(), env, root, nil); err != nil {
		t.Fatal(err)
	}
	if got := Load(root)[0]; got.CommentID != "77" || got.Delivery.State != DeliveryDelivered {
		t.Fatalf("entry = %+v delivery = %+v", got, got.Delivery)
	}
}

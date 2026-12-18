package roundwatch

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gate"
	"github.com/l4ci/rota/internal/postgate"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/roundtick"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// A real pass saves the attention item before returning its late error. The
// watch must deliver that report now: the saved item will not be new next time.
func TestAutopilotKeepsFailedPassReportAfterMerge(t *testing.T) {
	boom := errors.New("tracker down")
	w := &failedPassWorld{err: boom, reg: worker.ParseRegistry(`{
		"slots":[{"name":"ben","state":"blocked"},{"name":"dana","state":"idle"}],
		"prs":[{"pr":"#12","base":"main"}]
	}`)}
	cd := t.TempDir()
	fc := &fakeClock{now: time.Unix(0, 0)}
	env := fc.env(func(time.Duration) (*SlotNews, error) { return nil, nil }, empty, empty)
	var partial roundtick.Result
	res, err := RunAutopilot(context.Background(), env, Opts{Heartbeat: time.Minute}, AutopilotOpts{
		Tick: func() (roundtick.Result, error) {
			r, err := roundtick.RunPass(context.Background(), roundtick.Pass{
				CommonDir: cd, Round: 7,
				Config: roundtick.Config{Settings: roundcfg.Settings{Roster: []string{"ben", "dana"}}, MergeApproval: gate.MergeNone, Base: "main"},
				World:  func(roundtick.State, bool) roundtick.World { return w },
			})
			partial = r
			return r, err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(res.TickErr, boom) || res.Reason != ReasonChange {
		t.Fatalf("failed pass: %+v", res)
	}
	if len(partial.Did) != 1 || partial.Did[0].Action != roundtick.ActionMerge || partial.Did[0].Target != "#12" ||
		len(partial.New) != 1 || partial.New[0].Kind != "blocked" || partial.New[0].Target != "ben" {
		t.Fatalf("pass did not reach the late failure after merging: %+v", partial)
	}
	st, err := roundtick.LoadState(cd, 7)
	if err != nil || !reflect.DeepEqual(st.Reported, []string{"blocked ben"}) {
		t.Fatalf("saved report: %+v, %v", st, err)
	}
	if res.Tick == nil || !reflect.DeepEqual(*res.Tick, partial) {
		t.Fatalf("watch dropped failed pass report: tick %+v, want %+v", res.Tick, partial)
	}
}

// Only the external boundaries this pass reaches are supplied. Unexpected
// operations fail through the embedded interfaces instead of succeeding silently.
type failedPassWorld struct {
	roundtick.World
	postgate.Runner
	reg worker.Registry
	err error
}

func (w *failedPassWorld) Observing() bool                                        { return false }
func (w *failedPassWorld) TolerantRegistry() worker.Registry                      { return w.reg }
func (w *failedPassWorld) Registry() (worker.Registry, error)                     { return w.reg, nil }
func (w *failedPassWorld) Forge(context.Context) (roundtick.PRViewer, error)      { return w, nil }
func (w *failedPassWorld) FreshForge(context.Context) (roundtick.PRViewer, error) { return w, nil }
func (w *failedPassWorld) PRView(context.Context, int) (tracker.PRInfo, error) {
	return tracker.PRInfo{State: "OPEN", Base: "main", HeadSHA: "head123"}, nil
}
func (w *failedPassWorld) Reconcile(context.Context) (round.Outcome, error) {
	return round.Outcome{}, nil
}
func (w *failedPassWorld) Landing(_ context.Context, req postgate.Request) (postgate.Env, postgate.Request, error) {
	return postgate.Env{Runner: w}, req, nil
}
func (w *failedPassWorld) Gate(context.Context, string, postgate.GateOpts) (postgate.GateResult, error) {
	return postgate.GateResult{Verdict: "pass"}, nil
}
func (w *failedPassWorld) Root() string                                          { return "" }
func (w *failedPassWorld) Stop() (bool, string, error)                           { return false, "", nil }
func (w *failedPassWorld) Capped(context.Context) string                         { return "" }
func (w *failedPassWorld) FollowUp() roundtick.FollowUpSources                   { return roundtick.FollowUpSources{} }
func (w *failedPassWorld) Candidates(context.Context) ([]round.Candidate, error) { return nil, w.err }
func (w *failedPassWorld) Review() roundtick.Reviewer                            { return nil }
func (w *failedPassWorld) TestAudit(context.Context) ([]string, error)           { return nil, nil }
func (w *failedPassWorld) Audit(roundtick.Action)                                {}
func (w *failedPassWorld) Say(string)                                            {}
func (w *failedPassWorld) Warn(string)                                           {}
func (w *failedPassWorld) Now() time.Time                                        { return time.Unix(0, 0) }

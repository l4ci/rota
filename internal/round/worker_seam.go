package round

import (
	"context"
	"time"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/worker"
)

// Worker is every worker operation a round performs, listed once: the seam
// between round and internal/worker. Env.Worker holds one; WithWorkerEnv adapts
// the concrete worker.Env behind it, and a test fakes the few methods its verb
// reaches.
type Worker interface {
	// Accounts is the meter reader quota and the ledger read; nil means none.
	// WithAccounts returns the worker with it set.
	Accounts() *worker.Accounts
	WithAccounts(a *worker.Accounts) Worker

	// Ledger is the round ledger's recorder: Note warns when a row is not
	// written, AppendErr returns the failure for a verb that must exit non-zero.
	Ledger() *ledger.Recorder
	BounceFacts(root, repo, branch, head, cause string) ledger.BounceFacts

	GateConfig(root string) worker.GateConfig
	Verify(ctx context.Context, cfg worker.GateConfig, root, dir string) (worker.VerifyResult, error)
	LandGate(ctx context.Context, root string) (worker.LandGate, error)
	BounceStore(root string) (worker.BounceStore, error)

	PoolInit(ctx context.Context, root string, o worker.InitOpts, acc *worker.Accounts) (worker.InitResult, error)
	LoginProblem(ctx context.Context, kind, home string) string
	ModelAppliesTo(root, kind string) bool
	NeedsModel(root, kind string) bool
	PlanLaunch(root, kind, model string) (worker.LaunchPlan, error)
	PreflightAs(ctx context.Context, root, slot string, lp worker.LaunchPlan, account *string) (harness.Setup, error)
	Dispatch(ctx context.Context, root string, o worker.DispatchOpts) (worker.DispatchResult, error)
	Poll(ctx context.Context, root string, o worker.PollOpts) (worker.PollResult, error)

	ClearLabel(ctx context.Context, root, slot string)
	// SigningRound and PostMail name the round signed text carries.
	SigningRound(ctx context.Context, root string, override int) int
	PostMail(ctx context.Context, root, slot, kind, text string, now time.Time) (worker.Mail, error)
	SweepSlot(ctx context.Context, root, slot string)
	KillSlot(ctx context.Context, root, slot string) error
	ResetTo(root, slot, task, newBranch string, checkOnly bool) (worker.ResetResult, error)
	// StartBase is the ref ResetTo cuts a branch from when the slot's base is base.
	StartBase(root, slot, base string) (string, error)
	// FetchedBase is StartBase on the refs as last fetched.
	FetchedBase(root, base string) (string, error)
	ResetFrom(root, slot, task, newBranch, from string, checkOnly bool) (worker.ResetResult, error)
	ReleaseExternal(root, name string, prune bool) error
	// CoreConsumed says the slot's saved Core delivery was demonstrably acted on.
	CoreConsumed(ctx context.Context, root string, s *worker.Slot) bool
}

// envWorker is the one adapter of the concrete worker.Env to Worker. The
// embedded env supplies the operations; the methods below cover those that are
// fields, or free functions taking the env, on the worker side.
type envWorker struct{ worker.Env }

// WithWorkerEnv wires the worker operations and the round's machine reads from
// the same environment. Resolve defaults once so an injected clock is shared.
func (e Env) WithWorkerEnv(w worker.Env) Env {
	w = w.WithDefaults()
	e.Now, e.Getenv, e.Home, e.Config = w.Now, w.Getenv, w.Home, w.Config
	e.Worker = &envWorker{w}
	return e
}

func (w *envWorker) Accounts() *worker.Accounts { return w.Env.Accounts }
func (w *envWorker) Ledger() *ledger.Recorder   { return w.Env.Ledger() }
func (w *envWorker) BounceFacts(root, repo, branch, head, cause string) ledger.BounceFacts {
	return w.Env.BounceFacts(root, repo, branch, head, cause)
}
func (w *envWorker) WithAccounts(a *worker.Accounts) Worker {
	c := *w
	c.Env.Accounts = a
	return &c
}

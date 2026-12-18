package worker

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"sync"
	"time"

	"github.com/l4ci/rota/internal/change"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/tracker"
)

// GateConfig is the typed owner of the config keys the gate, the train and
// verify read: test.*, ship.review, issues.* and round.sharedPaths. It is
// loaded once per run (Env.GateConfig) and passed down, so no worker interface
// takes the raw config tree or a dotted key.
//
// A key that is bad is reported where the old code reported it, not at load:
// the *Err fields hold the parse error until the step that needs the value
// asks for it (Where, CISettings, ReviewPolicy, IsolateEnabled).
type GateConfig struct {
	vacuous vacuousConfig
	// Refs is test.refs, RefsPattern test.refsPattern: what `worker refs`
	// runs and which changed files it may commit (#3099).
	Refs        []string
	RefsPattern *regexp.Regexp
	refsErr     error
	refsListErr error // test.refs is no list of strings: refuses worker refs only
	// rerunTemplate is test.vacuousCommand: how a train's alone-runs select
	// only the failing tests (#3095).
	rerunTemplate string
	// rerunTests opts gate retries and train diagnosis into per-runner selection.
	rerunTests rerunTemplates
	// rerunCheck is test.rerunCheck: the command that runs one failing
	// check ({check}) alone, so a train re-runs and bisects it narrowed (#3992).
	rerunCheck string
	// goCheck is test.goCheck: the gate check whose Go failures can select -run.
	goCheck string
	// Full is test.full, or the deprecated refactor.verifyCommands while a
	// config still holds only that. Fast and E2E are test.fast and test.e2e.
	Full, Fast, E2E []string
	// CIChecks is test.ciChecks: the CI checks that must all pass.
	CIChecks []string
	// Docs and Small are test.docs and test.small: what the gate and train run
	// in place of test.full and test.e2e for a docs-tier or small-tier change.
	Docs, Small []string
	// Tracker is the forge adapter settings (issues.*).
	Tracker tracker.Settings
	// InProgressLabel is issues.labels.inProgress.
	InProgressLabel string
	// ClosedLabels is the workflow-state set a landed PR clears from its closed
	// issue (labels.ClosedDrop).
	ClosedLabels []string
	// Support is round.support and SupportLabel the derived machine pin: an issue
	// carrying the label under a set Support belongs to the support machine,
	// and its relays travel as issue comments (#1827).
	Support, SupportLabel string
	// SharedPaths is round.sharedPaths.
	SharedPaths []string
	// TDD is work.tdd: a behavior change needs a recorded red-first run.
	TDD bool
	// BaseBranch is git.baseBranch, "" to auto-detect: the project's default
	// branch, whose commits the attempt check never judges.
	BaseBranch string
	// Remote is git.remote: where the gate and the train fetch from and push to.
	Remote string
	// RemoteErr is an invalid git.remote: nothing runs git on it.
	RemoteErr error

	legacy       bool       // Full came from refactor.verifyCommands
	legacyOnce   *sync.Once // shared by copies, so the warning prints once per read
	where        string
	whereErr     error
	ciMinutes    int
	ciErr        error
	sourceErr    error // an invalid forge.provider or issues.source: a corrupt config
	review       config.ReviewPolicy
	reviewErr    error
	cross        roundcfg.CrossReview
	crossErr     error
	lenses       config.Lenses
	lensesErr    error
	change       change.Policy
	changeErr    error
	tddErr       error
	testsErr     error // a malformed test command list or test.ciChecks
	isolate      bool
	isolateErr   error
	slots        int
	slotsErr     error
	baseEvery    int
	baseEveryErr error
}

// trainRerunTemplates keeps the legacy Go selector used by train diagnosis.
// Explicit per-runner templates take precedence over test.vacuousCommand.
func (c GateConfig) trainRerunTemplates() rerunTemplates {
	t := c.rerunTests
	if t.Go == "" {
		t.Go = c.rerunTemplate
	}
	return t
}

// RemoteName is the configured git remote, origin for a config that sets none.
func (c GateConfig) RemoteName() string {
	if c.Remote == "" {
		return "origin"
	}
	return c.Remote
}

// GateConfig reads root's config once, through Env.Config.
func (e Env) GateConfig(root string) GateConfig {
	return ParseGateConfig(e.WithDefaults().Config(root))
}

// ParseGateConfig is Env.GateConfig on a config tree already read. It is the
// one place that knows the key names. Tracker is read leniently on purpose: an
// invalid forge.provider or issues.source reads as its default here, and rota
// doctor reports it (tracker.ValidateConfig).
func ParseGateConfig(cfg any) GateConfig {
	rs := roundcfg.Lenient(cfg)
	c := GateConfig{
		Tracker:         tracker.SettingsFromConfig(cfg),
		InProgressLabel: rs.Labels.InProgress,
		ClosedLabels:    config.ClosedIssueLabels(cfg),
		SharedPaths:     rs.SharedPaths,
		Support:         roundcfg.SupportName(cfg),
		SupportLabel:    roundcfg.MachineLabel(roundcfg.SupportName(cfg)),
	}
	t := rs.Tests
	c.Full, c.Fast, c.legacy, c.testsErr = t.Full, t.Fast, t.Legacy, t.Err
	var e2eErr, ciChecksErr, docsErr, smallErr error
	c.E2E, e2eErr = checkedCommandList(cfg, "test.e2e")
	c.CIChecks, ciChecksErr = checkedCommandList(cfg, "test.ciChecks")
	c.Docs, docsErr = checkedCommandList(cfg, "test.docs")
	c.Small, smallErr = checkedCommandList(cfg, "test.small")
	c.testsErr = errors.Join(c.testsErr, e2eErr, ciChecksErr, docsErr, smallErr)
	c.legacyOnce = new(sync.Once)
	c.vacuous = parseVacuousConfig(cfg)
	c.Refs, c.refsListErr = checkedCommandList(cfg, "test.refs")
	c.RefsPattern, c.refsErr = parseRefsPattern(cfg)
	c.rerunTemplate = config.String(cfg, "test.vacuousCommand")
	c.rerunTests = rerunTemplates{
		Go:         config.String(cfg, "test.rerunTests.go"),
		Playwright: config.String(cfg, "test.rerunTests.playwright"),
		Vitest:     config.String(cfg, "test.rerunTests.vitest"),
	}
	c.rerunCheck = config.String(cfg, "test.rerunCheck")
	c.goCheck = config.String(cfg, "test.goCheck")
	c.TDD, c.tddErr = t.TDD, t.TDDErr
	c.where, c.whereErr = parseFullWhere(cfg, c.CIChecks)
	c.sourceErr = tracker.ValidateConfig(cfg)
	c.Remote, c.RemoteErr = config.GitRemote(cfg)
	c.BaseBranch = config.String(cfg, "git.baseBranch")
	c.ciMinutes, c.ciErr = config.Int(cfg, "test.ciTimeoutMinutes", 1, 24*60)
	c.review, c.reviewErr = config.ReviewPolicyOf(cfg)
	c.cross, c.crossErr = roundcfg.ParseCrossReview(cfg)
	c.lenses, c.lensesErr = config.LensesOf(cfg)
	c.change, c.changeErr = config.ChangePolicyOf(cfg)
	c.isolate, c.isolateErr = config.Bool(cfg, "test.isolate")
	minSlots, maxSlots := config.Bounds("test.slots")
	c.slots, c.slotsErr = config.Int(cfg, "test.slots", minSlots, maxSlots)
	c.baseEvery, c.baseEveryErr = config.Int(cfg, "test.baseEvery", 0, config.MaxInt)
	return c
}

// parseFullWhere reads test.fullWhere: local (the default) or ci. Any other
// value is an error, so a typo never falls back to a local run silently, and
// so is ci with no test.ciChecks: CI mode only knows a run is green by the
// checks it names.
func parseFullWhere(cfg any, ciChecks []string) (string, error) {
	switch w := config.String(cfg, "test.fullWhere"); w {
	case WhereLocal:
		return w, nil
	case WhereCI:
		if len(ciChecks) == 0 {
			return "", fail(exitcode.ExitInternal, "test.fullWhere is ci, but test.ciChecks names no check to wait for").
				WithHint(`list the CI checks that must pass, e.g. rota config set test.ciChecks '["test"]'`)
		}
		return w, nil
	default:
		v, _ := config.Lookup(cfg, "test.fullWhere")
		return "", fail(exitcode.ExitInternal, fmt.Sprintf("test.fullWhere must be local or ci (got %v)", v))
	}
}

// Where is test.fullWhere (WhereLocal or WhereCI), or the error of a bad value.
func (c GateConfig) Where() (string, error) { return c.where, c.whereErr }

// Tier is test.<tier> (fast, full or e2e); full carries the legacy fallback
// (see WarnLegacy).
func (c GateConfig) Tier(tier string) []string {
	switch tier {
	case "fast":
		return c.Fast
	case "full":
		return c.Full
	case "e2e":
		return c.E2E
	}
	return nil
}

// WarnLegacy writes the one deprecation warning to w when the full commands
// came from refactor.verifyCommands. Callers that verify with them pass their
// own writer; repeated calls on a config (or a copy of it) print it once.
func (c GateConfig) WarnLegacy(w io.Writer) {
	if !c.legacy {
		return
	}
	c.legacyOnce.Do(func() {
		fmt.Fprintln(w, "rota: refactor.verifyCommands is deprecated; run rota config fill to move it to test.full")
	})
}

// FullOnly is true when test.fast is empty but a full command is set.
func (c GateConfig) FullOnly() bool { return roundcfg.Tests{Full: c.Full, Fast: c.Fast}.FullOnly() }

// HasVerifyCommands reports whether Verify has anything to run.
func (c GateConfig) HasVerifyCommands() bool { return len(c.Full) > 0 }

// ReviewPolicy is ship.review, or the error of a malformed one.
func (c GateConfig) ReviewPolicy() (config.ReviewPolicy, error) { return c.review, c.reviewErr }

// CrossReview is the cross-harness review settings, or the error of a
// malformed review.crossLabels or round.harnesses.
func (c GateConfig) CrossReview() (roundcfg.CrossReview, error) { return c.cross, c.crossErr }

// Lenses is review.lenses, or the error of a malformed one.
func (c GateConfig) Lenses() (config.Lenses, error) { return c.lenses, c.lensesErr }

// ChangePolicy is change.*, or the error of a malformed one. Callers classify
// as full on the error rather than refuse.
func (c GateConfig) ChangePolicy() (change.Policy, error) { return c.change, c.changeErr }

// TDDEnabled is work.tdd, or the error of a non-boolean value.
func (c GateConfig) TDDEnabled() (bool, error) { return c.TDD, c.tddErr }

// TestsErr is the error of a malformed test command list or test.ciChecks.
// The lists read as empty; loadGateInput refuses the gate and the train with it,
// before the empty test.full check can blame a key that is set.
func (c GateConfig) TestsErr() error { return c.testsErr }

// TestSlots is test.slots: how many heavy test runs may hold the test lock at
// once. A bad value is the error, so a typo never widens the lock silently.
func (c GateConfig) TestSlots() (int, error) { return c.slots, c.slotsErr }

// BaseEvery is the number of small landings between full base checks, zero when disabled.
func (c GateConfig) BaseEvery() (int, error) { return c.baseEvery, c.baseEveryErr }

// IsolateEnabled is test.isolate, or the error of a non-boolean value.
func (c GateConfig) IsolateEnabled() (bool, error) { return c.isolate, c.isolateErr }

// CISettings is how long a CI wait lasts: test.ciTimeoutMinutes, and
// ROTA_CI_POLL, ROTA_CI_START_WAIT and ROTA_CI_TIMEOUT (seconds) over the
// built-in values.
func (c GateConfig) CISettings(getenv func(string) string) (ciSettings, error) {
	if c.ciErr != nil {
		return ciSettings{}, c.ciErr
	}
	s := ciSettings{poll: 20 * time.Second, start: 5 * time.Minute, timeout: time.Duration(c.ciMinutes) * time.Minute}
	s.applyEnv(getenv)
	return s, nil
}

// checkedCommandList validates a test list before trimming its string entries.
// Like test.full, missing and null keys use the schema's empty default.
func checkedCommandList(cfg any, key string) ([]string, error) {
	v, err := config.Value(cfg, key)
	if err != nil {
		return nil, err
	}
	cmds, err := config.StringList(key, v)
	if err != nil {
		return nil, err
	}
	return cmds, nil
}

// forTier is the config a change of tier t verifies with: Full is test.docs or
// test.small, with {files} expanded to files, and E2E is cleared. ran names the
// list that runs and skipped the tiers it replaced. A full tier, or a tier
// whose own list is empty, keeps c unchanged: ran is test.full, skipped nil.
func (c GateConfig) forTier(t change.Tier, files []string) (cfg GateConfig, ran string, skipped []string) {
	var cmds []string
	switch t {
	case change.TierDocs:
		cmds, ran = c.Docs, "test.docs"
	case change.TierSmall:
		cmds, ran = c.Small, "test.small"
	}
	if len(cmds) == 0 {
		return c, tierFull, nil
	}
	cfg = c
	cfg.Full, cfg.E2E = proof.Commands(files, proof.ShellLines(cmds)...), nil
	skipped = []string{tierFull}
	if len(c.E2E) > 0 {
		skipped = append(skipped, tierE2E)
	}
	return cfg, ran, skipped
}

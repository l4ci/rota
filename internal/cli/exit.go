package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync/atomic"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/exitmap"
)

// Exit codes and the error type live in internal/exitcode so artifact and
// worker return the same type; these aliases keep the cli spelling.
const (
	ExitOK             = exitcode.ExitOK
	ExitFailed         = exitcode.ExitFailed
	ExitUsage          = exitcode.ExitUsage
	ExitResolution     = exitcode.ExitResolution
	ExitRefused        = exitcode.ExitRefused
	ExitUnavailable    = exitcode.ExitUnavailable
	ExitRetry          = exitcode.ExitRetry
	ExitInternal       = exitcode.ExitInternal
	ExitInterrupted    = exitcode.ExitInterrupted
	ExitNotImplemented = exitcode.ExitNotImplemented
)

// CodeName is the error.code string for an exit code.
func CodeName(exit int) string { return exitcode.CodeName(exit) }

// Error is a verb failure with its exit code and an optional hint line.
type Error = exitcode.Error

func newErr(exit int, hint, format string, a ...any) *Error {
	return &Error{Exit: exit, Message: fmt.Sprintf(format, a...), Hint: hint}
}

// Failed: the verb ran and the answer is no (exit 1).
func Failed(format string, a ...any) *Error { return newErr(ExitFailed, "", format, a...) }

// Usage: bad invocation (exit 2).
func Usage(format string, a ...any) *Error { return newErr(ExitUsage, "", format, a...) }

// Resolution: something named or required could not be resolved (exit 3).
func Resolution(format string, a ...any) *Error { return newErr(ExitResolution, "", format, a...) }

// Refused: a mutating verb declined to break an invariant (exit 4).
func Refused(format string, a ...any) *Error { return newErr(ExitRefused, "", format, a...) }

// Unavailable: an external dependency is missing or failing (exit 5).
func Unavailable(format string, a ...any) *Error { return newErr(ExitUnavailable, "", format, a...) }

// Retry: a transient condition, such as a rate limit or a busy lock (exit 6).
func Retry(format string, a ...any) *Error { return newErr(ExitRetry, "", format, a...) }

// configFail translates the config errors in the classes c into their exit
// codes (see internal/exitmap); anything else passes through unchanged. It is
// the one place the cli decides what a config error exits with.
func configFail(err error, c exitmap.Class) error {
	_, out := translate(err, exitmap.Options{Classes: c})
	return out
}

// translate is the cli's one entry to exitmap.Translate: the failure data a
// refusal carries and the error to return under o.
func translate(err error, o exitmap.Options) (data any, out error) {
	return exitmap.Translate(err, o)
}

// translateAs is translate reduced to the *Error out holds, found through
// errors.As because Translate returns an already-coded error by identity (a
// wrapper around an *Error, or a read-only demotion), never necessarily an
// *Error itself. Nil when out carries none.
func translateAs(err error, o exitmap.Options) *Error {
	_, out := translate(err, o)
	var e *Error
	if errors.As(out, &e) {
		return e
	}
	return nil
}

// asError maps any error to an *Error: lock timeouts become retry, an unreadable state file is unavailable
// (both through exitmap), and anything unclassified is an internal error.
func asError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if e := translateAs(err, exitmap.Options{Classes: exitmap.Lock | exitmap.Unreadable}); e != nil {
		return e
	}
	return &Error{Exit: ExitInternal, Message: err.Error(), Hint: "this is a bug in rota; please report it"}
}

// unlessClassified is fallback, the class a verb gives its own failures, unless
// err is one asError or interrupted classifies: an interrupt, a busy lock or an
// unreadable user file. Those keep their chain.
func (c *Ctx) unlessClassified(err, fallback error) error {
	if errors.Is(err, context.Canceled) && signalled(c.deps().Signals, c.Context()) {
		return err
	}
	if translateAs(err, exitmap.Options{Classes: exitmap.Lock | exitmap.Unreadable}) != nil {
		return err
	}
	return fallback
}

// Signals is one invocation's signal state. Notify is os/signal's Notify, which
// a test swaps to deliver a signal without signalling the real process group;
// seen is set when a verb's signal context saw SIGINT or SIGTERM, so interrupted
// can tell that cancellation from one rota raised itself. A nil *Signals uses
// the real Notify and has seen nothing.
type Signals struct {
	Notify func(chan<- os.Signal, ...os.Signal)
	seen   atomic.Bool
}

func newSignals() *Signals { return &Signals{Notify: signal.Notify} }

func (s *Signals) notify(c chan<- os.Signal, sig ...os.Signal) {
	if s == nil || s.Notify == nil {
		signal.Notify(c, sig...)
		return
	}
	s.Notify(c, sig...)
}

func (s *Signals) mark() {
	if s != nil {
		s.seen.Store(true)
	}
}

func (s *Signals) wasSeen() bool { return s != nil && s.seen.Load() }

// signalled reports whether SIGINT or SIGTERM can have caused a cancellation:
// the invocation's signal context ended, or a verb-local one saw the signal.
func signalled(s *Signals, ctx context.Context) bool { return ctx.Err() != nil || s.wasSeen() }

// interrupted turns err into the exit-130 error when err is a cancellation
// that SIGINT or SIGTERM caused: ctx is the invocation's signal context, and
// Signals covers the verb-local contexts Ctx.workerContext hands out. Any other
// context.Canceled is unclassified and stays an internal error (exit 70). A
// verb's own *Error keeps its class.
func interrupted(s *Signals, ctx context.Context, err error) error {
	var e *Error
	if err == nil || errors.As(err, &e) || !errors.Is(err, context.Canceled) {
		return err
	}
	if !signalled(s, ctx) {
		return err
	}
	return &Error{Exit: ExitInterrupted, Message: "interrupted"}
}

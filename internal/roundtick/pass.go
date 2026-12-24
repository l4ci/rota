package roundtick

import (
	"context"
	"errors"
	"fmt"
)

// ErrObserveMismatch is a world built in a different mode than Pass.Observe
// asked for. The pass refuses to run it rather than act in the wrong mode.
var ErrObserveMismatch = errors.New("roundtick: the world's observe mode differs from the pass's")

// Pass is one autopilot pass: where its memory lives and how to reach the
// world. Observe is stated once here; the world and the saving both follow it.
type Pass struct {
	// CommonDir and Round locate the stored state of the round.
	CommonDir string
	Round     int
	// Observe runs the pass read-only: nothing is saved and the world is
	// built in observation mode.
	Observe bool
	Config  Config
	// World builds the tick's seams from the state loaded for this pass and
	// the Observe flag.
	World func(st State, observe bool) World
	// Landings is the round's background landing; nil means the pass neither
	// starts nor looks for one.
	Landings *Landings
}

// RunPass loads the round's state, applies it to a fresh Env, runs one tick
// and saves what it left behind, unless it only observes. A failed save is
// warned about, not returned: the tick's work is already done.
func RunPass(ctx context.Context, p Pass) (Result, error) {
	state, err := LoadState(p.CommonDir, p.Round)
	if err != nil {
		return Result{}, err
	}
	w := p.World(state, p.Observe)
	if w.Observing() != p.Observe {
		return Result{}, ErrObserveMismatch
	}
	e := NewEnv(w, p.Config)
	state.Apply(&e)
	e.landings, e.round, e.warn = p.Landings, p.Round, w.Warn
	r, err := Run(ctx, e)
	// A failure after the merge still saves what the merge decided (#4988).
	if err != nil && !r.merged {
		return r, err
	}
	if !p.Observe {
		if err := SaveState(p.CommonDir, p.Round, r); err != nil {
			w.Warn(fmt.Sprintf("autopilot state not saved: %v", err))
		}
	}
	return r, err
}

package worker

import (
	"fmt"
	"math"
	"slices"

	"github.com/l4ci/rota/internal/gotestout"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
)

// trainTimeoutSlowdown requires more than three times the historical median.
// A timeout alone cannot distinguish a regression from machine contention.
const trainTimeoutSlowdown = 3.0

// trainTierMedians uses successful local verification rows for the exact tier
// and ordered command list. Failed/unknown measurements never set the baseline.
// A read error must not turn unavailable history into an absent baseline.
func trainTierMedians(root string, commands map[string][]string) (map[string]float64, error) {
	medians := map[string]float64{}
	entries, err := ledger.Load(root)
	if err != nil {
		return nil, fmt.Errorf("cannot read train timing history: %w", err)
	}
	for tier, cmds := range commands {
		var samples []float64
		for _, e := range entries {
			if e.Kind != ledger.KindVerification {
				continue
			}
			v, err := e.Verification()
			if err != nil || v.Tier != tier || v.WallSeconds == nil || !positiveSeconds(*v.WallSeconds) || len(v.Suites) != len(cmds) || len(cmds) == 0 {
				continue
			}
			good := true
			for i, s := range v.Suites {
				if s.Command != cmds[i] || s.ExitCode == nil || *s.ExitCode != 0 || s.WallSeconds == nil || !positiveSeconds(*s.WallSeconds) {
					good = false
				}
			}
			if good {
				samples = append(samples, *v.WallSeconds)
			}
		}
		if n := len(samples); n > 0 {
			slices.Sort(samples)
			m := samples[n/2]
			if n%2 == 0 {
				m = samples[n/2-1] + (m-samples[n/2-1])/2
			}
			medians[tier] = m
		}
	}
	return medians, nil
}

func positiveSeconds(s float64) bool { return s > 0 && !math.IsNaN(s) && !math.IsInf(s, 0) }

// slowTimeout ends diagnosis before retries or prefix verifies can attribute
// an overloaded run to a member. This is uncertainty, not a cached green run.
func (v *verifyRun) slowTimeout(tier string, failed VerifyResult) bool {
	median := v.medians[tier]
	if failed.CI || failed.Cached || failed.WallSeconds == nil || !positiveSeconds(*failed.WallSeconds) || median <= 0 || *failed.WallSeconds/median <= trainTimeoutSlowdown || len(failed.Failed) == 0 {
		return false
	}
	for _, cmd := range failed.Failed {
		if !gotestout.TimeoutOnly(failed.FailedOutput(cmd)) {
			return false
		}
	}
	v.res.Verdict, v.res.Unreproduced = landing.GateVerifyFailed, true
	v.res.Log = failed.LogPath
	v.res.Err = fmt.Sprintf("TRAIN-FAIL transient — the train fails %s only on timeouts; %.3fs exceeds %.0fx the recorded median %.3fs; possible environment contention, unattributed, no bisect, no culprit, nothing landed\n%s",
		tier, *failed.WallSeconds, trainTimeoutSlowdown, median, failed.detail())
	v.res.Hint = "nobody is blamed: retry the train when machine load settles; a repeated timeout can still be a regression"
	return true
}

package keepstate

import (
	"time"

	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/stamp"
)

// SupervisedHold is the Stop hook's view of keepalive.json: a supervisor is
// live when the file says running and its pid is alive, the test `rota
// keepalive status` applies. The hold is its switchHold when that is still
// ahead of now (D4). A file that does not parse is returned as err with
// supervised false: whether a supervisor runs is unknown, and each caller names
// its policy (the Stop hook fails open for the usage handoff, status refuses,
// the watch guard refuses). It lives in this leaf so the Stop hook and
// keepalive both read it without importing each other.
func SupervisedHold(le roundlease.Env, commonDir string, now time.Time) (supervised bool, until time.Time, err error) {
	ks, found, rerr := ReadState(StatePath(commonDir))
	if rerr != nil {
		return false, time.Time{}, rerr
	}
	if !found || !ks.Running(le) {
		return false, time.Time{}, nil
	}
	if ks.SwitchHold != nil {
		if t, perr := stamp.Parse(ks.SwitchHold.Until); perr == nil && t.After(now) {
			until = t
		}
	}
	return true, until, nil
}

// Hold is `switchHold` in the state file: until then the Stop hook passes on
// usage, so a session with no account to move to works on and D3's
// in-session sleep handles the real limit.
type Hold struct {
	Until  string `json:"until"`
	Window string `json:"window"`
}

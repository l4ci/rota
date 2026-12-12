package round

import (
	"context"
	"strings"

	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/strutil"
)

// GateStanding is a slot's last gate verdict on record against its PR's head.
type GateStanding struct {
	Verdict string // the last gate verdict, "" when none is on record
	SHA     string // the head that verdict judged, "" when the row did not record one
	Head    string // the PR branch's head now, "" when unreadable
	Failed  bool   // the verdict is a refusal for a defect (landing.GateVerdictFailed)
}

// Newer says the head moved after the verdict: the verdict judged an older head.
func (g GateStanding) Newer() bool {
	return g.Verdict != "" && g.SHA != "" && g.Head != "" && !strutil.SameSHA(g.SHA, g.Head)
}

// Stale says the failed verdict still stands: same head, nothing pushed since.
func (g GateStanding) Stale() bool {
	return g.Failed && g.SHA != "" && g.Head != "" && strutil.SameSHA(g.SHA, g.Head)
}

// Short is a sha cut to seven characters.
func Short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// StandingOf reads the newest gate row of slot's PR that recorded a head.
// A train member row has no head and is skipped.
func StandingOf(entries []ledger.Entry, slot, pr, head string) GateStanding {
	st := GateStanding{Head: head}
	for i := len(entries) - 1; i >= 0; i-- {
		en := entries[i]
		if en.Kind != ledger.KindGate || en.Slot != slot || en.GateSHA() == "" || !samePR(en.PR, pr) {
			continue
		}
		st.Verdict, st.SHA, st.Failed = en.Verdict(), en.GateSHA(), landing.GateVerdictFailed(en.Verdict())
		return st
	}
	return st
}

// LastGateFailed reports the newest gate row of the ledger (any slot) and
// whether it was a refusal for a defect.
func LastGateFailed(entries []ledger.Entry) (ledger.Entry, bool) {
	for i := len(entries) - 1; i >= 0; i-- {
		en := entries[i]
		if en.Kind != ledger.KindGate || en.Verdict() == "" {
			continue
		}
		return en, landing.GateVerdictFailed(en.Verdict())
	}
	return ledger.Entry{}, false
}

// Standing is StandingOf with the head of branch read from git.
func (e Env) Standing(ctx context.Context, root string, entries []ledger.Entry, slot, pr, branch string) GateStanding {
	head := ""
	if branch != "" {
		if res, err := e.Git(ctx, root, "rev-parse", "--verify", "--quiet", branch+"^{commit}"); err == nil && res.ExitCode == 0 {
			head = strings.TrimSpace(res.Stdout)
		}
	}
	return StandingOf(entries, slot, pr, head)
}

// samePR compares two PR references (`#9` or a pull URL) by number; a missing
// side matches.
func samePR(a, b string) bool {
	if a == "" || b == "" {
		return true
	}
	num := func(s string) string { return s[strings.LastIndexAny(s, "#/")+1:] }
	return num(a) == num(b)
}

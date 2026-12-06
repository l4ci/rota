package limits

import (
	"errors"
	"fmt"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/tracker"
)

// Notice is one stop or give-up to raise.
type Notice struct {
	Issue tracker.IssueKey // orchestrator.escalateIssue, empty means unset
	Title string
	Body  string // the escalation comment
	Short string // the host notification's body, used when Issue is unset
}

// Raise posts n on its issue thread, or raises the host notification when no
// issue is set. send and notify may be nil. It returns the escalation id, ""
// when none was recorded; every failure is a warning.
func Raise(n Notice, send func(issue tracker.IssueKey, title, body string) (string, []string, error), notify func(title, body string)) (id string, warnings []string) {
	if n.Issue == "" {
		if notify != nil {
			notify(n.Title, n.Short)
		}
		return "", []string{"no escalation comment: orchestrator.escalateIssue is unset, so only a host notification was raised"}
	}
	if send == nil {
		return "", []string{"no escalation comment: no escalation channel"}
	}
	id, warnings, err := send(n.Issue, n.Title, n.Body)
	if err != nil {
		return "", append(warnings, fmt.Sprintf("escalation on %s not sent: %v", n.Issue.Ref(), err))
	}
	return id, warnings
}

// EscalateIssue reads orchestrator.escalateIssue from a merged config; empty
// means unset. An out-of-range or ill-formed value is a BadValueError.
func EscalateIssue(cfg any) (tracker.IssueKey, error) {
	bad := func(err error) error {
		return &BadValueError{Key: "orchestrator.escalateIssue", Hint: "run: rota config set orchestrator.escalateIssue 0 (unset), or an issue number or key", Err: err}
	}
	raw, err := config.EscalateIssue(cfg)
	if errors.Is(err, config.ErrUnknownKey) {
		return "", err // rota's mistake, not a stored value
	}
	if err != nil {
		return "", bad(err)
	}
	if raw == "" {
		return "", nil
	}
	k, ok := tracker.ParseKey(raw)
	if !ok {
		return "", bad(fmt.Errorf("orchestrator.escalateIssue must be an issue number or a key like PROJ-123 (got %q)", raw))
	}
	return k, nil
}

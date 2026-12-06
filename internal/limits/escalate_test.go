package limits

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/tracker"
)

func TestRaise(t *testing.T) {
	sends := func(id string, warns []string, err error) func(tracker.IssueKey, string, string) (string, []string, error) {
		return func(tracker.IssueKey, string, string) (string, []string, error) { return id, warns, err }
	}
	for name, c := range map[string]struct {
		issue    tracker.IssueKey
		send     func(tracker.IssueKey, string, string) (string, []string, error)
		id       string
		warnings []string
		notified []string
	}{
		"unset": {send: sends("e1", nil, nil), notified: []string{"title|short"},
			warnings: []string{"no escalation comment: orchestrator.escalateIssue is unset, so only a host notification was raised"}},
		"no channel": {issue: "7", warnings: []string{"no escalation comment: no escalation channel"}},
		"sent":       {issue: "7", send: sends("e1", []string{"w"}, nil), id: "e1", warnings: []string{"w"}},
		"send error": {issue: "7", send: sends("e1", []string{"w"}, errors.New("boom")),
			warnings: []string{"w", "escalation on #7 not sent: boom"}},
	} {
		var notified []string
		id, warnings := Raise(Notice{Issue: c.issue, Title: "title", Body: "body", Short: "short"}, c.send,
			func(title, body string) { notified = append(notified, title+"|"+body) })
		if id != c.id || !reflect.DeepEqual(warnings, c.warnings) || !reflect.DeepEqual(notified, c.notified) {
			t.Errorf("%s: id %q warnings %q notified %q", name, id, warnings, notified)
		}
	}
	if _, warnings := Raise(Notice{}, nil, nil); len(warnings) != 1 {
		t.Errorf("nil notify: %q", warnings)
	}
}

func TestEscalateIssue(t *testing.T) {
	for body, want := range map[string]tracker.IssueKey{
		`{}`: "", `{"orchestrator":{"escalateIssue":0}}`: "",
		`{"orchestrator":{"escalateIssue":9}}`: "9", `{"orchestrator":{"escalateIssue":"PROJ-12"}}`: "PROJ-12",
	} {
		cfg, err := jsonx.Decode([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := EscalateIssue(cfg); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", body, got, err, want)
		}
	}
	cfg, err := jsonx.Decode([]byte(`{"orchestrator":{"escalateIssue":"nope"}}`))
	if err != nil {
		t.Fatal(err)
	}
	const want = `orchestrator.escalateIssue must be an issue number or a key like PROJ-123 (got "nope")`
	if _, err := EscalateIssue(cfg); err == nil || err.Error() != want {
		t.Errorf("bad key: %v", err)
	}
}

// A key the schema does not know is rota's mistake, not a bad stored value
// (#4838).
func TestEscalateIssueSchemaErrorIsNotABadValue(t *testing.T) {
	saved := config.Keys
	t.Cleanup(func() { config.Keys = saved })
	config.Keys = slices.DeleteFunc(slices.Clone(saved), func(k config.Key) bool { return k.Name == "orchestrator.escalateIssue" })
	_, err := EscalateIssue(nil)
	var bad *BadValueError
	if !errors.Is(err, config.ErrUnknownKey) || errors.As(err, &bad) {
		t.Fatalf("err = %#v, want a bare ErrUnknownKey", err)
	}
}

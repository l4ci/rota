package limits

import (
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/tracker"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/config"
)

// Modes of limits.mode.
const (
	ModeSwitch = "switch"
	ModeSleep  = "sleep"
)

// ErrBadMode is a stored limits.mode that is not a mode. The user wrote it, so
// the CLI reports it as theirs to fix, not as a rota bug.
var ErrBadMode = errors.New("limits.mode must be switch or sleep")

// BadValueError is a stored value its key cannot hold. As with ErrBadMode the
// user wrote it. Hint is the command that repairs Key.
type BadValueError struct {
	Key, Hint string
	Err       error
}

func (e *BadValueError) Error() string { return e.Err.Error() }
func (e *BadValueError) Unwrap() error { return e.Err }

// BadPrompt is the BadValueError of a prompt key that is not a non-empty string.
func BadPrompt(key string, got any) error {
	return &BadValueError{Key: key, Hint: "run: rota config set " + key + ` "<text>"`,
		Err: fmt.Errorf("%s must be a non-empty string (got %v)", key, got)}
}

// PromptSetting reads a prompt key and refuses one that is not a non-empty
// string.
func PromptSetting(cfg any, key string) (string, error) {
	v, err := config.Value(cfg, key)
	if err != nil {
		return "", err
	}
	p, ok := v.(string)
	if !ok || strings.TrimSpace(p) == "" {
		return "", BadPrompt(key, v)
	}
	return p, nil
}

// DefaultMargin is how long past a reset time a resume waits, and
// DefaultMaxResumes how many resumes one session gets before the failure
// escalates.
const (
	DefaultMargin     = 60 * time.Second
	DefaultMaxResumes = 3
)

// Settings are the limits.* keys plus the issue the failure escalates on.
type Settings struct {
	Mode          string           // limits.mode
	Margin        time.Duration    // DefaultMargin
	Fallback      time.Duration    // config.FallbackSleepSeconds
	MaxResumes    int              // DefaultMaxResumes
	Prompt        string           // limits.resumePrompt
	EscalateIssue tracker.IssueKey // orchestrator.escalateIssue (D2), empty means unset
}

// LoadSettings reads and validates the keys from a merged config. A bad mode
// wraps ErrBadMode and a bad prompt or escalation issue is a BadValueError
// (both exit 5); any other error is the message of exit 70.
func LoadSettings(cfg any) (Settings, error) {
	var s Settings
	v, err := config.Value(cfg, "limits.mode")
	if err != nil {
		return s, err
	}
	mode, _ := v.(string)
	if mode != ModeSwitch && mode != ModeSleep {
		return s, fmt.Errorf("%w (got %v)", ErrBadMode, v)
	}
	s.Mode = mode
	s.Margin, s.Fallback, s.MaxResumes = DefaultMargin, config.FallbackSleepSeconds*time.Second, DefaultMaxResumes
	if s.EscalateIssue, err = EscalateIssue(cfg); err != nil {
		return s, err
	}
	if s.Prompt, err = PromptSetting(cfg, "limits.resumePrompt"); err != nil {
		return s, err
	}
	return s, nil
}

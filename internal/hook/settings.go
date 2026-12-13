package hook

import "github.com/l4ci/rota/internal/config"

// Settings are the orchestrator.* config keys (the contract's Config section).
type Settings struct {
	Threshold      int // handoffThreshold, percent 1..100
	StateMaxAge    int // StateMaxAgeSeconds
	HandoffMaxAge  int // config.HandoffMaxAgeSeconds
	HandoffMaxBlks int // HandoffMaxBlocks

	SwitchOnUsage  bool   // switchOnUsage (D4, #206)
	UsageThreshold int    // usageThreshold, percent 1..100
	ContextGuard   string // contextGuard: block (default) or off
}

// StateMaxAgeSeconds is how old the statusline state file may be and still
// count as current.
const StateMaxAgeSeconds = 120

// HandoffMaxBlocks is how many times the Stop hook blocks a stop to ask for a
// handoff before it lets the session end.
const HandoffMaxBlocks = 2

// LoadContextSettings validates only the settings used by the context guard.
func LoadContextSettings(cfg any) (Settings, error) {
	s := Settings{StateMaxAge: StateMaxAgeSeconds, HandoffMaxAge: config.HandoffMaxAgeSeconds, HandoffMaxBlks: HandoffMaxBlocks}
	var err error
	s.Threshold, err = config.Int(cfg, "orchestrator.handoffThreshold", 1, 100)
	return s, err
}

// LoadSettings validates the orchestrator handoff's context and usage settings.
// A caller fails open for that rule on error, leaving unrelated rules available.
func LoadSettings(cfg any) (Settings, error) {
	s, err := LoadContextSettings(cfg)
	if err != nil {
		return s, err
	}
	s.ContextGuard = config.String(cfg, "orchestrator.contextGuard")
	if err := config.CheckEnum("orchestrator.contextGuard", s.ContextGuard); err != nil {
		return s, err
	}
	if s.SwitchOnUsage, err = config.SwitchOnUsage(cfg); err != nil {
		return s, err
	}
	if s.SwitchOnUsage {
		// An unused usage threshold cannot disable context handoff.
		s.UsageThreshold, err = config.UsageThreshold(cfg)
	}
	return s, err
}

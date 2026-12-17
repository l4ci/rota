package usagelimit

import (
	"encoding/json"
	"time"
)

// Window names in the session state rateLimits blob.
const (
	WindowFiveHour = "five_hour"
	WindowSevenDay = "seven_day"
)

// Window is a reported usage percentage and its optional reset time.
type Window struct {
	Name     string
	Used     float64
	ResetsAt *time.Time
}

// DecodeWindows reads the session state's rateLimits blob. Only windows with
// a usage reading are returned, five_hour first so callers can keep that tie.
// Malformed input has no readings; resets_at is truncated to epoch seconds.
func DecodeWindows(raw json.RawMessage) []Window {
	type wireWindow struct {
		Used   *float64 `json:"used_percentage"`
		Resets *float64 `json:"resets_at"`
	}
	var rl struct {
		Five  *wireWindow `json:"five_hour"`
		Seven *wireWindow `json:"seven_day"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &rl) != nil {
		return nil
	}
	var windows []Window
	for _, c := range []struct {
		name string
		w    *wireWindow
	}{{WindowFiveHour, rl.Five}, {WindowSevenDay, rl.Seven}} {
		if c.w == nil || c.w.Used == nil {
			continue
		}
		w := Window{Name: c.name, Used: *c.w.Used}
		if c.w.Resets != nil {
			at := time.Unix(int64(*c.w.Resets), 0).UTC()
			w.ResetsAt = &at
		}
		windows = append(windows, w)
	}
	return windows
}

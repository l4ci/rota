package worker

import "testing"

func TestRouteBaseRemembersAndRestoresTheRegisteredBase(t *testing.T) {
	s := NewSlot("ben", "park/ben", "/wt", "main", "")
	s.RouteBase("milestone/M01")
	if s.Base() != "milestone/M01" {
		t.Fatalf("base = %q", s.Base())
	}
	s.RouteBase("milestone/M02") // re-routed: the home base must survive
	s.RouteBase("")
	if s.Base() != "main" {
		t.Errorf("base after restore = %q, want main", s.Base())
	}
	s.RouteBase("") // nothing routed: nothing changes
	if s.Base() != "main" {
		t.Errorf("base = %q", s.Base())
	}
}

// Registering a slot again moves only its home: the route and the tag belong
// to the issue it holds.
func TestReregisterKeepsTheRouteAndMovesTheHome(t *testing.T) {
	s := NewSlot("ben", "ben/12-x", "/wt", "main", "")
	s.RouteBase("milestone/M01")
	s.SetRoutedTag("M01")
	s.Reregister("ben/12-x", "/wt", "dev", "")
	if tag, ok := s.RoutedTag(); s.Base() != "milestone/M01" || s.HomeBase() != "dev" || !ok || tag != "M01" {
		t.Fatalf("base %q, home %q, tag %q %v; want milestone/M01, dev, M01", s.Base(), s.HomeBase(), tag, ok)
	}
	s.RouteBase("")
	if s.Base() != "dev" {
		t.Errorf("home = %q, want dev", s.Base())
	}
	s.Reregister("ben/12-x", "/wt", "main", "")
	if s.Base() != "main" || s.HomeBase() != "" {
		t.Errorf("unrouted: base %q, home %q, want main and none", s.Base(), s.HomeBase())
	}
}

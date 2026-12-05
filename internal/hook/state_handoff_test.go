package hook

import (
	"encoding/json"
	"testing"
)

func TestStateReadsHandoffBudgetsOnlyFromRoleRecords(t *testing.T) {
	var st State
	if err := json.Unmarshal([]byte(`{"handoffBlocks":2,"blockedAt":"2026-10-03T11:59:59Z","handoffFailed":true,"guardHandoff":{"handoffBlocks":1}}`), &st); err != nil {
		t.Fatal(err)
	}
	if st.OrchestratorHandoff != (HandoffState{}) || st.GuardHandoff != (HandoffState{HandoffBlocks: 1}) {
		t.Fatalf("top-level counters seeded a role budget: %+v", st)
	}
}

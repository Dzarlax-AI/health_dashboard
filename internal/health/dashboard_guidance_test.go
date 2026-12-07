package health

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestDashboardTodayGuidanceUpdatedAtJSONPresence(t *testing.T) {
	withoutTimestamp, err := json.Marshal(DashboardTodayGuidance{Action: "moderate"})
	if err != nil {
		t.Fatalf("marshal guidance without timestamp: %v", err)
	}
	if strings.Contains(string(withoutTimestamp), "updated_at") {
		t.Fatalf("missing timestamp was serialized: %s", withoutTimestamp)
	}

	zero := time.Time{}
	withExplicitZero, err := json.Marshal(DashboardTodayGuidance{Action: "moderate", UpdatedAt: &zero})
	if err != nil {
		t.Fatalf("marshal guidance with explicit zero timestamp: %v", err)
	}
	if !strings.Contains(string(withExplicitZero), `"updated_at":"0001-01-01T00:00:00Z"`) {
		t.Fatalf("explicit zero timestamp was not preserved: %s", withExplicitZero)
	}
}

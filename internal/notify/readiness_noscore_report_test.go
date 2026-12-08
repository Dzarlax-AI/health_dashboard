package notify

import (
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

// Formula 4: a day without a readiness score and no scored day in the history
// gives no readiness line in the evening report, never "0 of 100".
func TestEveningNoScoreWithoutLatestHasNoReadinessLine(t *testing.T) {
	today := time.Now().UTC().Format("2006-01-02")
	b := &health.BriefingResponse{Date: today, ReadinessCapReason: health.ReadinessStatusInsufficientComponents}
	got := formatEvening(b, &storage.DashboardResponse{}, "en", time.UTC, freshness{})
	if strings.Contains(got, "0 of 100") {
		t.Fatalf("evening report shows a measured zero:\n%s", got)
	}
	old := time.Now().UTC().AddDate(0, 0, -3).Format("2006-01-02")
	b.ReadinessLatest = &health.DatedValue{Value: 77, Date: old}
	if got := formatEvening(b, &storage.DashboardResponse{}, "en", time.UTC, freshness{}); !strings.Contains(got, "77 of 100") {
		t.Fatalf("evening report misses the dated latest score:\n%s", got)
	}
	// The history reader may score the same day the morning reader could not.
	b.ReadinessLatest = &health.DatedValue{Value: 64, Date: today}
	if got := formatEvening(b, &storage.DashboardResponse{}, "en", time.UTC, freshness{}); !strings.Contains(got, "64 of 100") {
		t.Fatalf("evening report drops a same-day history score:\n%s", got)
	}
}

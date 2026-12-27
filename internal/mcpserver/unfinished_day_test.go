package mcpserver

import (
	"testing"
	"time"

	"health-receiver/internal/storage"
)

// The dates of the workout tools are days of the profile's time zone, also on the
// days the clocks change.
func TestDateRangeUsesProfileDays(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ day, from, next string }{
		{"2026-03-29", "2026-03-28T23:00:00Z", "2026-03-29T22:00:00Z"},
		{"2026-10-25", "2026-10-24T22:00:00Z", "2026-10-25T23:00:00Z"},
		{"2026-07-10", "2026-07-09T22:00:00Z", "2026-07-10T22:00:00Z"},
	} {
		from, to, err := dateRange(tc.day, tc.day, zone)
		if err != nil {
			t.Fatal(err)
		}
		if got := from.UTC().Format(time.RFC3339); got != tc.from {
			t.Errorf("%s: from %s, want %s", tc.day, got, tc.from)
		}
		if got := to.Add(time.Microsecond).UTC().Format(time.RFC3339); got != tc.next {
			t.Errorf("%s: ends at %s, want %s", tc.day, got, tc.next)
		}
		if to.Format(time.DateOnly) != tc.day {
			t.Errorf("%s: echoes %s", tc.day, to.Format(time.DateOnly))
		}
	}
}

func TestUnfinishedDayLeavesRecordsAndComparisons(t *testing.T) {
	points := []storage.DataPoint{{Date: "2026-05-01", Qty: 8000}, {Date: "2026-05-02", Qty: 300}}
	finished, today := storage.SplitUnfinishedDay(points, "2026-05-02")
	if len(finished) != 1 || today == nil || today.Qty != 300 {
		t.Fatalf("split: %+v %+v", finished, today)
	}
	rec := storage.MCPRecord{MaxValue: 8000, MaxDate: "2026-05-01", MinValue: 8000, MinDate: "2026-05-01"}
	if got := withUnfinishedMax(rec, today); got != rec {
		t.Fatalf("a small running total changed the record: %+v", got)
	}
	if got := withUnfinishedMax(rec, &storage.DataPoint{Date: "2026-05-02", Qty: 9000}); got.MaxValue != 9000 || got.MaxDate != "2026-05-02" || got.MinValue != 8000 {
		t.Fatalf("a maximum reached today: %+v", got)
	}

	value := 8000.0
	out := buildPeriodCompare("step_count", "SUM", "2026-04-24", "2026-04-24", "2026-05-01", "2026-05-02",
		storage.MCPPeriodValues{Value: &value, DataPoints: 1, DaysWithData: 1, AvgPerDay: &value},
		storage.MCPPeriodValues{Value: &value, DataPoints: 1, DaysWithData: 1, AvgPerDay: &value}, nil)
	excludeUnfinishedDay(out, "2026-05-02")
	a, b := out["period_a"].(periodStats), out["period_b"].(periodStats)
	if a.ExcludedDay != "" || b.ExcludedDay != "2026-05-02" || b.DaysInPeriod != 1 || b.Coverage == nil || *b.Coverage != 1 {
		t.Fatalf("periods: %+v %+v", a, b)
	}
}

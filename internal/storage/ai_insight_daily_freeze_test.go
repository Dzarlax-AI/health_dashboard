package storage

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func TestAIInsightSlotFrozenDecision(t *testing.T) {
	day := func(hour int) time.Time { return time.Date(2026, 12, 6, hour, 30, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name     string
		now      time.Time
		lastGood string
		want     bool
	}{
		{name: "morning keeps regenerating", now: day(9), lastGood: "2026-12-06", want: false},
		{name: "afternoon keeps today's insight", now: day(12), lastGood: "2026-12-06", want: true},
		{name: "evening keeps today's insight", now: day(22), lastGood: "2026-12-06", want: true},
		{name: "no success today still generates", now: day(15), lastGood: "2026-12-05", want: false},
		{name: "never succeeded still generates", now: day(15), lastGood: "", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := aiInsightSlotFrozen(tc.now, "2026-12-06", tc.lastGood); got != tc.want {
				t.Fatalf("frozen = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAIInsightSlotFrozenForDayReadsTodaysAcceptedInsight(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.EnsureDailyInsightNarrativeSlotsTableContext(ctx); err != nil {
		t.Fatal(err)
	}
	loc := db.reportTZLocation()
	morning := time.Date(2026, 12, 6, 9, 0, 0, 0, loc)
	afternoon := time.Date(2026, 12, 6, 14, 0, 0, 0, loc)
	now := morning
	previousNow := db.dailyInsightNowFn
	db.dailyInsightNowFn = func() time.Time { return now }
	// The DB instance is shared across integration tests.
	defer func() { db.dailyInsightNowFn = previousNow }()
	const date = "2026-12-06"

	if db.AIInsightSlotFrozenForDay(date, "en", "sleep") {
		t.Fatal("slot frozen without any accepted insight")
	}
	if err := db.UpsertDailyInsightNarrativeSlot(ctx, DailyInsightNarrativeSlot{Date: date, Lang: "en", Slot: "sleep", MaterialInputHash: "morning", ProviderFingerprint: "provider"}); err != nil {
		t.Fatal(err)
	}
	lease, err := db.ClaimDailyInsightNarrativeSlotGeneration(ctx, date, "en", "sleep", "morning", "provider", morning)
	if err != nil || lease == "" {
		t.Fatalf("lease=%q err=%v", lease, err)
	}
	payload, _ := json.Marshal(health.AIInsightSlotResponse{Version: health.AIInsightVersion, Locale: "en", Slot: "sleep",
		Insight: &health.AIInsightSection{Text: "Morning insight", FactIDs: []string{"sleep_current"}}})
	if saved, err := db.SaveDailyInsightNarrativeSlot(ctx, date, "en", "sleep", "morning", "provider", lease, payload); err != nil || !saved {
		t.Fatalf("save=%v err=%v", saved, err)
	}
	if db.AIInsightSlotFrozenForDay(date, "en", "sleep") {
		t.Fatal("slot frozen before the morning cutoff")
	}
	now = afternoon
	if !db.AIInsightSlotFrozenForDay(date, "en", "sleep") {
		t.Fatal("afternoon did not keep today's accepted insight")
	}
	if db.AIInsightSlotFrozenForDay(date, "en", "recovery") {
		t.Fatal("another slot without a success today was frozen")
	}
	now = time.Date(2026, 12, 7, 14, 0, 0, 0, loc)
	if db.AIInsightSlotFrozenForDay("2026-12-07", "en", "sleep") {
		t.Fatal("yesterday's insight froze a new day")
	}
}

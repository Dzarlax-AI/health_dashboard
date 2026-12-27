package storage

import (
	"context"
	"errors"
	"health-receiver/internal/ai"
	"health-receiver/internal/health"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkoutIntervalLabels(t *testing.T) {
	if workoutLabels["High Intensity Interval Training"] != workoutLabels["HIIT"] || workoutLabels["HIIT"][0] == "" {
		t.Fatal("XML and live interval training must use the same labels")
	}
}

func TestWorkoutStorySignals(t *testing.T) {
	a, b := &DB{}, &DB{}
	a.NotifyInsightUpdate()
	a.NotifyInsightUpdate()
	if len(a.InsightUpdates()) != 1 || len(b.InsightUpdates()) != 0 {
		t.Fatal("expected one tenant-local wake")
	}
}

func TestWorkoutStoryContext(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "Europe/Belgrade"}); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`delete from workouts`)
	exec(`insert into workouts(external_id,name,start_time,end_time,duration_sec)
 select i::text,'Tennis',ts,ts+interval '1 hour',case when i=0 then 3600 else 2700 end
 from (select i,'2026-12-11 23:15+00'::timestamptz-i*interval '1 day' ts from generate_series(-3,3) i) x where i not in (-1,-2)`)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	read := func() *health.DailyInsightNarrativeFact {
		t.Helper()
		f, err := db.recentWorkout(ctx, "2026-12-14", "ru", now)
		if err != nil || f == nil {
			t.Fatalf("read: %v", err)
		}
		return f
	}
	f := read()
	if !strings.Contains(f.EditorSummary, "длилась дольше, чем в среднем за три предыдущие игры") || !strings.Contains(f.Statement, "Позавчера · Теннис · 60 мин") || !strings.Contains(f.Statement, "45 мин") || strings.Contains(f.Statement, "пульс") {
		t.Fatal(f.Statement)
	}
	hash := func() string {
		in, ok := health.BuildAIInsightInput(&health.DailyInsightSnapshot{Date: "2026-12-14", Primary: health.DailyInsight{State: "insufficient_data"}, RecentWorkout: read()}, "ru", "overall", nil)
		if !ok {
			t.Fatal("partial day")
		}
		return health.AIInsightInputHash(in)
	}
	h := hash()
	exec(`update workouts set received_at=now() where external_id='0'`)
	if hash() != h {
		t.Fatal("repeat upload")
	}
	exec(`update workouts set avg_hr_bpm=124 where external_id='0'`)
	if hash() == h || !strings.Contains(read().Statement, "124 уд/мин") {
		t.Fatal("missing late pulse")
	}
	exec(`insert into workouts(external_id,name,start_time,end_time,duration_sec) values('other','private label','2026-12-12 12:00+00','2026-12-12 13:00+00',3600)`)
	f = read()
	if strings.Contains(f.Statement, "private") || !strings.Contains(f.Window, "sessions_on_day=2") {
		t.Fatal("unsafe label or count")
	}
}

func TestWorkoutStoryFastPath(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	if err := db.SaveSettings(map[string]string{"today_insights_b1_preview_enabled": "true", "timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	cfg := AIConfig{Provider: testNarrativeSlotProviderID, Providers: map[string]AIProviderSettings{testNarrativeSlotProviderID: {APIKey: "synthetic-only"}}}
	var calls atomic.Int32
	setTestNarrativeSlotGenerate(t, func(context.Context, ai.ProviderConfig, ai.GenerationRequest) (ai.GenerationResult, error) {
		calls.Add(1)
		return ai.GenerationResult{}, errors.New("synthetic failure")
	})
	snap := &health.DailyInsightSnapshot{Date: db.Today(), Primary: health.DailyInsight{State: "insight"}, RecentWorkout: &health.DailyInsightNarrativeFact{ID: "recent_workout", Fresh: true, Statement: "Tennis today."}}
	for range 2 {
		if err := db.ScheduleSnapshotAIInsights(context.Background(), snap, cfg, "en", "workout"); err != nil {
			t.Fatal(err)
		}
	}
	waitForNarrativeProviderCalls(t, &calls, 1)
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		entries, err := db.GetDailyInsightNarrativeSlots(snap.Date, "en")
		if err != nil {
			t.Fatal(err)
		}
		if entries["overall"].GenerationState == DailyInsightStateFailed && calls.Load() == 1 {
			return
		}
	}
	t.Fatal("expected single immediate attempt and backoff")
}

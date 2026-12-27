package storage

import (
	"context"
	"health-receiver/internal/ai"
	"strings"
	"testing"
	"time"
)

func TestActivityWorkoutsReviewedSession(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	enableTestJournal(t, db)
	ctx := context.Background()
	now := time.Date(2026, 1, 9, 15, 0, 0, 0, time.UTC)
	oldClock := db.dailyInsightNowFn
	defer func() { db.dailyInsightNowFn = oldClock }()
	db.dailyInsightNowFn = func() time.Time { return now }
	if err := db.SaveSettings(map[string]string{"today_insights_b1_preview_enabled": "true", "timezone": "UTC"}); err != nil {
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
 select 'private-'||i,'Tennis',ts,ts+interval '1 hour',case when i=0 then 3600 else 2700 end
 from (select i,'2026-01-09 11:00+00'::timestamptz-i*interval '4 days' ts from generate_series(-1,3)i)x`)
	exec(`update workouts set hr_z1_sec=50,hr_z2_sec=25,hr_z3_sec=0,hr_z4_sec=0,hr_z5_sec=0 where external_id='private-0'`)
	cfg := AIConfig{Provider: testNarrativeSlotProviderID, Providers: map[string]AIProviderSettings{testNarrativeSlotProviderID: {APIKey: "test"}}}
	calls := 0
	setTestNarrativeSlotGenerate(t, func(context.Context, ai.ProviderConfig, ai.GenerationRequest) (ai.GenerationResult, error) {
		calls++
		return ai.GenerationResult{Text: `{"text":"This tennis session was clearly longer than usual."}`}, nil
	})
	read := func() string {
		t.Helper()
		feed, e := db.ActivityWorkouts(ctx, "en", 7, now, cfg)
		if e != nil || len(feed.Sessions) < 1 {
			t.Fatalf("feed %v %v", feed, e)
		}
		w := feed.Sessions[0]
		if len(w.ID) != 64 || !strings.Contains(w.Comparison, "45 min") || len(w.Zones) != 5 || w.Time != "11:00" {
			t.Fatalf("card %+v", w)
		}
		return w.Analysis
	}
	if read() != "" || calls != 0 {
		t.Fatal("read triggered generation")
	}
	for range 2 {
		if err := db.RefreshWorkoutAnalysis(ctx, cfg, "en"); err != nil {
			t.Fatal(err, calls)
		}
	}
	if read() == "" || calls != 1 {
		t.Fatal("missing review or repeated generation", calls)
	}
	// Dense readings that arrive later change what the note can tell; more of the
	// same do not.
	exec(`update workouts set avg_hr_bpm=120 where external_id='private-0'`)
	refresh := func(want int, what string) {
		t.Helper()
		for range 2 {
			if err := db.RefreshWorkoutAnalysis(ctx, cfg, "en"); err != nil {
				t.Fatal(what, err)
			}
		}
		if read() == "" || calls != want {
			t.Fatal(what, calls)
		}
	}
	refresh(2, "pulse of the workout")
	record, err := db.InsertRaw(Record{Payload: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	readings := func(second int) {
		t.Helper()
		var batch []MetricPoint
		for m := range 64 {
			hr := 120.0
			if m >= 50 && m < 53 {
				hr = 165
			}
			for i := range 2 {
				batch = append(batch, MetricPoint{MetricName: "heart_rate", Units: "count/min", Source: "Apple Watch", Qty: hr,
					Date: time.Date(2026, 1, 9, 11, m, second+30*i, 0, time.UTC).Format("2006-01-02 15:04:05 -0700")})
			}
		}
		if err := db.InsertPoints(record, batch); err != nil {
			t.Fatal(err)
		}
	}
	readings(0)
	refresh(3, "late readings")
	readings(10)
	refresh(3, "more of the same")
	page, err := db.InsightJournal(ctx, "owner", InsightJournalQuery{Slot: "workout"})
	if err != nil || len(page.Items) != 3 || page.Items[0].Outcome != "saved" || len(page.Items[0].WorkoutID) != 64 {
		t.Fatal("expected one workout attempt", err)
	}
	if got := db.WorkoutAnalysisLocales("ru", now); len(got) != 2 || got[1] != "en" {
		t.Fatal(got)
	}
	now = now.AddDate(0, 0, 6)
	exec(`delete from workouts where external_id='private--1'`)
	exec(`update workouts set avg_hr_bpm=111 where external_id='private-0'`)
	if read() != "" {
		t.Fatal("late metrics must invalidate previous review")
	}
	if err := db.RefreshWorkoutAnalysis(ctx, cfg, "en"); err != nil || read() == "" || calls != 4 {
		t.Fatal("late session review", err, calls)
	}
	exec(`update workouts set received_at='2026-01-15 14:59+00' where external_id='private-1'`)
	exec(`insert into workouts(external_id,name,start_time,end_time,duration_sec) values('week-before','Tennis','2025-12-29 11:00+00','2025-12-29 11:45+00',2700)`)
	// A diagnostic outage must not lose a workout.
	exec("ALTER TABLE ai_insight_attempts RENAME TO unavailable_attempts")
	defer exec("ALTER TABLE unavailable_attempts RENAME TO ai_insight_attempts")
	before := journalWriteFailures.Load()
	// The imported week also joins the usual of the newer session, so its note is
	// written again; one note per pass.
	for range 2 {
		if err := db.RefreshWorkoutAnalysis(ctx, cfg, "en"); err != nil {
			t.Fatal("late import", err, calls)
		}
	}
	if calls != 6 {
		t.Fatal("late import", calls)
	}
	var stored int
	if err := db.pool.QueryRow(ctx, "SELECT count(*) FROM ai_briefing_blocks WHERE block LIKE 'WORKOUT:%' AND text<>''").Scan(&stored); err != nil || stored != 2 || journalWriteFailures.Load() == before {
		t.Fatal("journal outage affected workout publication", stored, err)
	}
}

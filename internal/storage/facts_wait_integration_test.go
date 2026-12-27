package storage

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"health-receiver/internal/ai"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) count(s string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Count(b.b.String(), s)
}

// Before waking the texts of the day wait. The wait is told once and as a wait, ticks
// do not repeat it, new data or its time (the end of the night, else noon) ends it, and a failure of AI stays a failure.
func TestTextsWaitForTheFactsOfTheDay(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{SettingTodayInsightsB1PreviewEnabled: "true", "timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	defer overrideTestDailyInsightDebounce(t, db, time.Millisecond)()
	var clock atomic.Value
	set := func(hour, minute int) { clock.Store(time.Date(2026, 6, 30, hour, minute, 0, 0, time.UTC)) }
	set(9, 40)
	previousNow := db.dailyInsightNowFn
	db.dailyInsightNowFn = func() time.Time { return clock.Load().(time.Time) }
	defer func() { db.dailyInsightNowFn = previousNow }()
	logged := &syncBuffer{}
	previousLog := log.Writer()
	log.SetOutput(logged)
	defer log.SetOutput(previousLog)
	var calls atomic.Int32
	setTestNarrativeSlotGenerate(t, func(context.Context, ai.ProviderConfig, ai.GenerationRequest) (ai.GenerationResult, error) {
		calls.Add(1)
		return ai.GenerationResult{}, errors.New("provider down")
	})
	cfg := AIConfig{Provider: testNarrativeSlotProviderID, Providers: map[string]AIProviderSettings{testNarrativeSlotProviderID: {APIKey: "test", Model: "m"}}}
	// attempts counts the failed attempts of both texts once nothing runs.
	attempts := func() (overall, sleep int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			entries, err := db.GetDailyInsightNarrativeSlots(factsDay, "en")
			if err != nil {
				t.Fatal(err)
			}
			o, s := entries["overall"], entries["sleep"]
			if o.GenerationState == DailyInsightStateFailed && s.GenerationState == DailyInsightStateFailed {
				return o.FailureCount, s.FailureCount
			}
			if time.Now().After(deadline) {
				t.Fatalf("not settled: overall %s, sleep %s", o.GenerationState, s.GenerationState)
			}
		}
	}
	refresh := func(trigger string) {
		t.Helper()
		if err := db.ScheduleSnapshotAIInsights(ctx, sleepSnapshot("Sleep is observed"), cfg, "en", trigger); err != nil {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond) // the attempts, if any, are asynchronous
	}
	expect := func(what string, want int) {
		t.Helper()
		if o, s := attempts(); o != want || s != want {
			t.Fatalf("%s: %d attempts of the card and %d of the note, want %d", what, o, s, want)
		}
	}

	tellConclusion(t, db, factsDay, 1, "easy", "first", "night_short")
	for h := 6; h < 12; h++ {
		at := time.Date(2026, 6, 30, h, 0, 0, 0, time.UTC)
		gridExec(t, db, `insert into grid_hourly_conclusions (date, local_hour, kind, part, reasons, night_partial, has_data, rule_version, computed_at)
			values ($1,$2,'easy','day','{night_short}',false,true,1,now())`, factsDay, h)
		gridExec(t, db, `insert into grid_hourly_composites (date, local_hour, hour_utc, steps_so_far, energy_bank, flags, computed_at)
			values ($1,$2,$3,500,50,'{}',now())`, factsDay, h, at)
	}
	refresh("lifecycle")
	expect("no night yet", 1)
	set(9, 50) // past the backoff of a failure
	refresh("lifecycle")
	refresh("event")
	expect("a tick without new data", 1)
	refresh("derived_refresh")
	expect("new data without the night", 2)
	set(10, 0)
	refresh("lifecycle")
	expect("an hour later the night is still not on record", 2)
	if n := logged.count("waits for the facts of the day"); n != 2 {
		t.Errorf("the wait was told %d times, want once per text", n)
	}
	if n := logged.count("deferred"); n != 0 || calls.Load() != 0 {
		t.Errorf("the wait looks like a failure: %d lines, %d calls", n, calls.Load())
	}
	// A late night and steps after it arrive two minutes later: no backoff to wait out.
	set(10, 2)
	gridExec(t, db, `with r as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select v.name, v.at, 'Watch', v.unit, v.qty, 'live', 'ok', r.id from r,
			(values ('sleep_core','2026-06-30 03:00:00 +0000','hr',6.5), ('step_count','2026-06-30 10:01:00 +0000','count',40)) v(name,at,unit,qty)`)
	if err := db.refreshDeviceNights(ctx, factsDay, factsDay); err != nil {
		t.Fatal(err)
	}
	gridExec(t, db, `insert into grid_hourly_measured (date, local_hour, hour_utc, steps, hr_n, source_mode, ingestion, rule_version, computed_at)
		values ($1,10,$2,40,1,'live','live',1,now())`, factsDay, clock.Load())
	refresh("derived_refresh")
	card := func(what string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			entries, err := db.GetDailyInsightNarrativeSlots(factsDay, "en")
			if err != nil {
				t.Fatal(err)
			}
			// The note has nothing to add to this night, which is an answer too.
			o, s := entries["overall"], entries["sleep"]
			if o.GenerationState == DailyInsightStateFailed && o.FailureCount == 3 && s.GenerationState == DailyInsightStateReady {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: overall %s after %d attempts, sleep %s", what, o.GenerationState, o.FailureCount, s.GenerationState)
			}
		}
	}
	card("the night is here")
	if calls.Load() == 0 {
		t.Fatal("AI was not asked after waking")
	}
	for deadline := time.Now().Add(5 * time.Second); logged.count("day conclusion: wording deferred: error_type=") != 1; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the failure of AI is not told as a failure")
		}
	}
	// New data does not cut the backoff of a real failure.
	asked := calls.Load()
	set(10, 4)
	refresh("derived_refresh")
	card("the backoff of a failure")
	if calls.Load() != asked {
		t.Error("AI was asked inside its backoff")
	}
}

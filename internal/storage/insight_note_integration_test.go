package storage

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"health-receiver/internal/ai"
	"health-receiver/internal/health"
)

// tellShortNight stores a month of ordinary nights and a short last one, and puts
// the clock at 13:10 of the day.
func tellShortNight(t *testing.T, db *DB, date string) {
	t.Helper()
	day, err := time.Parse(isoDate, date)
	if err != nil {
		t.Fatal(err)
	}
	previous := db.dailyInsightNowFn
	db.dailyInsightNowFn = func() time.Time { return day.Add(13*time.Hour + 10*time.Minute) }
	t.Cleanup(func() { db.dailyInsightNowFn = previous })
	gridExec(t, db, `insert into grid_device_nights (date, channel, source, epoch, value, provisional, rule_version, computed_at)
		select to_char($1::text::date - n,'YYYY-MM-DD'),'sleep','Watch','e',case when n = 0 then 4.5 else 7.5 end,false,1,now() from generate_series(0,28) n`, date)
	gridExec(t, db, `insert into grid_daily_nights (date, hr_baseline, hrv_baseline, resp_points, spo2_points, wrist_points, sleep_hours, rule_version, provisional, computed_at)
		select to_char($1::text::date - n,'YYYY-MM-DD'),'{}','{}','{}','{}','{}',7.5,1,false,now() from generate_series(0,28) n`, date)
	gridExec(t, db, `insert into grid_lead_device (date, role, source, reason, auto_source, candidate_days, rule_version, computed_at)
		select to_char($1::text::date - n,'YYYY-MM-DD'),'night','Watch','auto','Watch',0,1,now() from generate_series(0,28) n`, date)
	gridExec(t, db, `insert into grid_hourly_composites (date, local_hour, hour_utc, steps_so_far, energy_bank, flags, computed_at)
		select $1,h,$1::text::date + h * interval '1 hour',100*h,60,'{}',now() from generate_series(4,13) h`, date)
	gridExec(t, db, `insert into grid_hourly_conclusions (date, local_hour, kind, part, reasons, night_partial, has_data, rule_version, computed_at)
		select $1,h,'easy','day','{night_short}',false,true,1,now() from generate_series(4,13) h`, date)
}

func isNote(r ai.GenerationRequest) bool {
	return r.ResponseSchema != nil && r.ResponseSchema.Name == "note_author_v1"
}

func sleepSnapshot(statement string) *health.DailyInsightSnapshot {
	return &health.DailyInsightSnapshot{Date: factsDay, Primary: health.DailyInsight{State: "insight"},
		Domains:        []health.DailyInsightDomain{{Key: "sleep", DataState: "fresh", Confidence: "final", Insight: health.DailyInsight{State: "insight", Observation: "Observed sleep"}}},
		NarrativeFacts: []health.DailyInsightNarrativeFact{{ID: "sleep_fact", Domain: "sleep", Fresh: true, Statement: statement}}}
}

// A note is written once for its meaning: a sync that moves only numbers keeps it,
// a rejected one leaves the server's text and is not asked again.
func TestSectionNoteLifecycle(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{SettingTodayInsightsB1PreviewEnabled: "true", "timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	defer overrideTestDailyInsightDebounce(t, db, time.Millisecond)()
	tellShortNight(t, db, factsDay)
	gridExec(t, db, `insert into ai_briefing_blocks (date, lang, block, text, inputs_hash) values ('2026-06-29','en','NOTE:sleep','An ordinary night.','k')`)
	cfg := AIConfig{Provider: testNarrativeSlotProviderID, Providers: map[string]AIProviderSettings{testNarrativeSlotProviderID: {APIKey: "test", Model: "m"}}}
	var calls atomic.Int32
	var payload, answer atomic.Value
	answer.Store("At 4 h 30 min, there has been no night this short for weeks.")
	setTestNarrativeSlotGenerate(t, func(_ context.Context, _ ai.ProviderConfig, r ai.GenerationRequest) (ai.GenerationResult, error) {
		if !isNote(r) {
			return ai.GenerationResult{Text: `{}`}, nil
		}
		calls.Add(1)
		payload.Store(string(r.UserPayload))
		raw, _ := json.Marshal(map[string]string{"text": answer.Load().(string)})
		return ai.GenerationResult{Text: string(raw)}, nil
	})
	// refresh returns the note of the slot once it is stored for the snapshot.
	refresh := func(cfg AIConfig, snapshot *health.DailyInsightSnapshot) string {
		t.Helper()
		if err := db.ScheduleSnapshotAIInsights(ctx, snapshot, cfg, "en", "test"); err != nil {
			t.Fatal(err)
		}
		input, _ := health.BuildAIInsightInput(snapshot, "en", "sleep", nil)
		hash := health.AIInsightInputHash(input)
		for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			entries, err := db.GetDailyInsightNarrativeSlots(factsDay, "en")
			if err != nil {
				t.Fatal(err)
			}
			if e := entries["sleep"]; e.GenerationState == DailyInsightStateReady && e.NarrativeInputHash == hash && e.ProviderFingerprint == AIInsightGenerationFingerprint(cfg, "en") {
				var got health.AIInsightSlotResponse
				if err := json.Unmarshal(e.Narrative, &got); err != nil {
					t.Fatal(err)
				}
				insight, err := health.ValidateAIInsightSlot(input, got)
				if err != nil {
					t.Fatal("the readers refuse the note:", err)
				}
				if insight == nil {
					return ""
				}
				return insight.Text
			}
			if time.Now().After(deadline) {
				t.Fatalf("not ready: %+v", entries["sleep"])
			}
		}
	}
	if got := refresh(cfg, sleepSnapshot("Sleep is observed")); got != answer.Load() || calls.Load() != 1 {
		t.Fatalf("note %q after %d calls", got, calls.Load())
	}
	if p := payload.Load().(string); !strings.Contains(p, "An ordinary night.") || !strings.Contains(p, "night") {
		t.Fatalf("input: %s", p)
	}
	if got := refresh(cfg, sleepSnapshot("Sleep is observed again")); got != answer.Load() || calls.Load() != 1 {
		t.Fatalf("the same meaning was asked about again: %q, %d calls", got, calls.Load())
	}
	// The morning report takes the same note, and it is no block of the report.
	blocks, err := db.writeMorningBlocks(ctx, cfg, health.MorningInsightEvidence{}, factsDay, "en")
	if err != nil || blocks[ai.BlockSleep] != answer.Load() || calls.Load() != 1 {
		t.Fatalf("report: %v %v after %d calls", blocks, err, calls.Load())
	}
	if stored, err := db.GetAIBlocksFullStrict(factsDay, "en"); err != nil || len(stored) != 0 {
		t.Fatalf("notes among the blocks of the report: %v %v", stored, err)
	}
	// Another model writes anew; an answer that breaks the rules leaves no note.
	answer.Store("You slept 9 h 30 min.")
	other := cfg.Clone()
	other.SetSettingsFor(testNarrativeSlotProviderID, AIProviderSettings{APIKey: "test", Model: "other"})
	if got := refresh(other, sleepSnapshot("Sleep is observed")); got != "" || calls.Load() != 4 {
		t.Fatalf("rejected note %q after %d calls", got, calls.Load())
	}
	if refresh(other, sleepSnapshot("Sleep is observed again")); calls.Load() != 4 {
		t.Fatal("a rejected note was asked about again")
	}
}

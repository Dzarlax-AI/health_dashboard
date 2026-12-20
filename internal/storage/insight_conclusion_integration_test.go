package storage

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"health-receiver/internal/ai"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

// tellConclusion publishes a conclusion for a day.
func tellConclusion(t *testing.T, db *DB, date string, revision int, kind, change string, reasons ...string) {
	t.Helper()
	gridExec(t, db, `insert into grid_day_conclusions (date, revision, local_hour, kind, part, reasons, night_partial, past_hour, change, cause, memory, rule_version, published_at)
		values ($1,$2,10,$3,'day',$4,false,9,$5,case when $5 in ('refined','confirmed') then 'night_arrived' end,'{}',1,now())`, date, revision, kind, append([]string{}, reasons...), change)
}

func TestConclusionOwnsTheVerdict(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 30, 10, 0, 0, 0, time.UTC)
	view := func(state string) *insight.View {
		v := &insight.View{Verdict: &health.InsightVerdict{State: state, Title: "Old title", Reason: "Old reason", Mode: "push_hard",
			Action: &health.InsightAction{ID: "a", Text: "Old action"}}, Evening: &health.InsightEvening{Text: "Old hint"}}
		db.applyDayConclusion(ctx, v, conclusionDay, "en", now)
		return v
	}
	if v := view("ready"); v.Verdict.Title != "Old title" || v.Evening == nil {
		t.Fatalf("without a conclusion the view stays: %+v", v.Verdict)
	}
	tellConclusion(t, db, "2026-06-29", 1, "pause", "first", "illness_high")
	if v := view("ready"); v.Verdict.Conclusion != "" {
		t.Fatal("yesterday's conclusion is not today's verdict")
	}
	tellConclusion(t, db, conclusionDay, 1, "easy", "first", "night_short")
	v := view("ready")
	if v.Verdict.Conclusion != "easy" || v.Verdict.Action != nil || v.Evening != nil || strings.Contains(v.Verdict.Title+v.Verdict.Reason, "Old") || v.Verdict.Mode != "push_hard" || v.Verdict.UpdateLabel != "" {
		t.Fatalf("verdict %+v", v.Verdict)
	}
	if v := view("night"); v.Verdict.Conclusion != "" {
		t.Fatal("the night card stays before waking")
	}
	if v := view("stale_watch"); v.Verdict.State != "preliminary" || v.Verdict.Badge == "" || v.Verdict.UpdateLabel != "Old title" {
		t.Fatalf("stale watch %+v", v.Verdict)
	}
	tellConclusion(t, db, conclusionDay, 2, "usual", "refined")
	if v := view("ready"); v.Verdict.Conclusion != "usual" || v.Verdict.UpdateLabel == "" || v.Verdict.UpdateReason != "sleep_corrected" || v.Verdict.UpdatedAt == nil {
		t.Fatalf("a correction must be said: %+v", v.Verdict)
	}
}

func TestConclusionWordingLifecycle(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC", SettingTodayInsightsB1PreviewEnabled: "true"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 30, 10, 0, 0, 0, time.UTC)
	previousNow := db.dailyInsightNowFn
	db.dailyInsightNowFn = func() time.Time { return now }
	defer func() { db.dailyInsightNowFn = previousNow }()
	cfg := AIConfig{Provider: testNarrativeSlotProviderID, Providers: map[string]AIProviderSettings{testNarrativeSlotProviderID: {APIKey: "test-key", Model: "test-slot-model"}}}
	var calls atomic.Int32
	answer := func(text string, err error) {
		setTestNarrativeSlotGenerate(t, func(context.Context, ai.ProviderConfig, ai.GenerationRequest) (ai.GenerationResult, error) {
			calls.Add(1)
			return ai.GenerationResult{Text: text}, err
		})
	}
	refresh := func() {
		t.Helper()
		if owned, err := db.refreshConclusionWording(ctx, cfg, "en", "test"); err != nil || !owned {
			t.Fatalf("refresh: %v %v", owned, err)
		}
	}
	state := func() (conclusionWording, string) {
		t.Helper()
		c, err := db.TodayConclusion(ctx, now)
		if err != nil || c == nil {
			t.Fatal(c, err)
		}
		w, s, err := db.readConclusionWording(ctx, c.facts("en", now), "en")
		if err != nil {
			t.Fatal(err)
		}
		return w, s
	}
	settle := func(want string) conclusionWording {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			w, s := state()
			if s == want {
				return w
			}
			if time.Now().After(deadline) {
				t.Fatalf("state %s, want %s", s, want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if owned, err := db.refreshConclusionWording(ctx, cfg, "en", "test"); owned || err != nil {
		t.Fatalf("no conclusion must leave the slot alone: %v %v", owned, err)
	}

	tellConclusion(t, db, conclusionDay, 1, "easy", "first", "night_short")
	answer("", errors.New("provider down"))
	refresh()
	settle(DailyInsightStateFailed)
	answer(`{"title":"Take it gently today","text":"Last night was shorter than usual for you. Leave hard things for another day and take a calm walk."}`, nil)
	refresh() // inside the backoff
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want the backoff to hold", calls.Load())
	}
	now = now.Add(dailyInsightFailureBackoff + time.Minute)
	refresh()
	if w := settle(DailyInsightStateReady); w.Title != "Take it gently today" {
		t.Fatalf("wording %+v", w)
	}
	refresh()
	if calls.Load() != 2 {
		t.Fatalf("calls = %d: one wording per material", calls.Load())
	}

	// A new restriction invalidates the wording even without a new revision.
	gridExec(t, db, `insert into person_facts (kind,code,status,source,starts_on)
		values ('restriction','leg','active','web','2026-06-30')`)
	if w, s := state(); w.Title != "" || s != DailyInsightStateCold {
		t.Fatalf("unrestricted wording after a restriction: %+v %s", w, s)
	}
	// The conclusion moves on: the old wording is not shown for it.
	tellConclusion(t, db, conclusionDay, 2, "enough", "moved", "load_high")
	if w, s := state(); w.Title != "" || s != DailyInsightStateCold {
		t.Fatalf("old wording for a new conclusion: %+v %s", w, s)
	}
	// Every attempt rejected: the ready phrase is final, without more calls.
	answer(`{"title":"Score 50","text":"Your score is 50."}`, nil)
	refresh()
	settle(DailyInsightStateDisabled)
	n := calls.Load()
	refresh()
	if calls.Load() != n {
		t.Fatal("a rejected wording must not be asked again")
	}
	v := &insight.View{Verdict: &health.InsightVerdict{State: "ready", Title: "Old"}}
	db.applyDayConclusion(ctx, v, conclusionDay, "en", now)
	if v.Verdict.Conclusion != "enough" || v.Verdict.Title == "" || strings.Contains(v.Verdict.Reason, "50") {
		t.Fatalf("ready phrase %+v", v.Verdict)
	}
}

func TestNormChangeCard(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	gridExec(t, db, `insert into grid_daily_norm (date, ref_steps, run, direction, old_steps, rule_version, computed_at) values ('2026-06-28', 10640, 0, 1, 8020, 1, now())`)
	n, err := db.NormChange(ctx, "2026-06-30", "en", "usual")
	if err != nil || n == nil || n.Direction != "up" || !strings.Contains(n.Steps, "8,000") || !strings.Contains(n.Steps, "10,600") {
		t.Fatalf("%+v %v", n, err)
	}
	if n, err := db.NormChange(ctx, "2026-07-01", "en", "usual"); n != nil || err != nil {
		t.Fatalf("after three days: %+v %v", n, err)
	}
	for _, kind := range []string{"pause", "unwell"} {
		if n, _ := db.NormChange(ctx, "2026-06-30", "en", kind); n != nil {
			t.Fatalf("a moved norm is not mentioned on a day of %s", kind)
		}
	}
	// Steps that went the other way are not named: energy moved the norm.
	gridExec(t, db, `update grid_daily_norm set direction = -1`)
	if n, _ := db.NormChange(ctx, "2026-06-30", "en", "usual"); n == nil || n.Direction != "down" || n.Steps != "" {
		t.Fatalf("%+v", n)
	}
}

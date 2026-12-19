package ui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	api "health-receiver/internal/api"
	"health-receiver/internal/apnspush"
	"health-receiver/internal/health"
	"health-receiver/internal/notify"
	"health-receiver/internal/storage"
)

// The screen, the evening report, its push text and MCP give one conclusion and
// no other advice.
func TestOneConclusionEverywhere(t *testing.T) {
	f := screenReadsFixture(t)
	ctx := t.Context()
	if err := f.db.SaveSettings(map[string]string{storage.SettingTodayInsightsB1PreviewEnabled: "true", screenFlag(api.ScreenKeyToday): "true"}); err != nil {
		t.Fatal(err)
	}
	today := f.db.Today()
	if _, err := f.admin.Exec(ctx, `insert into grid_day_conclusions (date, revision, local_hour, kind, part, reasons, night_partial, past_hour, change, memory, rule_version, published_at)
		values ($1,1,0,'easy','day',array['night_short'],false,0,'first','{}',1,now())`, today); err != nil {
		t.Fatal(err)
	}
	if _, err := f.admin.Exec(ctx, `insert into grid_daily_norm (date, run, direction, rule_version, computed_at) values ($1,0,1,1,now())
		on conflict (date) do update set direction = 1`, today); err != nil {
		t.Fatal(err)
	}
	read := func(path string) api.TodayInsightsResponse {
		t.Helper()
		var r api.TodayInsightsResponse
		if err := json.Unmarshal(f.get(t, path), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := read("/api/today-insights?lang=en&include_today=catalog5")
	v := r.Verdict
	if v == nil || v.Conclusion != "easy" || v.Action != nil || r.Evening != nil {
		t.Fatalf("screen verdict %+v evening %+v", v, r.Evening)
	}
	// Without a published insight_day revision clients show the verdict itself.
	if r.DayStory != nil && (r.DayStory.Title != v.Title || r.DayStory.AI || strings.Join(strings.Fields(r.DayStory.Text+" "+r.DayStory.Context), " ") != v.Reason) {
		t.Fatalf("story %+v of verdict %+v", r.DayStory, v)
	}
	if r.AIInsight != nil {
		t.Fatal("the day letter must not speak beside the conclusion")
	}
	if d := r.Briefing.DailyDecision; d.Label != v.Title || d.Reason != v.Reason {
		t.Fatalf("decision %+v", d)
	}
	var blocks []string
	for _, b := range r.Screen.Blocks {
		blocks = append(blocks, b.ID)
	}
	if r.NormChange == nil || !strings.Contains(strings.Join(blocks, " "), "today.norm") {
		t.Fatalf("norm %+v blocks %v", r.NormChange, blocks)
	}
	if old := read("/api/today-insights?lang=en"); old.Verdict.Title != v.Title || old.AIInsight != nil {
		t.Fatalf("separate call %+v", old.Verdict)
	}

	if _, err := f.admin.Exec(ctx, `insert into dashboard_cache_snapshots (singleton, payload, completed_at) values (true,'{"cards":[]}',now()) on conflict (singleton) do nothing`); err != nil {
		t.Fatal(err)
	}
	if err := notify.PublishEveningToInbox(ctx, f.db, notify.Config{Timezone: "UTC", Lang: "en"}); err != nil {
		t.Fatal(err)
	}
	var body, snapshot string
	if err := f.admin.QueryRow(ctx, `select plain_body, context::text from report_history where kind='evening'`).Scan(&body, &snapshot); err != nil {
		t.Fatal(err)
	}
	if strings.Count(body, v.Reason) != 1 || !strings.Contains(body, v.Title) || strings.Contains(body, "🌙") || !strings.Contains(snapshot, `"conclusion": "easy"`) {
		t.Fatalf("evening report:\n%s\n%s", body, snapshot)
	}
	row := &storage.InboxRow{}
	row.Kind, row.ReportPlainBody, row.ReportContext, row.ReportLanguage = storage.InboxKindEveningReport, body, []byte(snapshot), "en"
	row.ReportID = &row.ID
	title, text := apnspush.PushText(row, "en")
	if !strings.HasSuffix(v.Title, title) || !strings.HasPrefix(v.Reason, strings.TrimSuffix(text, "…")) {
		t.Fatalf("push %q / %q", title, text)
	}

	b := &health.BriefingResponse{Date: today, DailyDecision: &health.DailyDecision{Mode: "push_hard", Label: "Push hard", Reason: "Other"}}
	f.db.AttachInsightVerdict(ctx, b, "en", time.Now(), storage.NotifyConfig{})
	if b.Verdict == nil || b.Verdict.Reason != v.Reason || b.DailyDecision.Reason != v.Reason {
		t.Fatalf("mcp %+v", b.Verdict)
	}
}

func TestConclusionWordingIsShownOnceAndMarked(t *testing.T) {
	reason := "You slept less. Walking is fine. A hard workout is better on another day."
	v := &health.InsightVerdict{State: "ready", Conclusion: "easy", WordingState: storage.DailyInsightStateReady, Title: "🍃 Take it easier", Reason: reason}
	resp := api.TodayInsightsResponse{DailyInsightSnapshot: &health.DailyInsightSnapshot{Date: "2026-12-01", AIInsight: &health.DailyInsightAIInsight{Text: "Old letter"}}, Verdict: v,
		Generation: api.TodayInsightsGeneration{NarrativeMode: storage.TodayInsightsB1NarrativeModePreview, FreshForSnapshot: true}}
	applyConclusionGeneration(&resp)
	if resp.AIInsight != nil || resp.Generation.State != storage.DailyInsightStateReady {
		t.Fatalf("%+v %+v", resp.AIInsight, resp.Generation)
	}
	resp.DayStory = health.BuildDayStory(resp.DailyInsightSnapshot, nil, v, "en", true)
	if s := resp.DayStory; s == nil || s.AI || s.Text != "You slept less. Walking is fine." || s.Context != "A hard workout is better on another day." {
		t.Fatalf("story %+v", s)
	}
	labelConclusionWording(&resp)
	if !resp.DayStory.AI || resp.AIInsight == nil || resp.AIInsight.Text != resp.DayStory.Text {
		t.Fatalf("mark %+v %+v", resp.DayStory, resp.AIInsight)
	}
	v.WordingState, resp.DayStory.AI = storage.DailyInsightStateCold, false
	applyConclusionGeneration(&resp)
	labelConclusionWording(&resp)
	if resp.DayStory.AI || resp.AIInsight != nil {
		t.Fatal("a ready phrase is not marked as AI")
	}
}

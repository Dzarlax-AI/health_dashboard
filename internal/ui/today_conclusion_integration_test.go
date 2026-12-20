package ui

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	api "health-receiver/internal/api"
	"health-receiver/internal/apnspush"
	"health-receiver/internal/explain"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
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
	applyConclusionInsights(&resp, "")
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
	applyConclusionInsights(&resp, "")
	labelConclusionWording(&resp)
	if resp.DayStory.AI || resp.AIInsight != nil {
		t.Fatal("a ready phrase is not marked as AI")
	}
}

func TestConclusionPresentationKeepsCapture(t *testing.T) {
	ls := health.GetStrings("en")
	b := health.BriefingResponse{Date: "2026-12-18", ReadinessTip: ls["tip_optimal"],
		EnergyBank: &health.EnergyBank{Current: 72, Capacity: 92, ActionVerdict: "push_hard", DisplayBand: "good",
			FlagDetails:  health.BuildFlagDetails([]string{"recovery_debt", "sustained_load", "illness_signature"}, ls),
			VerdictLabel: ls["energy_verdict_push_hard"], VerdictReason: ls["energy_reason_full_capacity"], VerdictSeverity: health.SeverityGood},
		TodayGuidance: health.PresentDashboardTodayGuidance("moderate", "high", health.GuidanceReasonEnergy, "", ls["energy_reason_optimal"], ls)}
	b.DailyDecision = health.BuildDailyDecision(&b)
	snap := health.BuildDailyInsightSnapshot(&b, "en")
	for i := range snap.Domains {
		d := &snap.Domains[i]
		d.AIInsight = &health.DailyInsightAIInsight{Text: "Describes the section."}
		if d.Key == "energy" {
			d.AIInsight = &health.DailyInsightAIInsight{Text: "Plenty left.", AlternativeAction: "Train hard."}
			d.Insight.NextStep = snap.Primary.NextStep
		}
	}
	before, original, hash := canonicalJSON(t, b), canonicalJSON(t, snap), health.DailyInsightMaterialHash(snap)
	for _, kind := range []string{"", "recover"} {
		v := &health.InsightVerdict{State: "ready", Conclusion: kind, Title: "Time to rest", Reason: "No more workouts."}
		display := b
		storage.ApplyInsightView(&display, &insight.View{Verdict: v})
		resp := api.TodayInsightsResponse{DailyInsightSnapshot: snap, Verdict: v,
			Generation: api.TodayInsightsGeneration{Slots: []api.TodayInsightSlotGeneration{{Key: "energy", State: "generating", RetryAfterSeconds: 15}}}}
		applyConclusionInsights(&resp, b.ReadinessTip)
		if canonicalJSON(t, b) != before || canonicalJSON(t, snap) != original || health.DailyInsightMaterialHash(snap) != hash {
			t.Fatal("presentation mutated the captured briefing or snapshot")
		}
		why := explain.PresentEnergy(energyExplanation(&display, display.EnergyBank), explain.DefaultCatalog, "en")
		if kind == "" {
			if why.Blocks[0].Action == "" || !strings.Contains(canonicalJSON(t, why), b.EnergyBank.VerdictReason) {
				t.Fatal("lost the ordinary explanation")
			}
			if canonicalJSON(t, resp.DailyInsightSnapshot) != original || display.TodayGuidance != b.TodayGuidance || display.EnergyBank != b.EnergyBank || display.ReadinessTip != b.ReadinessTip || resp.Generation.Slots[0].RetryAfterSeconds != 15 {
				t.Fatal("ordinary verdict changed the energy presentation")
			}
			continue
		}
		if why.Blocks[0].Action != "" || !strings.Contains(why.Blocks[0].Text, "72") || strings.Contains(canonicalJSON(t, why), v.Reason) {
			t.Fatalf("expected only facts in explanation: %+v", why)
		}
		for i, flag := range display.EnergyBank.FlagDetails {
			if flag.Description == "" || flag.Description == b.EnergyBank.FlagDetails[i].Description || flag.Severity != b.EnergyBank.FlagDetails[i].Severity {
				t.Fatalf("expected the observation and severity without advice: %+v", flag)
			}
		}
		if display.EnergyBank.VerdictReason != v.Reason || display.TodayGuidance.Summary != v.Reason || display.ReadinessTip != v.Reason ||
			display.EnergyBank.VerdictSeverity != health.SeverityGood || display.EnergyBank.ActionVerdict != "push_hard" || display.TodayGuidance.Action != "moderate" || display.DailyDecision.ID != b.DailyDecision.ID {
			t.Fatal("conclusion must change only the displayed advice")
		}
		if resp.Primary.Observation != v.Reason || resp.Primary.NextStepText() != v.Title || resp.Primary.NextStepID() != snap.Primary.NextStepID() {
			t.Fatalf("primary %+v", resp.Primary)
		}
		for _, d := range resp.Domains {
			if (d.AIInsight != nil) == (d.Key == "energy") || (d.Key == "energy" && (d.Insight.NextStep != nil || d.Insight.Observation != d.Summary)) || d.Insight.Observation == b.ReadinessTip {
				t.Fatalf("old advice in %+v", d)
			}
		}
		if slot := resp.Generation.Slots[0]; slot.State != storage.DailyInsightStateDisabled || slot.RetryAfterSeconds != 0 {
			t.Fatalf("energy slot %+v", slot)
		}
	}
}

func TestEnergyAdviceWithRestConclusion(t *testing.T) {
	f := screenReadsFixture(t)
	ctx, today := t.Context(), f.db.Today()
	if err := f.db.SaveSettings(map[string]string{screenFlag(api.ScreenKeyToday): "true", screenFlag(api.ScreenKeyEnergy): "true"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.admin.Exec(ctx, `insert into grid_day_conclusions (date,revision,local_hour,kind,part,reasons,night_partial,past_hour,change,memory,rule_version,published_at)
		values ($1,1,0,'recover','evening',array['load_high'],false,0,'first','{}',1,now())`, today); err != nil {
		t.Fatal(err)
	}
	if _, err := f.admin.Exec(ctx, `insert into energy_snapshots(ts_bucket,date,bank,drain_delta,restore_delta,formula_version,flags,components)
		values (now(),$1,72,20,12,6,'{}','{"drain":20,"drain_activity":20}')`, today); err != nil {
		t.Fatal(err)
	}
	var forbidden []string
	for _, lang := range []string{"en", "ru", "sr"} {
		ls := health.GetStrings(lang)
		for _, key := range []string{"energy_reason_optimal", "energy_reason_full_capacity", "energy_verdict_moderate", "energy_verdict_push_hard"} {
			forbidden = append(forbidden, ls[key])
		}
	}
	for _, tc := range []struct{ mode, reason string }{{"moderate", "optimal"}, {"push_hard", "full_capacity"}} {
		if _, err := f.admin.Exec(ctx, `insert into grid_daily_verdict (date,verdict,reason,morning_capacity,band_mode,band_rest,band_recovery,band_push,band_used_days,rule_version,provisional,computed_at)
			values ($1,$2,$3,92,'personal',20,40,90,60,1,false,now())
			on conflict (date) do update set verdict=excluded.verdict, reason=excluded.reason`, today, tc.mode, tc.reason); err != nil {
			t.Fatal(err)
		}
		for _, lang := range []string{"en", "ru", "sr"} {
			t.Run(tc.mode+"/"+lang, func(t *testing.T) {
				raw, err := f.db.GetHealthBriefingContext(ctx, lang)
				if err != nil {
					t.Fatal(err)
				}
				if raw.EnergyBank == nil || raw.EnergyBank.ActionVerdict != tc.mode || raw.EnergyBank.VerdictReason != health.GetStrings(lang)["energy_reason_"+tc.reason] || raw.TodayGuidance == nil || raw.DailyDecision == nil {
					t.Fatalf("expected captured %s bank and guidance, got %+v / %+v", tc.mode, raw.EnergyBank, raw.TodayGuidance)
				}
				read := func(path string, out any) {
					t.Helper()
					body := string(f.get(t, path+"lang="+lang))
					for _, text := range forbidden {
						if strings.Contains(body, text) {
							t.Errorf("%s contains %q", path, text)
						}
					}
					if err := json.Unmarshal([]byte(body), out); err != nil {
						t.Fatal(err)
					}
				}
				var why explain.ExplanationView
				journal := f.journalSet(t)
				read("/api/explanations/energy?date="+today+"&", &why)
				if !slices.Equal(journal, f.journalSet(t)) {
					t.Fatal("opening the explanation captured another decision")
				}
				var b health.BriefingResponse
				read("/api/health-briefing?", &b)
				v := b.Verdict
				if v == nil || v.Conclusion != "recover" || v.Title == "" || v.Reason == "" {
					t.Fatalf("verdict %+v", v)
				}
				checkBriefing := func(got *health.BriefingResponse, want *health.EnergyBank) {
					t.Helper()
					if got == nil || got.EnergyBank == nil || got.TodayGuidance == nil || got.DailyDecision == nil {
						t.Fatal("missing briefing fields")
					}
					bank, g, d := got.EnergyBank, got.TodayGuidance, got.DailyDecision
					if bank.Current != 72 || bank.Capacity != 92 || bank.DrainSoFar != 20 || bank.ActionVerdict != want.ActionVerdict || bank.VerdictSeverity != want.VerdictSeverity ||
						g.Action != raw.TodayGuidance.Action || d.ID != raw.DailyDecision.ID || d.Mode != raw.DailyDecision.Mode ||
						bank.VerdictLabel != v.Title || bank.VerdictReason != v.Reason || g.Label != v.Title || g.Reason != v.Reason || g.Summary != v.Reason || d.Label != v.Title || d.Reason != v.Reason {
						t.Fatalf("bank %+v guidance %+v decision %+v", bank, g, d)
					}
				}
				checkBriefing(&b, raw.DisplayEnergyBank())
				for _, include := range []string{"", "include_today=briefing&", "include_today=catalog5&"} {
					var r api.TodayInsightsResponse
					read("/api/today-insights?"+include, &r)
					if r.Verdict == nil || r.Verdict.Conclusion != "recover" || r.Primary.Observation != v.Reason || r.Primary.NextStepText() != v.Title || r.DecisionID != raw.DailyDecision.ID {
						t.Fatalf("%s primary %+v verdict %+v", include, r.Primary, r.Verdict)
					}
					if !slices.ContainsFunc(r.Domains, func(d health.DailyInsightDomain) bool {
						return d.Key == "energy" && strings.Contains(d.Summary, "72") && strings.Contains(d.Summary, "92") && d.Insight.Observation == d.Summary && d.Insight.NextStep == nil && d.AIInsight == nil
					}) || !slices.ContainsFunc(r.Generation.Slots, func(s api.TodayInsightSlotGeneration) bool {
						return s.Key == "energy" && s.State == storage.DailyInsightStateDisabled
					}) {
						t.Fatalf("%s domains %+v slots %+v", include, r.Domains, r.Generation.Slots)
					}
					if include != "" {
						checkBriefing(r.Briefing, raw.EnergyBank)
					}
					if include == "include_today=catalog5&" && r.Screen == nil {
						t.Fatal("missing Today screen")
					}
				}
				var screen api.ScreenView
				read("/api/screens/energy?catalog=8&", &screen)
				if screen.Hero == nil || screen.Hero.Ring == nil || screen.Hero.Ring.ValueText != "72" || !slices.ContainsFunc(screen.Blocks, func(block api.ScreenBlock) bool {
					return block.ID == "energy.verdict" && block.Callout != nil && block.Callout.Title == v.Title && block.Callout.Body == v.Reason
				}) {
					t.Fatalf("energy screen %+v", screen)
				}
				for _, e := range []*explain.ExplanationView{&why, screen.Explanation} {
					if e == nil || e.Value.Text != "72" || len(e.Blocks) == 0 || e.Blocks[0].Action != "" || !strings.Contains(e.Blocks[0].Text, "72") ||
						!slices.ContainsFunc(e.Blocks, func(b explain.ExplanationBlock) bool { return b.Type == explain.BlockContributions }) ||
						slices.ContainsFunc(e.Blocks, func(b explain.ExplanationBlock) bool {
							return b.Title == explain.NewTexts(explain.DefaultCatalog, lang).Get("energy.reason")
						}) {
						t.Fatalf("energy explanation %+v", e)
					}
				}
				f.db.AttachInsightVerdict(ctx, raw, lang, time.Now(), storage.NotifyConfig{})
				if raw.EnergyBank.VerdictReason != v.Reason || raw.TodayGuidance.Label != v.Title || raw.EnergyBank.ActionVerdict != tc.mode {
					t.Fatalf("MCP energy %+v guidance %+v", raw.EnergyBank, raw.TodayGuidance)
				}
			})
		}
	}
	// A NULL element cannot be read into the conclusion's []string.
	if _, err := f.admin.Exec(ctx, `update grid_day_conclusions set reasons=array[null]::text[] where date=$1`, today); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.TodayConclusion(ctx, time.Now()); err == nil {
		t.Fatal("expected an unreadable conclusion")
	}
	why := func() explain.ExplanationView {
		t.Helper()
		var v explain.ExplanationView
		if err := json.Unmarshal(f.get(t, "/api/explanations/energy?lang=en"), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	reasonTitle := explain.NewTexts(explain.DefaultCatalog, "en").Get("energy.reason")
	isReason := func(b explain.ExplanationBlock) bool { return b.Title == reasonTitle }
	if v := why(); v.Value.Text != "72" || len(v.Blocks) == 0 || v.Blocks[0].Action != "" || slices.ContainsFunc(v.Blocks, isReason) {
		t.Fatalf("unavailable conclusion must leave facts only: %+v", v)
	}
	if _, err := f.admin.Exec(ctx, `delete from grid_day_conclusions where date=$1`, today); err != nil {
		t.Fatal(err)
	}
	if v := why(); !slices.ContainsFunc(v.Blocks, isReason) {
		t.Fatalf("without a conclusion the bank keeps its advice: %+v", v)
	}
}

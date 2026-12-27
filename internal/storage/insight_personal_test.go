package storage

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

func TestLegacyInsightOpening(t *testing.T) {
	if got := insightTitle("One two three four five six seven eight nine ten eleven twelve thirteen. Secret body."); got != "One two three four five six seven eight…" {
		t.Fatal(got)
	}
	if got := insightTitle("🎾 Теннис вчера? Сегодня другое."); got != "🎾 Теннис вчера?" {
		t.Fatal(got)
	}
}
func TestWeekRecoveryPreservesGaps(t *testing.T) {
	pts := []health.ReadinessPoint{{Date: "2026-03-30", Score: 62}, {Date: "2026-03-29", NoScore: true}, {Date: "2026-03-27", Score: 49}}
	samples := map[string]*weekSample{}
	addWeekRecovery(samples, "2026-03-30", 60, pts)
	if len(samples) > 0 {
		t.Fatal("mismatched display")
	}
	addWeekRecovery(samples, "2026-03-30", 62, pts)
	if len(samples) != 2 || samples["2026-03-29"] != nil || *samples["2026-03-27"].Recovery != 49 {
		t.Fatal("lost gaps")
	}
}

func TestAIInsightBackgroundPersonal(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	samples := map[string]*weekSample{}
	for i := 1; i <= 11; i++ {
		d := subtractDays("2026-04-02", i)
		hours := float64(i)
		if i != 3 {
			samples[d] = &weekSample{Day: d, Sleep: &hours}
		}
	}
	w := db.weekFacts(ctx, "2026-04-02", samples, map[string][]string{"2026-03-30": {"prior_workout_1", "prior_workout_2"}})
	if len(w) != 8 || w[7].ID != "history_sleep_min_median" || w[7].DisplayValues[0] != "390" || !strings.Contains(w[0].Statement, "2026-03-30 prior_workout_1 prior_workout_2") || strings.Contains(w[0].Statement, "2026-03-26") || !strings.Contains(w[1].Statement, "390") {
		t.Fatal(w)
	}
	delete(samples, "2026-03-26")
	if len(db.weekFacts(ctx, "2026-04-02", samples, nil)) != 6 {
		t.Fatal("sparse median")
	}
	for i := 0; i <= 10; i++ {
		d := subtractDays("2026-04-02", i)
		score := 70 - i
		samples[d] = &weekSample{Day: d, Recovery: &score}
	}
	for _, f := range db.weekFacts(ctx, "2026-04-02", samples, nil) {
		if strings.HasPrefix(f.ID, "history_") && (len(f.DisplayValues) != 1 || strings.Contains(f.ID, "2026-04-02")) {
			t.Fatal(f)
		}
	}
	observed := func() string {
		facts := db.weekFacts(ctx, "2026-04-02", samples, nil)
		for _, f := range facts {
			if f.ID == "morning_comparison" {
				return f.Statement
			}
		}
		return ""
	}
	if got := observed(); !strings.Contains(got, `"yesterday_vs_day_before": 1`) || !strings.Contains(got, `"vs_yesterday": 1`) || !strings.Contains(got, `"vs_prior_28_day_median": 1`) {
		t.Fatal(got)
	}
	if got := observed(); !strings.Contains(got, "same size") {
		t.Fatal(got)
	}
	for i, v := range []int{74, 73, 56} {
		samples[subtractDays("2026-04-02", i)].Recovery = &v
	}
	foundDelta := false
	for _, f := range db.weekFacts(ctx, "2026-04-02", samples, nil) {
		if f.ID == "history_morning_recovery_2026-04-01" {
			foundDelta = strings.Contains(f.EditorSummary, "выросла") && len(f.EditorLinks) == 1 && f.EditorLinks[0] == "history_morning_recovery_2026-03-31"
		}
	}
	if !foundDelta {
		t.Fatal("missing dated comparison")
	}
	if got := observed(); !strings.Contains(got, "smaller than yesterday") {
		t.Fatal(got)
	}
	*samples["2026-04-02"].Recovery = 73
	if got := observed(); !strings.Contains(got, "unchanged") || strings.Contains(got, "rose") {
		t.Fatal(got)
	}
	delete(samples, "2026-04-01")
	if got := observed(); got != "" {
		t.Fatal("inferred comparison across missing day", got)
	}
	zone := "Europe/Belgrade"
	now := time.Date(2026, 4, 2, 18, 20, 0, 0, time.UTC)
	sql := dbtmetrics.InsightEnergyHourSQL(`(select t as ts_bucket,to_char(t at time zone 'Europe/Belgrade','YYYY-MM-DD') as date,
 case when i=0 then 50 when m=0 then 60 else 90 end as bank,
 case when i=9 then 1 else 2 end as formula_version,
 case when i=1 then array['acute_stress','sustained_load','illness_signature','recovery_debt'] when i=8 then array['acute_stress','backfilled'] else '{}'::text[] end as flags
 from generate_series(0,$4::int) i cross join generate_series(0,1) m
 cross join lateral (select (($1::timestamptz at time zone 'Europe/Belgrade') - i*interval '1 day' - m*interval '10 minutes' - case when i=10 then interval '1 hour' else interval '0' end) at time zone 'Europe/Belgrade' as t) times) src`)
	// A seventh comparable date is necessary for the SQL to return a row.
	for _, fixture := range []string{sql, strings.Replace(sql, "case when i=1 then array", "case when i=0 then array", 1)} {
		paritySQL := strings.Replace(fixture, "array['acute_stress','sustained_load','illness_signature','recovery_debt']", "$5::text[]", 1)
		for _, flag := range []string{"acute_stress", "sustained_load", "illness_signature", "recovery_debt", "missing_sleep_input", "stale_stress", "data_accruing", "activity_pending", "imputed_activity", "duration_only", "efficiency_unknown", "calibration_warmup", "energy_stale", "backfilled", "future_flag"} {
			bank := health.EnergyBank{Flags: []string{"acute_stress", flag}, Availability: "final"}
			var median float64
			var n int
			var direction string
			err := db.pool.QueryRow(ctx, paritySQL, now, zone, 50, 7, bank.Flags).Scan(&median, &n, &direction)
			if (err != nil && err != pgx.ErrNoRows) || (err == nil) != bank.SupportsCurrentEnergy("2026-04-02") {
				t.Fatalf("SQL and Go energy evidence disagree for %s: %v", flag, err)
			}
		}
	}
	for _, v := range []struct {
		days, bank int
		ok         bool
	}{{6, 50, false}, {10, 50, true}, {10, 49, false}} {
		var direction string
		var median float64
		var n int
		err := db.pool.QueryRow(ctx, sql, now, zone, v.bank, v.days).Scan(&median, &n, &direction)
		if !v.ok && err == pgx.ErrNoRows {
			continue
		}
		if !v.ok || err != nil || median != 60 || n != 7 || direction != "below" {
			t.Fatalf("comparison %+v %v %v %v", v, median, n, err)
		}
	}
	_, err := db.pool.Exec(ctx, `insert into daily_insight_narrative_slots(date,lang,slot,material_input_hash,provider_fingerprint,narrative_input_hash,narrative,generation_state)
 select '2026-04-02',l,'overall','m','f','n','{"insight":{"text":"What changed? Secret body.","fact_ids":["today_steps","unknown"]}}'::jsonb,'ready' from unnest(array['en','ru']) l`)
	if err != nil {
		t.Fatal(err)
	}
	in := health.AIInsightInput{Date: "2026-04-02", Slot: "overall", Locale: "ru", Facts: []health.DailyInsightNarrativeFact{{ID: "today_steps"}}}
	db.AddRecentInsightTopics(ctx, &in)
	if in.PreviousCard == nil || len(in.PreviousCard.Updated) != 0 || in.PreviousCard.Headline != "What changed?" || len(in.PreviousHeadlines) != 1 || in.PreviousHeadlines[0] != "What changed?" {
		t.Fatal("heading isolation")
	}
	if len(in.RecentTopics) != 1 || len(in.RecentTopics[0]) != 1 || in.RecentTopics[0][0] != "today_steps" {
		t.Fatal(in.RecentTopics)
	}
	in.Facts[0].Fresh = true
	in.Facts[0].Statement = "first"
	saved, _ := json.Marshal(cardFingerprints(in))
	if _, err := db.pool.Exec(ctx, `update daily_insight_narrative_slots set narrative=jsonb_set(narrative,'{fact_fingerprints}',$1::jsonb) where date='2026-04-02' and lang='ru' and slot='overall'`, string(saved)); err != nil {
		t.Fatal(err)
	}
	db.AddRecentInsightTopics(ctx, &in)
	if len(in.PreviousCard.Updated) != 0 {
		t.Fatal("unchanged fact")
	}
	in.Facts[0].Statement = "revised"
	db.AddRecentInsightTopics(ctx, &in)
	if strings.Join(in.PreviousCard.Updated, ",") != "today_steps" {
		t.Fatal("missed update")
	}
	in.Date = "2026-04-03"
	db.AddRecentInsightTopics(ctx, &in)
	if in.PreviousCard.Date != "2026-04-02" || len(in.PreviousCard.Updated) != 0 {
		t.Fatal("cross-day delta")
	}

}

func TestAIInsightBackgroundIntraday(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	now := time.Date(2026, 4, 2, 18, 30, 0, 0, time.UTC)
	sql := dbtmetrics.InsightTodaySQL(`(select t as ts_bucket,'2026-04-02' as date,bank,flags,6 as formula_version
 from (values ($1::timestamptz-interval '45 minutes',85,'{sustained_load}'::text[]),($1::timestamptz-interval '5 minutes',75,'{}'),($1::timestamptz-interval '3 hours',50,'{backfilled}'),($1::timestamptz+interval '2 hours',55,'{}')) v(t,bank,flags)) x`, `(select 'active_energy' metric_name,h as hour,'device' as source,val as avg_val from (values ('2026-04-02 10:00',20),('2026-04-02 15:00',35)) v(h,val)) a`)
	run := func(bank int, morning *int, activity, nap float64, covered bool) string {
		rows, err := db.pool.Query(context.Background(), sql, now, "Europe/Belgrade", bank, morning, activity, nap, 0.5, []time.Time{now.Add(-210 * time.Minute), now.Add(-150 * time.Minute), now.Add(-30 * time.Minute)}, []float64{90, 65, 99}, []bool{covered, covered, true}, 70., 10.)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var output string
		for rows.Next() {
			var id, msg string
			if err := rows.Scan(&id, &msg); err != nil {
				t.Fatal(err)
			}
			output += id + " " + msg + "\n"
		}
		if rows.Err() != nil {
			t.Fatal(rows.Err())
		}
		return output
	}
	morning := 90
	got := run(75, &morning, 55, 0.5, true)
	for _, part := range []string{"today_energy_path Recorded energy score decreased", "more than half", "today_load Highest recorded active energy among completed hours during afternoon", "today_stress", "crossed back", "today_rest", "stress_coverage Of 2 completed hours", "load_coverage Among 2 completed hours"} {
		if !strings.Contains(got, part) {
			t.Fatal(got)
		}
	}
	if got := run(74, nil, 65, 0, false); got != "" {
		t.Fatal(got)
	}
	sql = strings.Replace(sql, "(values ($1::timestamptz-interval '45 minutes'", "(values ($1::timestamptz-interval '55 minutes',70,'{}'::text[]),($1::timestamptz-interval '45 minutes'", 1)
	if got := run(75, &morning, 55, 0.5, true); !strings.Contains(got, "increased during evening; Recorded energy score decreased during evening") {
		t.Fatal(got)
	}
	sql = strings.Replace(sql, "interval '55 minutes'", "interval '110 minutes'", 1)
	if got := run(75, &morning, 55, 0.5, true); strings.Contains(got, "increased") {
		t.Fatal(got)
	}
}

func TestAIInsightHistoryLimitAppliesAfterCutoff(t *testing.T) {
	db, done := testDB(t)
	defer done()
	gridExec(t, db, `insert into grid_daily_readiness (date,raw_score,display_score,status,confidence,cap_reason,receipt,formula_version,rule_version,provisional,computed_at)
		select d,s,s,'ok','high','','{}',9,1,false,now() from (values('2026-01-10',60),('2026-01-11',70),('2026-01-12',80)) v(d,s)`)
	pts, err := db.readinessFromCacheThrough(t.Context(), 1, "2026-01-11")
	if err != nil || len(pts) != 1 || pts[0].Score != 70 {
		t.Fatal(err, pts)
	}
}

func TestOverviewUsesOnlyTodaysWorkoutComparison(t *testing.T) {
	w := session{card: health.WorkoutCard{Date: "2026-12-10"}, fact: health.DailyInsightNarrativeFact{Statement: "Сегодня · Ходьба · 19 мин."}, comparison: ". Сравнение с предыдущим занятием. Дистанция больше."}
	if s := w.overviewFact("2026-12-10").Statement; s != "Сегодня · Ходьба · 19 мин. Сравнение с предыдущим занятием. Дистанция больше." {
		t.Fatal(s)
	}
	if w.overviewFact("2026-12-11").Statement != w.fact.Statement || strings.Contains(w.fact.Statement, "Дистанция") {
		t.Fatal("comparison leaked outside the session day")
	}
}

func TestWorkoutWordingPreservesReferenceAndMissingSignals(t *testing.T) {
	less, equal, more := -1, 0, 1
	if s := workoutWording("Ходьба", 3, [4]*int{&equal, &more, nil, &more}); !strings.Contains(s, "сколько в среднем за три предыдущие прогулки") || !strings.Contains(s, "удалось пройти больше") || !strings.Contains(s, "пульс при этом был выше") {
		t.Fatal(s)
	}
	if s := workoutWording("Теннис", 5, [4]*int{&more, &less, nil, nil}); !strings.Contains(s, "дольше, чем в среднем за пять предыдущих игр") || !strings.Contains(s, "пульс при этом был ниже") {
		t.Fatal(s)
	}
	if s := workoutWording("Теннис", 4, [4]*int{&less, nil, nil, nil}); strings.Contains(s, "пульс") || !strings.Contains(s, "за четыре предыдущие игры") {
		t.Fatal(s)
	}
	if workoutWording("Теннис", 0, [4]*int{&more}) != "" || workoutWording("Теннис", 3, [4]*int{}) != "" {
		t.Fatal("unsupported comparison")
	}
}

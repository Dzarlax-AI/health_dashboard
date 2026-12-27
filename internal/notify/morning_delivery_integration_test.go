package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"health-receiver/internal/ai"
	"health-receiver/internal/health"
	"health-receiver/internal/storage"
	"health-receiver/internal/testdb"
)

type controlledMorningProvider struct {
	id               string
	entered, release chan struct{}
	calls            atomic.Int32
}

func (p *controlledMorningProvider) Descriptor() ai.ProviderDescriptor {
	return ai.ProviderDescriptor{ID: p.id, DefaultModel: "synthetic"}
}
func (p *controlledMorningProvider) ListModels(context.Context, string) ([]ai.Model, error) {
	return nil, nil
}
func (p *controlledMorningProvider) Generate(ctx context.Context, _ ai.ProviderConfig, req ai.GenerationRequest) (ai.GenerationResult, error) {
	if p.calls.Add(1) == 1 {
		close(p.entered)
		select {
		case <-p.release:
		case <-ctx.Done():
			return ai.GenerationResult{}, ctx.Err()
		}
	}
	return ai.GenerationResult{Text: `{"text":"There has been no night this short for weeks."}`}, nil
}

var morningDeliveryTestSequence atomic.Int32

// storeUsualSleep stores the usual duration of every saved night, as the calculation of
// grid_sleep_days does. The rows are older than the nights, so readers keep their state.
func storeUsualSleep(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into grid_sleep_days (date, source, night_hours, usual_hours, nap_hours, total_hours, provisional, rule_version, computed_at)
		select n.wake_date, n.source, n.duration_hours, (select percentile_cont(0.5) within group (order by p.duration_hours) from completed_night_sleep p
			where p.source = n.source and p.wake_date < n.wake_date and p.wake_date::date >= n.wake_date::date - 28 having count(*) >= 10), 0, n.duration_hours, false, 1, '2000-01-01'
		from completed_night_sleep n on conflict (date) do update set night_hours = excluded.night_hours, usual_hours = excluded.usual_hours`); err != nil {
		t.Fatal(err)
	}
}

func TestMorningDeliveryWaitsForCurrentAIAndDoesNotWaitForCheckin(t *testing.T) {
	dsn := testdb.DSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	schema := testdb.SchemaName("notify_morning_delivery")
	bootstrap, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer bootstrap.Close()
	if err := testdb.CreateSchema(ctx, bootstrap, schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := testdb.DropSchema(context.Background(), bootstrap, schema); err != nil {
			t.Error(err)
		}
	}()
	pool, err := testdb.NewPool(ctx, dsn, schema)
	if err != nil {
		t.Fatal(err)
	}
	db := storage.NewFromPool(pool)
	defer db.Close()
	if err := db.EnsureAllTables(); err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateSchemaContract(); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSettings(map[string]string{"timezone": "UTC", "sleep_duration_comparison_enabled": "true"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	today := now.Format("2006-01-02")
	if _, err := pool.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,sample_count,min_val,max_val) VALUES('step_count',$1,'synthetic',10,1,10,10)`, today+" 08"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO daily_scores(date,sleep_total,hrv_avg,steps) VALUES($1,6.8,55,10)`, today); err != nil {
		t.Fatal(err)
	}
	// Readiness needs at least two components, each against its own baseline.
	if _, err := pool.Exec(ctx, `INSERT INTO daily_scores(date,sleep_total,hrv_avg,rhr_avg,steps)
		SELECT ($1::date - g)::text, 7.5, 50 + (g % 3), 55 + (g % 2), 8000 FROM generate_series(1,30) g`, today); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE daily_scores SET rhr_avg=55 WHERE date=$1`, today); err != nil {
		t.Fatal(err)
	}
	night := health.CompletedNightSleep{WakeDate: today, DurationHours: 6.8, Source: "synthetic", SourceEpoch: "synthetic", InputHash: "night-1", AlgorithmVersion: "v1", CaptureCompleteness: health.NightCaptureComplete, DurationAssessment: health.NightDurationPlausible, FinalizationState: health.NightFinalProvisional, ClaimEligibility: health.NightClaimIneligible, ObservedAt: now}
	if err := db.SaveCompletedNightSleep(ctx, night, nil); err != nil {
		t.Fatal(err)
	}
	for offset := 1; offset <= 7; offset++ {
		prior := night
		prior.WakeDate = now.AddDate(0, 0, -offset).Format(time.DateOnly)
		prior.ObservedAt = now.AddDate(0, 0, -offset)
		// The reference is the median of these nights (7.0 ×3, 7.5, 8.0 ×3 → 7.5): the night 7 days back is the
		// middle one, so correcting it below moves the reference.
		prior.DurationHours, prior.InputHash = 7.5, prior.WakeDate
		if offset <= 3 {
			prior.DurationHours = 7.0
		} else if offset <= 6 {
			prior.DurationHours = 8.0
		}
		prior.FinalizationState, prior.ClaimEligibility = health.NightFinalFinal, health.NightClaimEligible
		if err := db.SaveCompletedNightSleep(ctx, prior, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Formula 5 scores night vitals (never day averages): a night per day for the baseline window, a heart rate
	// point every 5 minutes and four SDNN points per night.
	const days = `WITH days AS (SELECT d::date AS day, ($1::date - d::date) AS back FROM generate_series($1::date - 30, $1::date, interval '1 day') d)`
	for _, q := range []string{
		days + ` INSERT INTO completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,
			duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version,covered_interval_start,covered_interval_end)
			SELECT day::text,7.5,'synthetic','synthetic','n'||day,'complete','plausible','provisional','ineligible',now(),'v1',
			((day-1)::text||' 12:00:00+00')::timestamptz,(day::text||' 12:00:00+00')::timestamptz FROM days WHERE back > 7
			ON CONFLICT DO NOTHING`,
		days + ` INSERT INTO completed_sleep_episode(episode_id,wake_date,start_at,end_at,source,source_epoch,input_hash,coverage_generation,capture_state,duration_assessment,observed_at)
			SELECT 'ep'||day,day::text,((day-1)::text||' 23:00:00+00')::timestamptz,(day::text||' 06:00:00+00')::timestamptz,
			'synthetic','synthetic','h','g','complete','plausible',now() FROM days`,
		days + `, rec AS (INSERT INTO health_records(automation_name,content_type,payload) VALUES('synthetic','application/json','{}') RETURNING id)
			INSERT INTO metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
			SELECT 'heart_rate', to_char(ts,'YYYY-MM-DD HH24:MI:SS')||' +0000','synthetic','count/min',
			52 + ((extract(epoch from ts)::bigint / 300) % 7) - 3 + (k.back % 3), 'live','ok', rec.id
			FROM days k CROSS JOIN rec
			CROSS JOIN LATERAL generate_series((k.day-1)::timestamp + time '23:05', k.day::timestamp + time '05:55', interval '5 minutes') ts`,
		days + `, s AS (SELECT to_char(k.day::timestamp + (h || ' hours')::interval, 'YYYY-MM-DD HH24:MI:SS')||' +0000' AS date,
				(50 + (k.back % 3) + (floor(h::numeric)::int % 3))::real AS qty
			FROM days k CROSS JOIN unnest(array['0.5','2','3.5','5']) h),
			rec AS (INSERT INTO health_records(automation_name,content_type,payload)
			SELECT 'synthetic','application/json', jsonb_build_object('data',jsonb_build_object('metrics',jsonb_build_array(
				jsonb_build_object('name','heart_rate_variability','units','ms','data',
				(SELECT jsonb_agg(jsonb_build_object('date',s.date,'source','synthetic','qty',s.qty,'method','sdnn')) FROM s)))))::text
			RETURNING id)
			INSERT INTO metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
			SELECT 'heart_rate_variability', s.date,'synthetic','ms',s.qty,'live','ok', rec.id FROM s CROSS JOIN rec`,
	} {
		if _, err := pool.Exec(ctx, q, today); err != nil {
			t.Fatalf("seed night vitals: %v", err)
		}
	}
	db.SetInsightClockForTest(time.Date(now.Year(), now.Month(), now.Day(), 13, 10, 0, 0, time.UTC))
	// The facts of the day: a month of ordinary nights and a short last one.
	for _, q := range []string{
		`insert into grid_device_nights (date, channel, source, epoch, value, provisional, rule_version, computed_at)
			select to_char($1::text::date - n,'YYYY-MM-DD'),'sleep','synthetic','e',case when n = 0 then 4.5 else 7.5 end,false,1,now() from generate_series(0,28) n`,
		`insert into grid_daily_nights (date, hr_baseline, hrv_baseline, resp_points, spo2_points, wrist_points, sleep_hours, rule_version, provisional, computed_at)
			select to_char($1::text::date - n,'YYYY-MM-DD'),'{}','{}','{}','{}','{}',7.5,1,false,now() from generate_series(0,28) n`,
		`insert into grid_lead_device (date, role, source, reason, auto_source, candidate_days, rule_version, computed_at)
			select to_char($1::text::date - n,'YYYY-MM-DD'),'night','synthetic','auto','synthetic',0,1,now() from generate_series(0,28) n`,
		`insert into grid_hourly_composites (date, local_hour, hour_utc, steps_so_far, energy_bank, flags, computed_at)
			select $1,h,$1::text::date + h * interval '1 hour',100*h,60,'{}',now() from generate_series(4,13) h`,
		`insert into grid_hourly_conclusions (date, local_hour, kind, part, reasons, night_partial, has_data, rule_version, computed_at)
			select $1,h,'easy','day','{night_short}',false,true,1,now() from generate_series(0,23) h`,
	} {
		if _, err := pool.Exec(ctx, q, today); err != nil {
			t.Fatalf("seed day facts: %v", err)
		}
	}
	if _, err := pool.Exec(ctx, "ANALYZE"); err != nil { // the night macro needs planner statistics on fresh tables
		t.Fatal(err)
	}
	storeUsualSleep(t, pool)
	briefing, err := db.GetHealthBriefing("en")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	fallback, blocks, err := db.MorningReportEvidence(ctx, storage.AIConfig{}, "en", today, briefing)
	t.Logf("morning evidence with comparison and AI disabled: %s", time.Since(started))
	if err != nil || len(blocks) != 0 || fallback.Comparison == nil || *fallback.Comparison.DeltaMinutes != -42 {
		t.Fatalf("fallback comparison: %+v, blocks=%d, err=%v", fallback.Comparison, len(blocks), err)
	}
	plain := formatMorning(briefing, nil, "en", time.UTC, freshness{}, false, fallback)
	if !strings.Contains(plain, "-42 min") || strings.Contains(plain, "Preliminary record") {
		t.Fatal("the report lost the comparison or calls a finished night preliminary: " + plain)
	}
	provider := &controlledMorningProvider{id: fmt.Sprintf("notify-morning-test-%d", morningDeliveryTestSequence.Add(1)), entered: make(chan struct{}), release: make(chan struct{})}
	ai.RegisterProvider(provider)
	aiCfg := storage.AIConfig{Provider: provider.id, Providers: map[string]storage.AIProviderSettings{provider.id: {APIKey: "synthetic-only"}}}
	cfg := Config{Timezone: "UTC", Lang: "en", AIConfig: aiCfg}
	assertPending := func() {
		t.Helper()
		history, _, created, reason, err := PublishMorningSmartOpts(db, cfg, MorningSendOpts{Force: true, RequireAI: true})
		if err != nil || history != nil || created || reason != "ai_pending" {
			t.Fatalf("cold/stale publish: created=%v reason=%s err=%v", created, reason, err)
		}
		var count int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM inbox_items WHERE kind='morning_report'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatal("pending AI published a morning card")
		}
	}
	assertPending()
	db.EnsureTodayAIInsightAsyncContext(ctx, aiCfg, "en")
	select {
	case <-provider.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("provider did not enter")
	}
	if _, _, _, err := db.EnsureCanonicalCheckinPrompt(ctx, today, now, CheckinPromptExpiry(now)); err != nil {
		t.Fatal(err)
	}
	assertPending()
	// Every finished night of the month counts in the reference. Corrected to 8.0, the nights from a week ago
	// on move the median from 7.5 to 8.0, so the 6.8 h night is 72 minutes below it.
	weekAgo := now.AddDate(0, 0, -7).Format(time.DateOnly)
	if _, err := pool.Exec(ctx, "UPDATE completed_night_sleep SET duration_hours=8 WHERE wake_date<=$1", weekAgo); err != nil {
		t.Fatal(err)
	}
	storeUsualSleep(t, pool)
	close(provider.release)
	waitDone := func() {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for db.AIRegenInFlight("en") && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if db.AIRegenInFlight("en") {
			t.Fatal("generation did not finish")
		}
	}
	waitDone()
	assertPending() // The completed bundle described the previous input.
	db.EnsureTodayAIInsightContext(ctx, aiCfg, "en")
	_, _, created, _, err := PublishMorningSmartOpts(db, cfg, MorningSendOpts{Force: true, RequireAI: true})
	if err != nil || !created {
		t.Fatalf("current AI publish: created=%v err=%v", created, err)
	}
	_, _, created, _, err = PublishMorningSmartOpts(db, cfg, MorningSendOpts{Force: true, RequireAI: true})
	if err != nil || created {
		t.Fatalf("duplicate publish: created=%v err=%v", created, err)
	}
	items, err := db.ListReportHistory(ctx, storage.ReportHistoryQuery{Kind: "morning", From: today, To: today, Limit: 10})
	if err != nil || len(items) != 1 {
		t.Fatalf("morning archive count=%d error=%v", len(items), err)
	}
	detail, err := db.GetReportHistory(ctx, items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var archived struct {
		Sleep health.MorningReportSleep `json:"sleep"`
	}
	if err := json.Unmarshal(detail.Context, &archived); err != nil {
		t.Fatal(err)
	}
	fact := archived.Sleep.Comparison
	current := db.GetSleepDurationComparison(ctx, today)
	if fact == nil || current == nil || fact.FactVersion != current.FactVersion || fact.DeltaMinutes == nil || *fact.DeltaMinutes != -72 ||
		*fact.EligibleNights != 28 || fact.Finalization != health.NightFinalFinal ||
		!strings.Contains(detail.PlainBody, "-72 min") {
		t.Fatalf("prepared variants disagreed with shared comparison: %+v", fact)
	}
	if _, err := pool.Exec(ctx, "UPDATE completed_night_sleep SET duration_hours=7.5 WHERE wake_date<=$1", weekAgo); err != nil {
		t.Fatal(err)
	}
	storeUsualSleep(t, pool)
	current = db.GetSleepDurationComparison(ctx, today)
	if current.FactVersion == fact.FactVersion || *current.DeltaMinutes != -42 {
		t.Fatalf("correction did not create a new comparison: %+v", current)
	}
	unchanged, err := db.GetReportHistory(ctx, items[0].ID)
	if err != nil || string(unchanged.Context) != string(detail.Context) ||
		unchanged.PlainBody != detail.PlainBody {
		t.Fatalf("late correction rewrote prior archive: %v", err)
	}
	revision, err := evaluateSleepAnalysisUpdate(ctx, db, cfg, now, func() (*health.BriefingResponse, error) {
		return db.GetHealthBriefing("en")
	})
	if err != nil || revision != nil {
		t.Fatalf("historical correction triggered analysis revision: %v %v", revision, err)
	}

	row, err := db.GetCanonicalTodayCheckin(today)
	if err != nil || row == nil || row.Status != storage.CheckinStatusPrompted {
		t.Fatalf("report depended on answering check-in: %#v %v", row, err)
	}
	// Two bundles, one note: its meaning is the same for both inputs.
	if provider.calls.Load() != 1 {
		t.Fatalf("provider_calls=%d; want one note", provider.calls.Load())
	}
}

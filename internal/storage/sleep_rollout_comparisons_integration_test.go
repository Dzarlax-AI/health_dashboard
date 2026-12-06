package storage

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"health-receiver/internal/health"
)

// seedReadinessHistory writes 45 days of ordinary HRV, RHR and sleep inputs
// ending today, plus the daily cache rows and one step hour the briefing needs.
// Legacy sleep is 7, 7.25 or 7.5 hours; owned rollout nights in the fixtures
// are 2 hours (projection) or 7 hours (legacy preparation), so a served value
// is always distinguishable from the legacy one.
func (f *eligibilityFixture) seedReadinessHistory() {
	f.t.Helper()
	f.exec(`WITH r AS (INSERT INTO health_records(content_type,payload,processing_status)
		VALUES ('application/json','{}','complete') RETURNING id)
		INSERT INTO metric_points(health_record_id,metric_name,units,date,qty,source,quality)
		SELECT r.id,v.metric,v.units,to_char($1::date-n,'YYYY-MM-DD')||' 07:00:00 +0000',v.qty,'Synthetic Watch','ok'
		FROM r, generate_series(0,44) n CROSS JOIN LATERAL (VALUES
		('heart_rate_variability','ms',(50+n%5)::float8),('resting_heart_rate','bpm',(60+n%4)::float8),
		('sleep_total','hr',(7+(n%3)*0.25)::float8)) v(metric,units,qty)`, f.day(0))
	f.exec(`INSERT INTO daily_scores(date,hrv_avg,rhr_avg,sleep_total)
		SELECT to_char($1::date-n,'YYYY-MM-DD'),(50+n%5)::float8,(60+n%4)::float8,(7+(n%3)*0.25)::float8
		FROM generate_series(0,44) n ON CONFLICT (date) DO NOTHING`, f.day(0))
	f.exec(`INSERT INTO hourly_metrics(metric_name,hour,source,avg_val,sample_count,min_val,max_val)
		VALUES('step_count',$1,'synthetic',10,1,10,10)`, f.day(0)+" 08")
}

func explanationWithoutClock(e *health.ReadinessExplanation) health.ReadinessExplanation {
	out := *e
	out.AsOf = ""
	return out
}

// A projected date and a 30-day baseline that mixes projected and legacy
// dates: the comparisons take every date's sleep from the path that answers
// it. The result equals the legacy explanation over inputs in which the
// projected nights were the ordinary readings.
func TestReadinessExplanationComparisonsReadProjectedSleep(t *testing.T) {
	f := newEligibilityFixture(t)
	f.seedReadinessHistory()
	f.readyRevisionBound() // days -2..0 owned with 2 hours
	db := f.projectionDB(t)
	ctx := context.Background()
	in := explanationInput(f.day(0), nil)
	plain := &DB{pool: f.admin}

	off, err := plain.buildMorningReadinessExplanation(ctx, in, "", "", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var on *health.ReadinessExplanation
	handled, trace, err := db.readSleepRolloutSnapshotTraced(ctx, false, func(unit *DB, publication SleepRolloutPublication) error {
		unit.comparisonSleep = &publication
		var err error
		on, err = unit.buildMorningReadinessExplanation(ctx, in, "", "", time.UTC)
		return err
	})
	if err != nil || !handled {
		t.Fatalf("handled=%v err=%v", handled, err)
	}
	if trace.Path != ServingPathMixed || trace.Dates[f.day(-1)] != ServingPathProjection ||
		trace.Dates[f.day(-2)] != ServingPathProjection || trace.Dates[f.day(-3)] != ServingPathLegacy ||
		trace.Dates[f.day(-59)] != ServingPathLegacy {
		t.Fatalf("trace %+v", trace)
	}
	if reflect.DeepEqual(explanationWithoutClock(off), explanationWithoutClock(on)) {
		t.Fatal("projected nights did not reach the comparisons")
	}

	// The same comparisons with the projected nights as ordinary readings.
	f.exec(`UPDATE metric_points SET qty=2 WHERE metric_name='sleep_total' AND SUBSTRING(date,1,10) IN ($1,$2)`, f.day(-2), f.day(-1))
	equivalent, err := plain.buildMorningReadinessExplanation(ctx, in, "", "", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(explanationWithoutClock(equivalent), explanationWithoutClock(on)) {
		a, _ := json.Marshal(explanationWithoutClock(equivalent))
		b, _ := json.Marshal(explanationWithoutClock(on))
		t.Fatalf("served comparisons differ from the equivalent legacy inputs:\nwant %s\ngot  %s", a, b)
	}
	if on.Baseline == nil || on.PreviousDay == nil || on.Baseline.N < 28 {
		t.Fatalf("comparisons missing: %+v", on)
	}

	// The rollout briefing hands its reader to the explanation: only the
	// comparisons read dates older than the 31-day reader window.
	f.setting(readinessExplanationSetting, "true")
	_, handled, trace, err = db.sleepRolloutBriefingTraced("en", false)
	if err != nil || !handled || trace.Dates[f.day(-45)] != ServingPathLegacy || trace.Dates[f.day(-1)] != ServingPathProjection {
		t.Fatalf("briefing comparisons did not use the rollout reader: handled=%v err=%v dates=%d", handled, err, len(trace.Dates))
	}
}

// A projected date whose result is not ready answers with no sleep, as the
// served readiness does; the date leaves the history inputs instead of
// falling back to the legacy reading.
func TestReadinessExplanationOwnedDateWithoutReadyResultHasNoSleep(t *testing.T) {
	f := newEligibilityFixture(t)
	f.seedReadinessHistory()
	f.projection(-2, 0, "watch")
	f.ownedDay(-2, true)
	f.ownedDay(-1, false)
	f.ownedDay(0, true)
	db := f.projectionDB(t)
	ctx := context.Background()
	sleepMap := map[string]float64{f.day(-1): 7, f.day(-2): 7, f.day(-3): 7}
	if _, err := db.withSleepRolloutPublication(ctx, func(unit *DB, publication SleepRolloutPublication) error {
		return unit.overlayServedSleep(ctx, publication, sleepMap, f.day(-3), f.day(-1))
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := sleepMap[f.day(-1)]; ok || sleepMap[f.day(-2)] != 2 || sleepMap[f.day(-3)] != 7 {
		t.Fatalf("overlay %v", sleepMap)
	}
}

// With serve off the briefing explanation is identical to the one a tenant
// outside the rollout gets: no rollout state, a prepared projection without
// the process flag, and a rolled-back legacy publication.
func TestReadinessExplanationComparisonsUnchangedWithServeOff(t *testing.T) {
	for _, state := range []string{"prepare", "projection_flag_off", "rolled_back"} {
		t.Run(state, func(t *testing.T) {
			f := newEligibilityFixture(t)
			f.seedReadinessHistory()
			f.setting(readinessExplanationSetting, "true")
			t.Setenv("HEALTH_SLEEP_V2_ENABLED", "1")
			t.Setenv("HEALTH_SLEEP_SERVE_ENABLED", "1")
			t.Setenv("HEALTH_SLEEP_GO_PROJECTION_ENABLED", "")
			db := &DB{pool: f.admin, sleepRolloutTenant: true}
			switch state {
			case "prepare":
				f.setting(SleepRolloutModeSetting, "prepare")
			case "projection_flag_off":
				f.projection(-2, 0, "watch")
				for offset := -2; offset <= 0; offset++ {
					f.ownedDay(offset, true)
				}
			case "rolled_back":
				f.legacy(-2, -2)
				f.switchAndExpect(db, true, f.day(-2), f.day(0), RolloutModePrepare, RolloutModeServe)
				f.switchAndExpect(db, false, f.day(-2), f.day(0), RolloutModeServe, RolloutModeOff)
			}
			want, err := (&DB{pool: f.admin}).GetHealthBriefing("en")
			if err != nil || want.ReadinessExplanation == nil {
				t.Fatalf("legacy explanation missing: %v", err)
			}
			got, err := db.GetHealthBriefing("en")
			if err != nil || got.ReadinessExplanation == nil {
				t.Fatalf("rollout explanation missing: %v", err)
			}
			if !reflect.DeepEqual(explanationWithoutClock(want.ReadinessExplanation), explanationWithoutClock(got.ReadinessExplanation)) {
				t.Fatal("explanation changed with serve off")
			}
		})
	}
}

func (f *eligibilityFixture) completedNight(day int, hours float64) {
	f.t.Helper()
	f.completedNightFrom(day, hours, "watch")
}

// completedNightFrom records a final, eligible night of source; the reference
// averages only nights of the compared night's source.
func (f *eligibilityFixture) completedNightFrom(day int, hours float64, source string) {
	f.t.Helper()
	f.exec(`INSERT INTO completed_night_sleep(wake_date,duration_hours,source,source_epoch,input_hash,capture_completeness,
		duration_assessment,finalization_state,claim_eligibility,observed_at,algorithm_version)
		VALUES ($1,$2,$4,'initial','h'||$1,'complete','plausible','final','eligible',now(),$3)
		ON CONFLICT (wake_date) DO UPDATE SET duration_hours=excluded.duration_hours,source=excluded.source`,
		f.day(day), hours, CompletedNightSleepAlgorithmVersion, source)
}

func TestSleepDurationComparisonAgreesWithServedNights(t *testing.T) {
	f := newEligibilityFixture(t)
	f.setting(sleepComparisonSetting, "true")
	for day := -20; day <= -3; day++ {
		f.completedNight(day, 7)
	}
	f.completedNight(-2, 2)
	f.completedNight(-1, 2)
	f.completedNight(0, 2)
	ctx := context.Background()
	plain := &DB{pool: f.admin}
	rollout := f.projectionDB(t)
	strip := func(c *health.SleepDurationComparison) health.SleepDurationComparison {
		out := *c
		out.ObservedAt = nil
		return out
	}

	// Serve off: no rollout state answers exactly as before.
	f.setting(SleepRolloutModeSetting, "prepare")
	want := plain.GetSleepDurationComparison(ctx, f.day(0))
	if want == nil || want.Status != health.SleepComparisonAvailable || *want.DurationMinutes != 120 {
		t.Fatalf("fixture comparison %+v", want)
	}
	if got := rollout.GetSleepDurationComparison(ctx, f.day(0)); !reflect.DeepEqual(strip(want), strip(got)) {
		t.Fatalf("serve off changed the comparison: %+v", got)
	}

	// Projected nights equal to the recorded nights keep the comparison.
	f.readyRevisionBound() // days -2..0 owned with 2 hours
	if got := rollout.GetSleepDurationComparison(ctx, f.day(0)); !reflect.DeepEqual(strip(want), strip(got)) {
		t.Fatalf("agreeing projection changed the comparison: %+v", got)
	}

	// The compared night disagrees with the projected night.
	f.completedNight(0, 7)
	if got := plain.GetSleepDurationComparison(ctx, f.day(0)); got.Status != health.SleepComparisonAvailable {
		t.Fatalf("legacy comparison %+v", got)
	}
	if got := rollout.GetSleepDurationComparison(ctx, f.day(0)); got.Status != health.SleepComparisonUnavailable || got.DurationMinutes != nil {
		t.Fatalf("disagreeing night must be unavailable: %+v", got)
	}

	// A disagreeing night the reference excludes (another source) does not
	// make the comparison unavailable.
	f.completedNight(0, 2)
	f.completedNightFrom(-1, 7, "old ring")
	want = plain.GetSleepDurationComparison(ctx, f.day(0))
	if want.Status != health.SleepComparisonAvailable {
		t.Fatalf("legacy comparison with an excluded night %+v", want)
	}
	if got := rollout.GetSleepDurationComparison(ctx, f.day(0)); !reflect.DeepEqual(strip(want), strip(got)) {
		t.Fatalf("an excluded night must not block the comparison: %+v", got)
	}

	// A reference night disagrees with the projected night.
	f.completedNight(-1, 7)
	if got := rollout.GetSleepDurationComparison(ctx, f.day(0)); got.Status != health.SleepComparisonUnavailable {
		t.Fatalf("disagreeing reference night must be unavailable: %+v", got)
	}
	// A date outside the owned window keeps its legacy comparison.
	if got, want := rollout.GetSleepDurationComparison(ctx, f.day(-40)), plain.GetSleepDurationComparison(ctx, f.day(-40)); !reflect.DeepEqual(strip(want), strip(got)) {
		t.Fatalf("unowned date changed: %+v", got)
	}
}

// A disabled pilot answers nil before any rollout state is read, even when
// that state cannot be decoded.
func TestSleepDurationComparisonDisabledIgnoresRolloutState(t *testing.T) {
	f := newEligibilityFixture(t)
	f.setting(SleepRolloutModeSetting, "prepare")
	f.setting(sleepRolloutPublicationSetting, "{malformed")
	rollout := f.projectionDB(t)
	if got := rollout.GetSleepDurationComparison(context.Background(), f.day(0)); got != nil {
		t.Fatalf("disabled pilot must stay nil: %+v", got)
	}
	f.setting(sleepComparisonSetting, "true")
	if got := rollout.GetSleepDurationComparison(context.Background(), f.day(0)); got == nil || got.Status != health.SleepComparisonUnavailable {
		t.Fatalf("enabled pilot with unreadable rollout state must be unavailable: %+v", got)
	}
}

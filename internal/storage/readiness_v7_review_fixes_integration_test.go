package storage

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// Codex review of the stage 5 PR: three cases pinned here.

// headline_v3: removing yesterday's night must not turn a jump the day-over-day check rejected into a
// single_deviation (rule 7). headline_v2 skipped that check when D-1 was missing.
func TestHeadlineV3MissingYesterdayAddsNoDeviation(t *testing.T) {
	base := altNights(54.6, 55.4, 2, 20)
	full := nightsAt(watchCohort, with(base, 0, 60, 1, 50)) // +20 % vs yesterday: rejected
	thin := nightsAt(watchCohort, with(base, 0, 60))        // yesterday missing
	in := health.HeadlineNightSeries{Date: headlineV2Date, NightHR: full, Sleep: sleepSeries(7.5)}
	if v := runHeadlineV3(t, in); v.Key == "single_deviation" || v.Key == "stress" {
		t.Fatalf("precondition: the 20 %% jump must be rejected, got %q %v", v.Key, v.Metrics)
	}
	in.NightHR = thin
	db := &DB{pool: macroParityPool(t)}
	if v2, err := headlineNightVerdictWith(context.Background(), db.pool, headlineNightV2Query, in); err != nil || v2.Key != "single_deviation" {
		t.Fatalf("precondition: headline_v2 raises single_deviation without yesterday, got %q %v", v2.Key, err)
	}
	if v := runHeadlineV3(t, in); v.Key == "single_deviation" || v.Key == "stress" {
		t.Fatalf("missing yesterday raised %q %v", v.Key, v.Metrics)
	}
}

// The morning explanation of formula 7 uses the floored heart-rate z terms (they add up to rhr_z, so the
// explanation verifies), and a stale baseline is shown without a center, as the monitor shows it.
func TestReadinessV7ExplanationFloorAndStale(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hr := map[int]float64{0: 57.5}
	hrv := map[int]float64{0: 41}
	for age := 7; age <= 29; age++ {
		hr[age] = 55 + 0.4*float64(age%2) // SD 0.2 bpm: floored z differs from the raw one
		hrv[age] = 45 + float64(age%5)
	}
	for age := 1; age <= 6; age++ {
		hr[age], hrv[age] = 56, 44
	}
	e, err := db.buildMorningReadinessExplanation(t.Context(), v7Input(hr, hrv), "", "none", time.UTC)
	if err != nil {
		t.Fatalf("floored heart-rate explanation: %v", err)
	}
	if err := health.VerifyReadinessExplanation(*e); err != nil {
		t.Fatal(err)
	}

	// Heart rate stale (nights D-29..D-21 only), HRV fresh.
	stale := map[int]float64{0: 58}
	for age := 21; age <= 29; age++ {
		stale[age] = 54 + float64(age%3)
	}
	e, err = db.buildMorningReadinessExplanation(t.Context(), v7Input(stale, hrv), "", "none", time.UTC)
	if err != nil {
		t.Fatalf("stale heart-rate explanation: %v", err)
	}
	for _, b := range e.Baselines {
		if b.Key == "rhr" && (b.State != "insufficient_observations" || b.Center != nil || b.Spread != nil) {
			t.Fatalf("stale heart-rate baseline shown as %+v", b)
		}
		if b.Key == "hrv" && (b.State != "valid" || b.Center == nil) {
			t.Fatalf("fresh HRV baseline shown as %+v", b)
		}
	}
}

// Stress headline (science audit stress §3.15, deferred from the illness/stress PR to formula 7): two sleep
// signals alone are no longer stress, an autonomic signal (night heart rate or HRV) is required.
func TestHeadlineV3StressNeedsAutonomicSignal(t *testing.T) {
	hrvCohort := watchCohort
	hrvCohort.Method = "sdnn"
	awake := 0.8
	hr := nightsAt(watchCohort, with(altNights(54, 56, 1, 20), 0, 55))
	hrv := nightsAt(hrvCohort, with(altNights(48, 52, 1, 20), 0, 50))
	in := health.HeadlineNightSeries{Date: headlineV2Date, NightHR: hr, NightHRV: hrv, Sleep: sleepSeries(5.5), Awake: &awake}
	db := &DB{pool: macroParityPool(t)}
	v2, err := headlineNightVerdictWith(context.Background(), db.pool, headlineNightV2Query, in)
	if err != nil {
		t.Fatal(err)
	}
	if v2.Key != "stress" {
		t.Fatalf("precondition: headline_v2 calls short sleep + long awake stress, got %q", v2.Key)
	}
	if v3 := runHeadlineV3(t, in); v3.Key == "stress" {
		t.Fatalf("sleep-only signals raised stress: %v", v3.Metrics)
	}
	// Night heart rate +6 bpm with the short sleep: one autonomic signal, stress again.
	in.NightHR = nightsAt(watchCohort, with(altNights(54, 56, 1, 20), 0, 61))
	if v3 := runHeadlineV3(t, in); v3.Key != "stress" {
		t.Fatalf("heart rate + short sleep must be stress, got %q", v3.Key)
	}
}

// Formula 7 drops the 65 cap of the stress headline; sleep_debt keeps it, formula 6 replays its stress cap.
func TestReadinessV7NoStressHeadlineCap(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hr := map[int]float64{0: 54}
	hrv := map[int]float64{0: 50}
	for age := 1; age <= 29; age++ {
		hr[age] = 55 + float64(age%3)
		hrv[age] = 45 + float64(age%5)
	}
	in := v7Input(hr, hrv)
	forced := func(key string) func(string) string {
		return func(string) string { return `select case_id, '` + key + `'::text as headline from raw_inputs` }
	}
	run := func(sql string) (int, string) {
		payload, _ := json.Marshal([]readinessScoreInput{in})
		var display *int
		var reason string
		if err := db.pool.QueryRow(t.Context(), sql+` select display_score, coalesce(cap_reason,'') from scores`,
			json.RawMessage(payload), "morning").Scan(&display, &reason); err != nil {
			t.Fatal(err)
		}
		if display == nil {
			t.Fatal("no score")
		}
		return *display, reason
	}
	if d, r := run(readinessNightScoresSQL(forced("stress"), dbtmetrics.ReadinessScoreV6SQL)); d != 65 || r != "stress_headline" {
		t.Fatalf("precondition: formula 6 caps the stress headline at 65, got %d %q", d, r)
	}
	if d, r := run(readinessNightScoresSQL(forced("stress"), dbtmetrics.ReadinessScoreV7SQL)); d <= 65 || r != "" {
		t.Fatalf("formula 7 capped the stress headline: %d %q", d, r)
	}
	if d, r := run(readinessNightScoresSQL(forced("sleep_debt"), dbtmetrics.ReadinessScoreV7SQL)); d != 65 || r != "sleep_debt_headline" {
		t.Fatalf("formula 7 sleep_debt cap: %d %q", d, r)
	}
}

// Rule 7 for the stress headline: a stress day with short sleep keeps the sleep-debt cap, so removing the night
// of D (stress gone, sleep_debt left) cannot add a cap the full data did not have.
func TestReadinessV7StressWithSleepDebtThinning(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hr := map[int]float64{0: 60}
	hrv := map[int]float64{0: 70}
	for age := 1; age <= 29; age++ {
		hr[age] = 50 + 2*float64(age%5) // mean ~54, SD ~2.8
		hrv[age] = 45 + float64(age%5)
	}
	full := v7Input(hr, hrv)
	short := 5.8
	full.HeadlineSleep[0] = &short
	thin := v7Input(without(hr, 0), hrv) // the heart-rate night of D is missing: no autonomic signal
	thin.HeadlineSleep[0] = &short
	type res struct {
		display *int
		reason  string
	}
	run := func(in readinessScoreInput) res {
		payload, _ := json.Marshal([]readinessScoreInput{in})
		var r res
		if err := db.pool.QueryRow(t.Context(), readinessScoresV7SQL+` select display_score, coalesce(cap_reason,'') from scores`,
			json.RawMessage(payload), "morning").Scan(&r.display, &r.reason); err != nil {
			t.Fatal(err)
		}
		return r
	}
	f, th := run(full), run(thin)
	key, err := headlineNightVerdictSQL(t.Context(), db.pool, health.HeadlineNightSeries{Date: v7Day, NightHR: full.NightHR,
		NightHRV: full.NightHRV, Sleep: full.HeadlineSleep, Awake: full.HeadlineAwake})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("full: headline %q display %v %q; thin: display %v %q", key.Key, deref(f.display), f.reason, deref(th.display), th.reason)
	if key.Key != "stress" {
		t.Fatalf("precondition: the full day is a stress headline, got %q", key.Key)
	}
	if f.reason != "sleep_debt_headline" {
		t.Fatalf("stress with short sleep must keep the sleep-debt cap, got %v %q", deref(f.display), f.reason)
	}
	if th.reason != "" && th.reason != f.reason {
		t.Fatalf("thinning added the cap %q", th.reason)
	}
}

func without(m map[int]float64, k int) map[int]float64 {
	out := map[int]float64{}
	for a, v := range m {
		if a != k {
			out[a] = v
		}
	}
	return out
}

func deref(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

// Sleep too: removing yesterday's sleep must not turn a rejected day-over-day jump into a deviation.
func TestHeadlineV3MissingYesterdaySleepAddsNoDeviation(t *testing.T) {
	sleep := make([]*float64, 30)
	for i := range sleep {
		v := 7.5 + 0.5*float64(i%2)
		sleep[i] = &v
	}
	today, yesterday := 7.0, 2.5
	sleep[0], sleep[1] = &today, &yesterday
	in := health.HeadlineNightSeries{Date: headlineV2Date, Sleep: sleep}
	if v := runHeadlineV3(t, in); v.Key == "single_deviation" {
		t.Fatalf("precondition: the jump from 2.5 h must be rejected, got %v", v.Metrics)
	}
	thin := append([]*float64(nil), sleep...)
	thin[1] = nil
	in.Sleep = thin
	if v := runHeadlineV3(t, in); v.Key == "single_deviation" || v.Key == "stress" || v.Key == "sleep_debt" {
		t.Fatalf("missing yesterday's sleep raised %q %v", v.Key, v.Metrics)
	}
}

// A flat heart-rate baseline: the explanation shows the floored 1 bpm spread as valid, as the score and the
// monitor judge it, and its z term equals (today - center) / spread.
func TestReadinessV7ExplanationFlatHeartRateBaseline(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hr := map[int]float64{0: 57}
	hrv := map[int]float64{0: 41}
	for age := 1; age <= 29; age++ {
		hr[age] = 55
		hrv[age] = 45 + float64(age%5)
	}
	e, err := db.buildMorningReadinessExplanation(t.Context(), v7Input(hr, hrv), "", "none", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range e.Baselines {
		if b.Key != "rhr" {
			continue
		}
		if b.State != "valid" || b.Spread == nil || *b.Spread != 1 || b.Center == nil || *b.Center != 55 {
			t.Fatalf("flat heart-rate baseline shown as %+v", b)
		}
	}
	for _, c := range e.Components {
		if c.Key != "rhr" {
			continue
		}
		raw, _ := json.Marshal(c)
		var parsed struct {
			Terms []struct {
				Key string  `json:"key"`
				Z   float64 `json:"z"`
			} `json:"z_terms"`
		}
		_ = json.Unmarshal(raw, &parsed)
		if len(parsed.Terms) == 0 || parsed.Terms[0].Key != "today_vs_baseline" || !closeEnough(parsed.Terms[0].Z, 2) {
			t.Fatalf("rhr z term must be (57-55)/1 = 2: %s", raw)
		}
	}
}

package storage

import (
	"encoding/json"
	"math"
	"math/rand"
	"slices"
	"testing"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

// Readiness formula 7 (science audit stage 5): one spread definition with the monitor (1 bpm heart-rate floor),
// baseline freshness (>= 3 baseline nights dated D-20..D-7) and value > 0 on both night channels.

const v7Day = "2026-03-31"

var (
	v7HRCohort  = health.NightValue{N: 40, CoverageH: 7, Device: "Apple Watch", Epoch: "e2", Method: "median", PointsVersion: "x"}
	v7HRVCohort = health.NightValue{N: 5, CoverageH: 7, Device: "Apple Watch", Epoch: "e2", Method: "sdnn", PointsVersion: "x"}
)

// v7Nights is the receipt series of one cohort: age (days before v7Day) -> value, newest first.
func v7Nights(c health.NightValue, vals map[int]float64) []health.NightValue {
	out := []health.NightValue{}
	for age := 0; age <= 29; age++ {
		if v, ok := vals[age]; ok {
			n := c
			n.Date, n.Value = subtractDays(v7Day, age), v
			out = append(out, n)
		}
	}
	return out
}

// v7Observations is the same nights as shared night observations (health.BuildNightBaseline input).
func v7Observations(channel string, c health.NightValue, vals map[int]float64) []health.NightObservation {
	var out []health.NightObservation
	for _, n := range v7Nights(c, vals) {
		out = append(out, health.NightObservation{Date: n.Date, Channel: channel, Value: n.Value, N: n.N,
			Source: n.Device, Epoch: n.Epoch, Method: n.Method})
	}
	return out
}

type v7Row struct {
	Raw, Display              *int
	CapReason                 string
	Components                []string
	RHRZToday, RHRZTrend      *float64
	RHRSD, HRVZToday          *float64
	RHRSkip, HRVSkip          *string
	RHRFresh, HRVFresh, RHRBn *int64
}

func v7Input(hr, hrv map[int]float64) readinessScoreInput {
	in := readinessScoreInput{Date: v7Day, NightMode: true, NightHRVQuality: "final", Illness: "none"}
	in.Sleep, in.SleepPresent = []float64{7.2, 7.4, 7.0, 7.3, 7.1, 7.5, 7.2, 7.4, 7.0, 7.3, 7.1, 7.2, 7.4}, true
	for i := 0; i < 30; i++ {
		v := 7.0 + 0.4*float64(i%3)
		in.HeadlineSleep = append(in.HeadlineSleep, &v)
	}
	awake := 0.2
	in.HeadlineAwake = &awake
	in.NightHR, in.NightHRV = v7Nights(v7HRCohort, hr), v7Nights(v7HRVCohort, hrv)
	return in
}

func scoreV7(t *testing.T, db *DB, sql string, in readinessScoreInput) v7Row {
	t.Helper()
	payload, err := json.Marshal([]readinessScoreInput{in})
	if err != nil {
		t.Fatal(err)
	}
	var r v7Row
	extra := `, null::float8, null::float8, null::bigint, null::bigint`
	if sql == readinessScoresV7SQL {
		extra = `, rhr_z_today, rhr_z_trend, rhr_fresh_n, hrv_fresh_n`
	}
	if err := db.pool.QueryRow(t.Context(), sql+` select raw_score, display_score, coalesce(cap_reason,''),
		coalesce(components_present,'{}'), rhr_sd, hrv_z_today, rhr_skip_reason, hrv_skip_reason, rhr_baseline_n`+extra+` from scores`,
		json.RawMessage(payload), "morning").Scan(&r.Raw, &r.Display, &r.CapReason, &r.Components, &r.RHRSD, &r.HRVZToday,
		&r.RHRSkip, &r.HRVSkip, &r.RHRBn, &r.RHRZToday, &r.RHRZTrend, &r.RHRFresh, &r.HRVFresh); err != nil {
		t.Fatal(err)
	}
	return r
}

// monitorZ is the z the insight_day/8 monitor judges with: the receipt baseline (insight.NightBaselineFrom over
// health.BuildNightBaseline) on its scale, (value - center) / spread. nil when the baseline gives no verdict.
func monitorZ(channel string, obs []health.NightObservation, today float64) *float64 {
	b := insight.NightBaselineFrom(health.BuildNightBaseline(channel, v7Day, obs))
	if b.Center == nil {
		return nil
	}
	v := today
	if b.Scale == health.NightScaleLn {
		v = math.Log(today)
	}
	z := (v - *b.Center) / *b.Spread
	return &z
}

// A heart-rate cohort with a spread below 1 bpm: readiness formula 7 and the monitor get the same z (same sign,
// same absolute value); formula 6 divided by the unfloored SD and got a larger |z|.
func TestReadinessV7HeartRateFloorMatchesMonitor(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hr := map[int]float64{0: 57.5}
	hrv := map[int]float64{0: 41}
	for age := 7; age <= 29; age++ {
		hr[age] = 55 + 0.4*float64(age%2) // population SD 0.2 bpm
		hrv[age] = 45 + float64(age%5)
	}
	for age := 1; age <= 6; age++ {
		hr[age], hrv[age] = 56, 44
	}
	in := v7Input(hr, hrv)
	v7 := scoreV7(t, db, readinessScoresV7SQL, in)
	v6 := scoreV7(t, db, readinessScoresV6SQL, in)
	mz := monitorZ(health.NightChannelHR, v7Observations(health.NightChannelHR, v7HRCohort, hr), hr[0])
	if v7.RHRZToday == nil || mz == nil {
		t.Fatalf("no heart-rate z: readiness %v monitor %v", v7.RHRZToday, mz)
	}
	if math.Abs(*v7.RHRZToday-*mz) > 1e-9 || math.Signbit(*v7.RHRZToday) != math.Signbit(*mz) {
		t.Fatalf("readiness z %v, monitor z %v", *v7.RHRZToday, *mz)
	}
	if v6.RHRSD == nil || *v6.RHRSD >= 1 {
		t.Fatalf("precondition: an SD below 1 bpm, got %v", v6.RHRSD)
	}
	if unfloored := (hr[0] - 55.2) / *v6.RHRSD; math.Abs(unfloored) <= math.Abs(*mz)+1 {
		t.Fatalf("precondition: formula 6 z %v must exceed the floored %v", unfloored, *mz)
	}
	// HRV: the ln floor was already shared; readiness and the monitor agree too.
	hz := monitorZ(health.NightChannelHRV, v7Observations(health.NightChannelHRV, v7HRVCohort, hrv), hrv[0])
	if v7.HRVZToday == nil || hz == nil || math.Abs(*v7.HRVZToday-*hz) > 1e-9 {
		t.Fatalf("hrv z: readiness %v monitor %v", v7.HRVZToday, hz)
	}
	if v7.Raw == nil || v6.Raw == nil || *v7.Raw <= *v6.Raw {
		t.Fatalf("a high night heart rate on a near-flat cohort must weigh less under the floor: v7 %v v6 %v", v7.Raw, v6.Raw)
	}
}

// Back after a break: nine baseline nights D-29..D-21, none dated D-20..D-7. Formula 6 judged the night against
// them; formula 7 marks both night channels stale: no z, no term, skip reason stale_baseline, and the shared
// baseline (monitor, insight_day/8) says "stale" too. Three fresh nights make it usable again.
func TestReadinessV7StaleBaseline(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hr := map[int]float64{0: 58}
	hrv := map[int]float64{0: 38}
	for age := 21; age <= 29; age++ {
		hr[age], hrv[age] = 54+float64(age%3), 48+float64(age%4)
	}
	in := v7Input(hr, hrv)
	v7 := scoreV7(t, db, readinessScoresV7SQL, in)
	v6 := scoreV7(t, db, readinessScoresV6SQL, in)
	if !slices.Contains(v6.Components, "rhr") || !slices.Contains(v6.Components, "hrv") {
		t.Fatalf("precondition: formula 6 uses both night channels, got %v", v6.Components)
	}
	if slices.Contains(v7.Components, "rhr") || slices.Contains(v7.Components, "hrv") || v7.RHRZToday != nil || v7.HRVZToday != nil {
		t.Fatalf("stale channels must be absent: %+v", v7)
	}
	if v7.RHRSkip == nil || *v7.RHRSkip != "stale_baseline" || v7.HRVSkip == nil || *v7.HRVSkip != "stale_baseline" {
		t.Fatalf("skip reasons %v %v", v7.RHRSkip, v7.HRVSkip)
	}
	if v7.RHRFresh == nil || *v7.RHRFresh != 0 || v7.RHRBn == nil || *v7.RHRBn != 9 {
		t.Fatalf("fresh %v baseline n %v", v7.RHRFresh, v7.RHRBn)
	}
	for _, ch := range []struct {
		name string
		c    health.NightValue
		vals map[int]float64
	}{{health.NightChannelHR, v7HRCohort, hr}, {health.NightChannelHRV, v7HRVCohort, hrv}} {
		b := health.BuildNightBaseline(ch.name, v7Day, v7Observations(ch.name, ch.c, ch.vals))
		if b.Usability() != health.NightBaselineStale || b.Reason != "" || b.Fresh != 0 || b.N != 9 {
			t.Fatalf("%s shared baseline: %+v usability %q", ch.name, b, b.Usability())
		}
		if r := insight.NightBaselineFrom(b); r.Reason != health.NightBaselineStale || r.Center != nil {
			t.Fatalf("%s receipt baseline: %+v", ch.name, r)
		}
	}
	// Only sleep is left: one component is below the minimum of two, so no score at all, never a low one.
	if v7.Raw != nil {
		t.Fatalf("a stale night baseline must not leave a one-component score: %v", *v7.Raw)
	}
	// Three fresh nights (D-7, D-12, D-20) are enough.
	hr[7], hr[12], hr[20] = 55, 56, 54
	hrv[7], hrv[12], hrv[20] = 47, 49, 50
	in = v7Input(hr, hrv)
	v7 = scoreV7(t, db, readinessScoresV7SQL, in)
	if !slices.Contains(v7.Components, "rhr") || !slices.Contains(v7.Components, "hrv") || v7.RHRFresh == nil || *v7.RHRFresh != 3 {
		t.Fatalf("three fresh nights must make both channels usable: %+v", v7)
	}
	for _, ch := range []struct {
		name string
		c    health.NightValue
		vals map[int]float64
	}{{health.NightChannelHR, v7HRCohort, hr}, {health.NightChannelHRV, v7HRVCohort, hrv}} {
		if b := health.BuildNightBaseline(ch.name, v7Day, v7Observations(ch.name, ch.c, ch.vals)); b.Usability() != "" || b.Fresh != 3 {
			t.Fatalf("%s: %+v", ch.name, b)
		}
	}
}

// A night value of 0 is not a measurement on either channel: as the night of D it leaves the channel absent
// (missing_night_value), as a baseline night it is not counted.
func TestReadinessV7NonPositiveNightIsNoMeasurement(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hr := map[int]float64{0: 56}
	hrv := map[int]float64{0: 44}
	for age := 7; age <= 13; age++ {
		hr[age], hrv[age] = 55+float64(age%2), 45+float64(age%3)
	}
	hr[14] = 0
	v7 := scoreV7(t, db, readinessScoresV7SQL, v7Input(hr, hrv))
	if v7.RHRBn == nil || *v7.RHRBn != 7 || v7.RHRZToday == nil {
		t.Fatalf("a 0 baseline night must not count: n %v z %v", v7.RHRBn, v7.RHRZToday)
	}
	hr[0] = 0
	v7 = scoreV7(t, db, readinessScoresV7SQL, v7Input(hr, hrv))
	if v7.RHRZToday != nil || v7.RHRSkip == nil || *v7.RHRSkip != "missing_night_value" {
		t.Fatalf("a 0 night of D must leave the channel absent: %+v", v7)
	}
	if b := health.BuildNightBaseline(health.NightChannelHR, v7Day, v7Observations(health.NightChannelHR, v7HRCohort, hr)); b.Reason != health.NightBaselineNoObservation {
		t.Fatalf("shared baseline of a 0 night: %+v", b)
	}
}

// Rule 7 (plan §5a, stand protocol §6 K1): removing nights never adds a cap, a headline alarm or a component,
// and a channel whose baseline thinning made unusable is absent, never a negative term. A change of the score
// by renormalization over the components left is the accepted effect of missing evidence (O9 = a). The series
// is stationary (one person, no level shift); the scenarios are those of §5a: random 30 % and 50 % of the
// nights, every weekend, every other night, a 21-day break, and the night of D itself.
func TestReadinessV7ThinningNeverAddsCapsOrAlarms(t *testing.T) {
	db, done := testDB(t)
	defer done()
	rng := rand.New(rand.NewSource(20261211))
	hr, hrv := map[int]float64{}, map[int]float64{}
	for age := 0; age <= 29; age++ {
		hr[age] = math.Round((55+rng.NormFloat64()*1.5)*10) / 10
		hrv[age] = math.Round(45*math.Exp(rng.NormFloat64()*0.12)*10) / 10
	}
	hr[0], hrv[0] = 55.4, 44.2
	full := scoreV7(t, db, readinessScoresV7SQL, v7Input(hr, hrv))
	if full.Raw == nil || len(full.Components) != 3 || full.CapReason != "" {
		t.Fatalf("precondition: full series scores on 3 components without a cap: %+v", full)
	}
	thin := func(keep func(age int) bool) (map[int]float64, map[int]float64) {
		h, v := map[int]float64{}, map[int]float64{}
		for age := range hr {
			if keep(age) {
				h[age], v[age] = hr[age], hrv[age]
			}
		}
		return h, v
	}
	day, _ := time.Parse(time.DateOnly, v7Day)
	type scenario struct {
		name string
		keep func(age int) bool
	}
	var scenarios []scenario
	for trial := 0; trial < 40; trial++ {
		for _, p := range []float64{0.3, 0.5} {
			drop := map[int]bool{}
			for age := 1; age <= 29; age++ {
				drop[age] = rng.Float64() < p
			}
			scenarios = append(scenarios, scenario{"random", func(age int) bool { return !drop[age] }})
		}
	}
	scenarios = append(scenarios,
		scenario{"weekends", func(age int) bool {
			wd := day.AddDate(0, 0, -age).Weekday()
			return age == 0 || (wd != time.Saturday && wd != time.Sunday)
		}},
		scenario{"every_other_night", func(age int) bool { return age%2 == 0 }},
		scenario{"break_21_days", func(age int) bool { return age == 0 || age > 21 }},
		scenario{"no_night_of_D", func(age int) bool { return age != 0 }},
	)
	for i, sc := range scenarios {
		h, v := thin(sc.keep)
		got := scoreV7(t, db, readinessScoresV7SQL, v7Input(h, v))
		if got.CapReason != "" {
			t.Fatalf("%s #%d: thinning added the cap %q", sc.name, i, got.CapReason)
		}
		for _, c := range got.Components {
			if !slices.Contains(full.Components, c) {
				t.Fatalf("%s #%d: component %s appeared", sc.name, i, c)
			}
		}
		for _, ch := range []struct {
			name, comp string
			c          health.NightValue
			vals       map[int]float64
		}{{health.NightChannelHR, "rhr", v7HRCohort, h}, {health.NightChannelHRV, "hrv", v7HRVCohort, v}} {
			b := health.BuildNightBaseline(ch.name, v7Day, v7Observations(ch.name, ch.c, ch.vals))
			if (b.Usability() == "") != slices.Contains(got.Components, ch.comp) {
				t.Fatalf("%s #%d: %s usability %q but components %v", sc.name, i, ch.name, b.Usability(), got.Components)
			}
		}
		if sc.name == "break_21_days" && (slices.Contains(got.Components, "rhr") || slices.Contains(got.Components, "hrv")) {
			t.Fatalf("a 21-day break must leave the night channels stale: %v", got.Components)
		}
	}
}

// The return after a break with a level shift (the person changed, the old baseline no longer describes them):
// formula 6's headline (headline_v2) judges tonight against the old nights and raises the stress headline, which
// caps a morning score above 65 and is shown as an alarm; formula 7's headline (headline_v3) finds the baseline
// stale and raises none, and formula 7 scores without the stale night channels.
func TestReadinessV7BreakWithLevelShiftDoesNotAlarm(t *testing.T) {
	db, done := testDB(t)
	defer done()
	hr := map[int]float64{0: 58}
	hrv := map[int]float64{0: 36}
	for age := 21; age <= 29; age++ {
		hr[age], hrv[age] = 50+float64(age%2), 55+float64(age%3)
	}
	in := v7Input(hr, hrv)
	series := health.HeadlineNightSeries{Date: v7Day, NightHR: in.NightHR, NightHRV: in.NightHRV, Sleep: in.HeadlineSleep, Awake: in.HeadlineAwake}
	v2, err := headlineNightVerdictWith(t.Context(), db.pool, headlineNightV2Query, series)
	if err != nil {
		t.Fatal(err)
	}
	if v2.Key != "stress" {
		t.Fatalf("precondition: headline_v2 raises stress against the old nights, got %q", v2.Key)
	}
	v3, err := headlineNightVerdictSQL(t.Context(), db.pool, series)
	if err != nil {
		t.Fatal(err)
	}
	if v3.Key == "stress" || v3.Key == "sleep_debt" || v3.Key == "single_deviation" {
		t.Fatalf("headline_v3 alarmed on a stale baseline: %q", v3.Key)
	}
	if v7 := scoreV7(t, db, readinessScoresV7SQL, in); v7.CapReason != "" || slices.Contains(v7.Components, "rhr") {
		t.Fatalf("formula 7 on a stale baseline: %+v", v7)
	}
}

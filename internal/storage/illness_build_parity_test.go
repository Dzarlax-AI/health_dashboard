package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"testing"
	"time"

	"health-receiver/internal/goldenfix"
	"health-receiver/internal/health"
)

func metricNear(a, b *health.MetricEvidenceInput) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Metric == b.Metric && a.Unit == b.Unit && a.Method == b.Method && a.Status == b.Status && a.ActivityContext == b.ActivityContext &&
		near(a.Value, b.Value) && near(a.Baseline, b.Baseline) && near(a.ZScore, b.ZScore)
}

// seedIllnessHistory writes a 70-day history with gaps, an illness episode,
// stored flags and loads, so every estimator state is reached on some date.
func seedIllnessHistory(t *testing.T, db *DB) (first string, days int) {
	t.Helper()
	ctx := context.Background()
	rng := rand.New(rand.NewSource(3))
	start, _ := time.Parse(isoDate, "2025-12-20")
	var recordID int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO health_records (payload) VALUES ('{}') RETURNING id`).Scan(&recordID); err != nil {
		t.Fatal(err)
	}
	var loadDays []string
	for i := 0; i < 70; i++ {
		d := start.AddDate(0, 0, i).Format(isoDate)
		ill := i >= 45 && i <= 49
		jit := func(scale float64) float64 { return rng.NormFloat64() * scale }
		rhr, resp, spo2, sleep := 60+jit(1.5), 15+jit(0.4), 96+jit(0.5), 7.2+jit(0.6)
		hrv, temp := 50+jit(4), 35+jit(0.15)
		load := 0.3
		var flags any = []string{}
		if ill {
			rhr, resp, spo2, sleep, hrv, temp = rhr+9, resp+3, spo2-1.5, sleep-2, hrv-14, temp+0.6
			load = 3
			loadDays = append(loadDays, d)
			flags = []string{"illness_signature"}
		}
		if i == 20 {
			flags = []string{"data_accruing"}
		}
		steps, cal := 4000.0+jit(300), 2100.0+jit(100)
		if i == 47 {
			steps = 9000
		}
		var rhrArg, respArg, spo2Arg, sleepArg any = rhr, resp, spo2, sleep
		switch {
		case i%11 == 3:
			rhrArg = nil
		case i%13 == 4:
			respArg, spo2Arg = nil, nil
		case i%17 == 5:
			sleepArg = nil
		}
		var loadArg any = load
		if i%19 == 6 {
			loadArg = nil
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, rhr_avg, resp_avg, spo2_avg, sleep_total, steps, calories, sustained_hr_load, stress_flags, baseline_hr_overnight)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$2)`, d, rhrArg, respArg, spo2Arg, sleepArg, steps, cal, loadArg, flags); err != nil {
			t.Fatal(err)
		}
		if i%9 == 8 || (i > 30 && i < 34) {
			continue // channel gap
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO metric_points(health_record_id,metric_name,date,source,qty,quality)
			SELECT $1, m.metric, $2 || ' 05:00:00 +0000', 'A', m.qty, 'ok'
			FROM (VALUES ('heart_rate_variability',$3::float8),('wrist_temperature',$4::float8),('respiratory_rate',$5::float8)) m(metric,qty)`, recordID, d, hrv, temp, resp); err != nil {
			t.Fatal(err)
		}
	}
	seedAwakeHRForLoad(t, db, daysRange("2025-12-20", 25), loadDays, 69, 8)
	// Pulse and HRV are the night series: a night per day, a gap where the channel had one, the illness
	// episode (i 45..49) with the pulse up and the HRV down.
	var nights, ill []string
	for i := 0; i < 70; i++ {
		d := start.AddDate(0, 0, i).Format(isoDate)
		if i%9 == 8 || (i > 30 && i < 34) {
			continue
		}
		nights = append(nights, d)
		if i >= 45 && i <= 49 {
			ill = append(ill, d)
		}
	}
	seedNightsOn(t, db, nights...)
	for _, d := range ill {
		shiftNight(t, db, d, 9, -14)
	}
	return "2025-12-22", 60
}

// The golden results (fixtures/golden/illness_evidence_build.json.gz) are the
// evidence the former Go builder gave for every date and night variant in each
// zone below. illnessBuildZones are the report zones the build is pinned in: the
// default (UTC) and two zones that move the 05:00 UTC channel readings to the
// previous (Los Angeles) and the same (Kiritimati, +14) local day.
var illnessBuildZones = []string{"", "America/Los_Angeles", "Pacific/Kiritimati"}

func illnessBuildKey(zone, date string, variant int) string {
	return fmt.Sprintf("%s|%s|%d", zone, date, variant)
}

func TestIllnessEvidenceBuildMatchesReference(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	first, days := seedIllnessHistory(t, db)
	ctx := context.Background()
	statuses := map[string]bool{}
	var objective, autonomic, signature int
	var golden map[string]health.IllnessEvidenceInput
	// UPDATE_ILLNESS_GOLDEN=1 rewrites the fixture from the current build; review the diff before committing.
	update := os.Getenv("UPDATE_ILLNESS_GOLDEN") == "1"
	regenerated := map[string]health.IllnessEvidenceInput{}
	if !update {
		goldenfix.Read(t, "illness_evidence_build.json.gz", &golden)
	}
	if !update && len(golden) != len(illnessBuildZones)*days*len(illnessSleepNights(first)) {
		t.Fatalf("%d golden results do not cover every zone, date and night variant", len(golden))
	}
	for _, zone := range illnessBuildZones {
		if zone != "" {
			if err := db.SaveSettings(map[string]string{"timezone": zone}); err != nil {
				t.Fatal(err)
			}
		}
		for i := 0; i < days; i++ {
			date := subtractDays(first, -i)
			for variant, night := range illnessSleepNights(date) {
				want, ok := golden[illnessBuildKey(zone, date, variant)]
				if !ok && !update {
					t.Fatalf("no golden result for %s %s variant=%d", zone, date, variant)
				}
				got, err := db.buildIllnessEvidenceInput(ctx, date, nil, night)
				if err != nil {
					t.Fatal(err)
				}
				if update {
					regenerated[illnessBuildKey(zone, date, variant)] = got
					want = got
				}
				if goldenfix.Diff(got, want) != "" {
					t.Fatalf("%s %s variant=%d: %s\nmacro  %s\ngolden %s", zone, date, variant, goldenfix.Diff(got, want), dumpIllness(got), dumpIllness(want))
				}
				if zone == "" {
					if got.ObjectivePatternDays > 0 {
						objective++
					}
					if got.AutonomicPatternDays > 0 {
						autonomic++
					}
					if len(got.StressFlags) > 0 && got.StressFlags[0] == "illness_signature" {
						signature++
					}
					for _, m := range []*health.MetricEvidenceInput{got.RespiratoryRate, got.RHR, got.HRV, got.WristTempDeviation, got.SleepDisruption, got.SpO2Average, got.SustainedHRLoad} {
						if m != nil {
							statuses[m.Status] = true
						}
					}
				}
			}
		}
	}
	if update {
		if err := goldenfix.Write("illness_evidence_build.json.gz", regenerated); err != nil {
			t.Fatal(err)
		}
		t.Logf("illness_evidence_build regenerated: %d results", len(regenerated))
	}
	if objective == 0 || autonomic == 0 || signature == 0 {
		t.Errorf("fixture must reach persistence (%d), autonomic days (%d) and a kept signature (%d)", objective, autonomic, signature)
	}
	for _, s := range []string{"ok", "warmup", "stale", "missing"} {
		if !statuses[s] {
			t.Errorf("history never produced status %q (got %v)", s, statuses)
		}
	}
}

func dumpIllness(in health.IllnessEvidenceInput) string {
	b, _ := json.Marshal(in)
	return string(b)
}

// One non-finite value in a baseline history must not drop the evidence: a
// fresh stored illness_signature still classifies as high.
func TestIllnessSignatureSurvivesNonFiniteHistory(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const date = "2026-10-08"
	if _, err := db.pool.Exec(ctx, "insert into daily_scores(date,sleep_total,stress_flags) values($1,4,array['illness_signature'])", date); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `insert into daily_scores(date,rhr_avg,resp_avg,spo2_avg)
		select to_char(date '2026-10-08'-n,'YYYY-MM-DD'), case when n=3 then 'NaN'::float8 else 60+n%3 end, case when n=4 then 'NaN'::float8 else 14+n%3 end, 96
		from generate_series(1,14) n`); err != nil {
		t.Fatal(err)
	}
	seedSignatureChannels(t, db, date, false)
	in, err := db.BuildIllnessEvidenceInput(date, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.classifyIllness(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if got.Confidence != health.IllnessConfidenceHigh {
		t.Fatalf("confidence = %s, want high; flags=%v", got.Confidence, in.StressFlags)
	}
}

// A prior day with NaN steps and calories must not break the load rows.
func TestIllnessEvidenceSurvivesNonFiniteActivity(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	days := daysRange("2026-02-02", 4)
	seedAwakeHRForLoad(t, db, daysRange("2026-01-05", 28), days, 69, 8)
	for _, d := range daysRange("2026-01-01", 36) {
		if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores (date, steps, calories, sustained_hr_load) VALUES ($1, 4000, 2100, 1.0)`, d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `UPDATE daily_scores SET steps='NaN', calories='NaN' WHERE date='2026-01-30'`); err != nil {
		t.Fatal(err)
	}
	const date = "2026-02-05"
	var want health.IllnessEvidenceInput
	goldenfix.Read(t, "illness_evidence_nonfinite.json", &want)
	got, err := db.buildIllnessEvidenceInput(ctx, date, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The reference load (20 z-hours over 8 scored hours) is 37.5 on the 15-hour scale of stress formula 4.
	scaled := *want.SustainedHRLoad
	scaled.Value = want.SustainedHRLoad.Value * 15 / 8
	scaled.LoadMildThreshold, scaled.LoadStrongThreshold = got.SustainedHRLoad.LoadMildThreshold, got.SustainedHRLoad.LoadStrongThreshold
	if !metricNear(got.SustainedHRLoad, &scaled) || got.SustainedHRLoad.Status != "ok" ||
		got.AutonomicPatternDays != want.AutonomicPatternDays || got.AutonomicPatternDays == 0 {
		t.Fatalf("macro %s\nreference %s", dumpIllness(got), dumpIllness(want))
	}
	if _, err := db.classifyIllness(ctx, got); err != nil {
		t.Fatal(err)
	}
}

// illnessSleepNights returns the published-night variants checked against the
// Go sleep-disruption oracle on every date: no published night, every baseline
// state (ok, constant history, warm-up, stale, empty) and a night without a total.
func illnessSleepNights(date string) []*illnessSleepNight {
	dated := func(newestAge int, values ...float64) sleepBaseline {
		var b sleepBaseline
		for i, v := range values {
			day := subtractDays(date, newestAge+i)
			b.Values, b.Dates = append(b.Values, v), append(b.Dates, day)
			if b.Newest == "" {
				b.Newest = day
			}
		}
		return b
	}
	total, zero := 5.0, 0.0
	history := []float64{7, 7.5, 6.5, 8, 7, 6, 7.2, 6.8, 7.4}
	return []*illnessSleepNight{
		nil,
		{Total: &total, Baseline: dated(1, history...)},
		{Total: &total, Baseline: dated(1, 7, 7, 7, 7, 7, 7, 7)},
		{Total: &total, Baseline: dated(1, 7, 6.5, 7.5)},
		{Total: &total, Baseline: dated(14, history...)},
		{Total: &total, Baseline: dated(15, history...)},
		{Total: &total},
		{Baseline: dated(1, history...)},
		{Total: &zero, Baseline: dated(1, history...)},
	}
}

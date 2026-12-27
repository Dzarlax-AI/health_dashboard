package storage

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

// sectionFixtureRow is one day of the reader window; nil is no data.
type sectionFixtureRow struct {
	hrv, rhr, slp, deep, rem, core, awake, steps, cal, ex, spo2, vo2, resp *float64
}

// sectionFixture builds RawMetrics the way rawMetricsFromDailyScoresAt does
// from newest-first rows: dated Daily rows plus the per-metric compacted series.
func sectionFixture(last string, rows []sectionFixtureRow) health.RawMetrics {
	d := health.RawMetrics{LastDate: last}
	positive := func(dst *[]float64, p *float64) {
		if p != nil && *p > 0 {
			*dst = append(*dst, *p)
		}
	}
	day, _ := time.Parse(time.DateOnly, last)
	for i, r := range rows {
		date := day.AddDate(0, 0, -i).Format(time.DateOnly)
		d.Daily = append(d.Daily, dailyHealthMetrics(dailyScoreRow{date: date, hrv: r.hrv, rhr: r.rhr, slp: r.slp, deep: r.deep,
			rem: r.rem, core: r.core, awake: r.awake, steps: r.steps, cal: r.cal, ex: r.ex, spo2: r.spo2, vo2: r.vo2, resp: r.resp}))
		positive(&d.HRV, r.hrv)
		positive(&d.RHR, r.rhr)
		positive(&d.Sleep, r.slp)
		positive(&d.Deep, r.deep)
		positive(&d.REM, r.rem)
		positive(&d.Awake, r.awake)
		if r.steps != nil && *r.steps >= 0 {
			d.Steps = append(d.Steps, *r.steps)
		}
		positive(&d.Cal, r.cal)
		positive(&d.Exercise, r.ex)
		positive(&d.SpO2, r.spo2)
		positive(&d.VO2, r.vo2)
		positive(&d.Resp, r.resp)
	}
	return d
}

func randomSectionRows(rng *rand.Rand, n int, gap float64) []sectionFixtureRow {
	pick := func(lo, hi float64) *float64 {
		if rng.Float64() < gap {
			return nil
		}
		v := lo + rng.Float64()*(hi-lo)
		return &v
	}
	rows := make([]sectionFixtureRow, n)
	for i := range rows {
		slp := pick(4, 9.5)
		r := sectionFixtureRow{hrv: pick(25, 80), rhr: pick(48, 72), slp: slp, steps: pick(0, 14000), cal: pick(100, 900),
			ex: pick(0, 70), spo2: pick(90, 99), vo2: pick(35, 50), resp: pick(9, 26)}
		if slp != nil && rng.Float64() < 0.8 {
			deep, rem, core := *slp*(0.05+rng.Float64()*0.2), *slp*(0.1+rng.Float64()*0.15), *slp*0.5
			r.deep, r.rem, r.core = &deep, &rem, &core
			if rng.Float64() < 0.7 {
				awake := rng.Float64() * 1.2
				r.awake = &awake
			}
		}
		rows[i] = r
	}
	return rows
}

// The briefing sections served from briefing_sections and
// briefing_section_notes_v1 equal the Go scorers (the oracle) in status,
// summary, notes, trends, values and dates, for sections with and without a
// stress headline.
func TestBriefingSectionsMacroMatchesGoScorers(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	f := func(v float64) *float64 { return &v }
	type fixture struct {
		name string
		d    health.RawMetrics
	}
	var fixtures []fixture
	rng := rand.New(rand.NewSource(11))
	for _, n := range []int{0, 1, 2, 3, 4, 7, 8, 9, 10, 14, 30} {
		for _, gap := range []float64{0, 0.25} {
			for rep := 0; rep < 6; rep++ {
				d := sectionFixture("2026-08-12", randomSectionRows(rng, n, gap))
				switch rep % 3 {
				case 1:
					d.SleepRegularityIndex, d.SleepRegularityNights = f(40+rng.Float64()*50), 5+rng.Intn(12)
				case 2:
					// Today has no values: the latest value stands in with its own date.
					if n > 1 {
						d = sectionFixture("2026-08-12", append([]sectionFixtureRow{{}}, randomSectionRows(rng, n-1, gap)...))
					}
				}
				fixtures = append(fixtures, fixture{fmt.Sprintf("n=%d gap=%v rep=%d", n, gap, rep), d})
			}
		}
	}
	// Threshold boundaries: 3-night sleep 7 / 6 / 5 h, deep exactly 15 and 10 percent, awake 0.5.
	for _, hours := range []float64{7, 6, 5, 4.9} {
		for _, deepShare := range []float64{0.15, 0.10, 0.09} {
			rows := make([]sectionFixtureRow, 8)
			for i := range rows {
				rows[i] = sectionFixtureRow{slp: f(hours), deep: f(hours * deepShare), rem: f(1.5), awake: f(0.5), hrv: f(50 + float64(i%2)), rhr: f(55 + float64(i%2))}
			}
			fixtures = append(fixtures, fixture{fmt.Sprintf("boundary %.1fh %.2f", hours, deepShare), sectionFixture("2026-08-12", rows)})
		}
	}
	// A published night owns the displayed stages through the evidence.
	aligned := sectionFixture("2026-08-12", randomSectionRows(rand.New(rand.NewSource(3)), 10, 0))
	aligned.SleepStagesDateAligned = true
	aligned.ReadinessEvidence = &health.ReadinessEvidenceInput{SleepDeep: health.ReadinessComponentEvidence{Value: f(1.4)}, SleepREM: health.ReadinessComponentEvidence{Value: f(2.1)}}
	fixtures = append(fixtures, fixture{"published night", aligned})

	// The live input: recovery is judged by the nights, with gaps, tonight missing or not.
	for rep := 0; rep < 12; rep++ {
		d := sectionFixture("2026-08-12", randomSectionRows(rng, 30, 0.2))
		d.NightWindow = true
		for back := rep % 3; back < 30-rep; back++ {
			date := subtractDays("2026-08-12", back)
			if rng.Float64() > 0.2 {
				d.NightHR = append(d.NightHR, health.NightValue{Date: date, Value: 45 + rng.Float64()*20})
			}
			if rng.Float64() > 0.2 {
				d.NightHRV = append(d.NightHRV, health.NightValue{Date: date, Value: 30 + rng.Float64()*50})
			}
		}
		fixtures = append(fixtures, fixture{fmt.Sprintf("nights rep=%d", rep), d})
	}

	// Half of the fixtures know the usual sleep of every night.
	for i := range fixtures {
		if i%2 == 0 {
			usual := map[string]float64{}
			for _, row := range fixtures[i].d.Daily {
				usual[row.Date] = 6.5 + rng.Float64()
			}
			fixtures[i].d.SleepUsual = usual
		}
	}

	statuses := map[string]int{}
	for _, fx := range fixtures {
		for _, headline := range []*health.HeadlineSignal{nil, {Key: "stress"}, {Key: "sleep_debt"}} {
			key := ""
			if headline != nil {
				key = headline.Key
			}
			d := fx.d
			for _, lang := range []string{"en", "ru"} {
				want := health.RenderBriefing(d, lang, nil, nil, nil, nil, nil, headline)
				_, _, quality, results, err := db.briefingMetrics(ctx, &d, key)
				if err != nil {
					t.Fatalf("%s: %v", fx.name, err)
				}
				got := health.RenderBriefing(d, lang, nil, nil, nil, quality, results, headline)
				stripExplanationData(want.Sections)
				stripExplanationData(got.Sections)
				if !reflect.DeepEqual(got.Sections, want.Sections) {
					t.Fatalf("%s headline=%q %s: sections differ\n sql %+v\n go  %+v", fx.name, key, lang, got.Sections, want.Sections)
				}
				if got.Overall != want.Overall || !reflect.DeepEqual(got.Insights, want.Insights) {
					t.Fatalf("%s headline=%q %s: overall %q vs %q or insights differ", fx.name, key, lang, got.Overall, want.Overall)
				}
				for _, s := range got.Sections {
					statuses[s.Key+"/"+s.Status]++
				}
			}
		}
	}
	for _, want := range []string{"sleep/good", "sleep/fair", "sleep/low", "recovery/good", "recovery/fair", "recovery/low",
		"activity/good", "activity/fair", "activity/low", "cardio/good", "cardio/fair", "cardio/low"} {
		if statuses[want] == 0 {
			t.Errorf("fixtures never produced %s: %v", want, statuses)
		}
	}
}

// stripExplanationData removes the fields only the macro result carries.
func stripExplanationData(sections []health.BriefingSection) {
	for i := range sections {
		sections[i].ExplanationKey, sections[i].Steps = "", nil
	}
}

// In the morning today has only begun: the Activity section judges the last three finished days and shows the
// latest of them with its date. The same day looked at later counts whole.
func TestActivitySectionLeavesUnfinishedTodayOut(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	today := db.TodayContext(t.Context())
	f := func(v float64) *float64 { return &v }
	rows := []sectionFixtureRow{{steps: f(150), cal: f(12), ex: f(1)}}
	for i := 0; i < 20; i++ {
		rows = append(rows, sectionFixtureRow{steps: f(8000), cal: f(500), ex: f(40)})
	}
	for _, c := range []struct{ last, status, value, asOf string }{
		{today, "good", "8000", subtractDays(today, 1)},
		{subtractDays(today, 1), "low", "150", subtractDays(today, 1)},
	} {
		d := sectionFixture(c.last, rows)
		_, _, quality, results, err := db.briefingMetrics(t.Context(), &d, "")
		if err != nil {
			t.Fatal(err)
		}
		got := health.RenderBriefing(d, "en", nil, nil, nil, quality, results, nil)
		if len(got.Sections) != 1 {
			t.Fatalf("%s: sections %+v", c.last, got.Sections)
		}
		s := got.Sections[0]
		if s.Status != c.status || len(s.Details) != 3 || !strings.HasPrefix(s.Details[0].Value, c.value) || s.Details[0].AsOf != c.asOf {
			t.Errorf("%s: %+v, want status %s, steps %s of %s", c.last, s, c.status, c.value, c.asOf)
		}
		if d.Steps[0] != 150 || d.Daily[0].Steps == nil {
			t.Error("the caller's window changed")
		}
	}
}

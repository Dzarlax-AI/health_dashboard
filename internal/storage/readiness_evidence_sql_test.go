package storage

import (
	"context"
	"math/rand"
	"testing"

	"health-receiver/internal/health"
)

func sameComponent(a, b health.ReadinessComponentEvidence) bool {
	if (a.Value == nil) != (b.Value == nil) || (a.Value != nil && !closeEnough(*a.Value, *b.Value)) {
		return false
	}
	a.Value, b.Value = nil, nil
	return a == b
}

func compareEvidence(t *testing.T, name string, want, got *health.ReadinessEvidenceInput) {
	t.Helper()
	pairs := []struct {
		field     string
		want, got health.ReadinessComponentEvidence
	}{
		{"HRV", want.HRV, got.HRV}, {"RHR", want.RHR, got.RHR}, {"OvernightHR", want.OvernightHR, got.OvernightHR},
		{"SleepDuration", want.SleepDuration, got.SleepDuration}, {"SleepQuality", want.SleepQuality, got.SleepQuality},
		{"SleepDeep", want.SleepDeep, got.SleepDeep}, {"SleepREM", want.SleepREM, got.SleepREM},
		{"SleepCore", want.SleepCore, got.SleepCore}, {"SleepAwake", want.SleepAwake, got.SleepAwake},
		{"Respiratory", want.Respiratory, got.Respiratory},
	}
	if want.Date != got.Date {
		t.Fatalf("%s: date %q vs %q", name, want.Date, got.Date)
	}
	if want.IllnessConfidence != got.IllnessConfidence || want.IllnessPattern != got.IllnessPattern ||
		want.CheckinStatus != got.CheckinStatus || want.CheckinAnswer != got.CheckinAnswer {
		t.Fatalf("%s: non-component fields differ", name)
	}
	for _, p := range pairs {
		if !sameComponent(p.want, p.got) {
			t.Fatalf("%s: %s differs\n go:  %+v\n sql: %+v", name, p.field, p.want, p.got)
		}
	}
}

type evidenceCase struct {
	name   string
	date   string
	latest dailyScoreRow
	fresh  *dayRow
}

func evidenceCases() []evidenceCase {
	const today, yesterday = "2026-11-02", "2026-11-01"
	full := func(date string) dailyScoreRow {
		return dailyScoreRow{date: date, hrv: fp(55), rhr: fp(60), slp: fp(7.5), deep: fp(1.2), rem: fp(1.6),
			core: fp(4.2), awake: fp(0.5), resp: fp(15), nightHR: fp(52)}
	}
	return []evidenceCase{
		{"empty", today, dailyScoreRow{}, nil},
		{"empty latest with empty fresh", today, dailyScoreRow{}, &dayRow{}},
		{"full cached same day", today, full(today), nil},
		{"full cached prior day is not same-day evidence", today, full(yesterday), nil},
		{"prior-day night hr is stale", today, dailyScoreRow{date: yesterday, nightHR: fp(50)}, nil},
		{"night hr same day", today, dailyScoreRow{date: today, nightHR: fp(50)}, nil},
		{"night hr without latest date", today, dailyScoreRow{nightHR: fp(50)}, nil},
		{"hrv fresh 4 samples final", today, dailyScoreRow{date: yesterday}, &dayRow{hrv: fp(60), hrvN: 4}},
		{"hrv fresh 3 samples provisional", today, dailyScoreRow{date: yesterday}, &dayRow{hrv: fp(60), hrvN: 3}},
		{"hrv fresh 0 samples provisional", today, dailyScoreRow{date: yesterday}, &dayRow{hrv: fp(60)}},
		{"hrv cached same day without samples", today, dailyScoreRow{date: today, hrv: fp(60)}, nil},
		{"hrv samples without value", today, dailyScoreRow{date: today}, &dayRow{hrvN: 9}},
		{"fresh overrides cached", today, full(today), &dayRow{hrv: fp(70), rhr: fp(58), hrvN: 5, rhrN: 2, respN: 7, resp: fp(14)}},
		{"cached fills fresh gaps", today, full(today), &dayRow{hrv: fp(70), hrvN: 5}},
		{"fresh sleep stages complete", today, dailyScoreRow{date: yesterday}, &dayRow{slp: fp(7.2), deep: fp(1.1), rem: fp(1.5), core: fp(4.0), awake: fp(0.6)}},
		{"zero awake inferred from stages", today, dailyScoreRow{date: yesterday}, &dayRow{slp: fp(7.2), deep: fp(1.1), rem: fp(1.5), core: fp(4.6)}},
		{"zero awake not inferred without core", today, dailyScoreRow{date: yesterday}, &dayRow{slp: fp(7.2), deep: fp(1.1), rem: fp(1.5)}},
		{"zero awake inferred from cached", today, dailyScoreRow{date: today, slp: fp(7), deep: fp(1), rem: fp(1.5), core: fp(4.5)}, nil},
		{"quality without sleep", today, dailyScoreRow{date: today, deep: fp(1), awake: fp(0.2)}, nil},
		{"quality with zero sleep", today, dailyScoreRow{date: today, slp: fp(0), deep: fp(1), awake: fp(0.2)}, nil},
		{"quality with negative sleep", today, dailyScoreRow{date: today, slp: fp(-1), deep: fp(1), awake: fp(0.2)}, nil},
		{"quality missing deep", today, dailyScoreRow{date: today, slp: fp(7), awake: fp(0.2)}, nil},
		{"quality missing awake", today, dailyScoreRow{date: today, slp: fp(7), deep: fp(1)}, nil},
		{"quality is deep share even when deep is zero", today, dailyScoreRow{date: today, slp: fp(7), deep: fp(0), awake: fp(0.2)}, nil},
		{"quality deep share", today, dailyScoreRow{date: today, slp: fp(8), deep: fp(1.6), awake: fp(0.3)}, nil},
		{"zero valued metrics are present", today, dailyScoreRow{date: today, hrv: fp(0), rhr: fp(0), resp: fp(0)}, nil},
		{"respiratory fresh samples", today, dailyScoreRow{date: yesterday}, &dayRow{resp: fp(16), respN: 12}},
		{"cached rhr with fresh count", today, dailyScoreRow{date: today, rhr: fp(61)}, &dayRow{rhrN: 3}},
		{"no date", "", dailyScoreRow{hrv: fp(55)}, nil},
	}
}

func TestReadinessEvidenceMacroMatchesGo(t *testing.T) {
	pool := macroParityPool(t)
	ctx := context.Background()
	for _, c := range evidenceCases() {
		want := buildReadinessEvidence(c.date, c.latest, c.fresh)
		got, err := readinessEvidenceSQL(ctx, pool, c.date, c.latest, c.fresh)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		compareEvidence(t, c.name, want, got)
	}
}

// The deep-share "quality" (never low) is a recorded owner decision; the macro
// must keep it until readiness/4 changes the formula.
func TestReadinessEvidenceMacroKeepsDeepShareQuality(t *testing.T) {
	pool := macroParityPool(t)
	latest := dailyScoreRow{date: "2026-11-02", slp: fp(8), deep: fp(1.6), awake: fp(0.3)}
	got, err := readinessEvidenceSQL(context.Background(), pool, "2026-11-02", latest, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.SleepQuality.Value == nil || !closeEnough(*got.SleepQuality.Value, 20) || !got.SleepQuality.Present {
		t.Fatalf("quality = %+v, want deep share 20", got.SleepQuality)
	}
}

func TestReadinessEvidenceMacroMatchesGoRandomized(t *testing.T) {
	pool := macroParityPool(t)
	ctx := context.Background()
	rng := rand.New(rand.NewSource(20261207))
	val := func() *float64 {
		switch rng.Intn(5) {
		case 0, 1:
			return nil
		case 2:
			return fp(0)
		default:
			return fp(float64(rng.Intn(400)) / 8)
		}
	}
	const today = "2026-11-02"
	dates := []string{today, "2026-11-01", ""}
	for i := 0; i < 600; i++ {
		latest := dailyScoreRow{date: dates[rng.Intn(3)], hrv: val(), rhr: val(), slp: val(), deep: val(), rem: val(),
			core: val(), awake: val(), resp: val(), nightHR: val()}
		var fresh *dayRow
		if rng.Intn(3) > 0 {
			fresh = &dayRow{hrv: val(), rhr: val(), slp: val(), deep: val(), rem: val(), core: val(), awake: val(), resp: val(),
				hrvN: rng.Intn(7), rhrN: rng.Intn(3), respN: rng.Intn(20)}
		}
		want := buildReadinessEvidence(today, latest, fresh)
		got, err := readinessEvidenceSQL(ctx, pool, today, latest, fresh)
		if err != nil {
			t.Fatal(err)
		}
		compareEvidence(t, "random", want, got)
	}
}

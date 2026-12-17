package ui

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	api "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

func TestScreenEnergyTimelineFromGrid(t *testing.T) {
	loc := time.UTC
	hour := func(day string, h, bank int) storage.GridEnergyHour {
		d, err := time.Parse(time.DateOnly, day)
		if err != nil {
			t.Fatal(err)
		}
		return storage.GridEnergyHour{Date: day, LocalHour: h, HourUTC: d.Add(time.Duration(h) * time.Hour), Bank: bank}
	}
	hours := []storage.GridEnergyHour{hour("2026-06-10", 23, 10), hour("2026-06-11", 22, -4), hour("2026-06-12", 8, 74), hour("2026-06-12", 9, 73)}
	now := time.Date(2026, 6, 12, 10, 20, 0, 0, time.UTC)
	live := 72
	days := energyTimeline("2026-06-12", "ru", hours, &live, now, loc)
	if len(days) != 3 || days[0].Label != "Сегодня" || days[1].Label != "Вчера" || days[2].Label != "10.06" {
		t.Fatalf("days: %+v", days)
	}
	want := []api.ScreenEnergyPoint{{Time: "09:00", Value: 74}, {Time: "10:00", Value: 73}, {Time: "10:20", Value: 72}}
	if !slices.Equal(days[0].Points, want) {
		t.Fatalf("today: %+v", days[0].Points)
	}
	if days[1].Points[0] != (api.ScreenEnergyPoint{Time: "23:00", Value: 0}) || days[2].Points[0].Time != "23:59" {
		t.Fatalf("past: %+v %+v", days[1].Points, days[2].Points)
	}
	// Grid hours are immutable: the same hours without a live point.
	if d := energyTimeline("2026-06-12", "en", hours, nil, now, loc); len(d) != 3 || !slices.Equal(d[0].Points, want[:2]) {
		t.Fatalf("no live point: %+v", d)
	}
	// The live point must be strictly later than the last grid hour (ends 10:00).
	if d := energyTimeline("2026-06-12", "en", hours, &live, time.Date(2026, 6, 12, 10, 0, 0, 0, time.UTC), loc); !slices.Equal(d[0].Points, want[:2]) {
		t.Fatalf("live point not later than the grid: %+v", d[0].Points)
	}
	// No grid at all and no live point: nothing.
	if energyTimeline("2026-06-12", "en", nil, nil, now, loc) != nil {
		t.Fatal("empty timeline")
	}
}

func TestLiveEnergyPoint(t *testing.T) {
	b := &health.BriefingResponse{Date: "2026-06-12", EnergyBank: &health.EnergyBank{Current: 120}}
	if p := liveEnergyPoint(b, "2026-06-12"); p == nil || *p != 100 {
		t.Fatal("clamped live value")
	}
	if liveEnergyPoint(b, "2026-06-13") != nil {
		t.Fatal("other day")
	}
	for _, f := range []string{"missing_sleep_input", "activity_pending", "energy_stale", "backfilled"} {
		b.EnergyBank.Flags = []string{f}
		if liveEnergyPoint(b, "2026-06-12") != nil {
			t.Fatalf("flag %s", f)
		}
	}
	b.EnergyBank.Flags = nil
	b.EnergyBank.ValueDate = "2026-06-11"
	if liveEnergyPoint(b, "2026-06-12") != nil {
		t.Fatal("held value")
	}
	if liveEnergyPoint(&health.BriefingResponse{Date: "2026-06-12"}, "2026-06-12") != nil {
		t.Fatal("no bank")
	}
}

func TestScreenExplanationRecoveryMatch(t *testing.T) {
	data, err := os.ReadFile("../health/testdata/readiness_explanation_g1.json")
	if err != nil {
		t.Fatal(err)
	}
	var r health.ReadinessExplanation
	if err = json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	b := &health.BriefingResponse{}
	b.Date = r.Date
	b.ReadinessExplanation = &r
	b.ReadinessExplanationKey = "readiness"
	b.RecoveryPct = r.Displayed
	b.ReadinessDisplayScore = r.Displayed
	b.ReadinessRawScore = r.RawScore
	b.ReadinessCapReason = r.CapReason
	b.ReadinessConfidence = r.Confidence
	v := screens.BuildSection(screens.SectionInput{Page: api.SectionResponse{Key: "recovery", Title: "Recovery"}, Briefing: b, Lang: "en", Days: 30, GeneratedAt: time.Now()})
	v.Catalog = 8
	attachRecoveryDetail(&v, b)
	if v.Explanation == nil {
		t.Fatalf("missing recovery detail %s %d %v", r.Reader, r.Displayed, v.Hero)
	}
	if err := v.ValidateCatalog(8); err != nil {
		t.Fatal(err)
	}
	v.Explanation = nil
	b.ReadinessRawScore++
	attachRecoveryDetail(&v, b)
	if v.Explanation != nil {
		t.Fatal("different calculation")
	}
}
func TestScreenExplanationEnergyMatch(t *testing.T) {
	b := &health.BriefingResponse{}
	b.Date = "2026-03-10"
	bank := &health.EnergyBank{Capacity: 85, Current: 74, DrainSoFar: 11, ExplanationKey: "energy", SnapshotComponents: map[string]float64{"drain": 10.5, "drain_activity": 10.25, "drain_heart": .25, "drain_heart_enabled": 1}}
	b.EnergyBank = bank
	v := screens.BuildEnergy(screens.EnergyInput{Briefing: b, Catalog: 8, Lang: "en", Days: 7, GeneratedAt: time.Now()})
	attachEnergyDetail(&v, b)
	if v.Explanation == nil {
		t.Fatal("no explanation")
	}
	if err := v.ValidateCatalog(8); err != nil {
		t.Fatal(err)
	}
	v.Catalog = 7
	if v.ValidateCatalog(7) == nil {
		t.Fatal("v8 detail accepted on v7")
	}
	v.Explanation = nil
	bank.ValueDate = "2026-03-09"
	attachEnergyDetail(&v, b)
	if v.Explanation != nil {
		t.Fatal("held value")
	}
}

func TestScreenScorePublicationIsolation(t *testing.T) {
	first, second := screenReadsFixture(t), screenReadsFixture(t)
	now := time.Now().UTC().Truncate(5 * time.Minute)
	for _, f := range []screenReadsFixtureEnv{first, second} {
		if err := f.db.SaveSettings(map[string]string{"screen_config_energy_enabled": "true"}); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(f screenReadsFixtureEnv, active int) {
		_, err := f.admin.Exec(t.Context(), `INSERT INTO energy_snapshots(ts_bucket,date,bank,drain_delta,restore_delta,formula_version,flags,components)
 VALUES($1,$2,70,10,12,6,'{}',jsonb_build_object('drain',10,'drain_activity',$3::int,'drain_heart',10-$3::int,'drain_heart_enabled',1))
 ON CONFLICT(ts_bucket) DO UPDATE SET components=excluded.components`, now, now.Format(time.DateOnly), active)
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(f screenReadsFixtureEnv, want int) {
		var v api.ScreenView
		if err := json.Unmarshal(f.get(t, "/api/screens/energy?catalog=8&lang=ru"), &v); err != nil {
			t.Fatal(err)
		}
		if v.Explanation == nil {
			t.Fatalf("missing explanation, hero=%+v", v.Hero)
		}
		for _, b := range v.Explanation.Blocks {
			if b.ID == "energy.drain" && len(b.Items) == 2 && b.Items[0].Value != nil && *b.Items[0].Value == float64(-want) {
				return
			}
		}
		t.Fatal("wrong profile or stale split")
	}
	publish(first, 3)
	publish(second, 8)
	check(first, 3)
	check(second, 8)
	publish(first, 4)
	check(first, 4)
	check(second, 8)
}

func TestEnergyTimelineSkipsHoursThatAreNotMeasurements(t *testing.T) {
	loc := time.UTC
	at := func(h int) time.Time { return time.Date(2026, 6, 12, h, 0, 0, 0, time.UTC) }
	hours := []storage.GridEnergyHour{
		{Date: "2026-06-12", LocalHour: 8, HourUTC: at(8), Bank: 70},
		{Date: "2026-06-12", LocalHour: 9, HourUTC: at(9), Bank: 90, Flags: []string{"missing_sleep_input"}},
		{Date: "2026-06-12", LocalHour: 10, HourUTC: at(10), Bank: 90, Flags: []string{"activity_pending"}},
		{Date: "2026-06-12", LocalHour: 11, HourUTC: at(11), Bank: 90, Flags: []string{"energy_stale"}},
	}
	days := energyTimeline("2026-06-12", "en", hours, nil, at(12), loc)
	if len(days) != 1 || len(days[0].Points) != 1 || days[0].Points[0].Value != 70 {
		t.Fatalf("held, stale and pending hours must not be drawn: %+v", days)
	}
}

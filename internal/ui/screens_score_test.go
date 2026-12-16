package ui

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	api "health-receiver/internal/api"
	"health-receiver/internal/health"
	"health-receiver/internal/screens"
	"health-receiver/internal/storage"
)

func TestScreenEnergyTimelinePublication(t *testing.T) {
	date := "2026-06-12"
	point := func(clock string, bank int, flags ...string) storage.EnergySnapshotPoint {
		ts, err := time.Parse(time.RFC3339, "2026-06-"+clock+":00+02:00")
		if err != nil {
			t.Fatal(err)
		}
		return storage.EnergySnapshotPoint{TS: ts, Bank: bank, Flags: flags, FormulaVersion: 6}
	}
	pts := []storage.EnergySnapshotPoint{point("09T15:00", 10), point("11T23:45", -4), point("12T01:00", 1, "missing_sleep_input"), point("12T09:00", 74), point("12T09:00", 73), point("12T10:00", 72)}
	days := energyTimeline(date, "ru", 72, pts)
	if len(days) != 2 || len(days[0].Points) != 2 || days[0].Points[0].Value != 73 || days[1].Points[0].Value != 0 {
		t.Fatal(days)
	}
	if energyTimeline(date, "en", 73, pts) != nil {
		t.Fatal("mixed publications")
	}
	pts[5].Flags = []string{"energy_stale"}
	if energyTimeline(date, "en", 72, pts) != nil {
		t.Fatal("stale point")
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
	attachEnergyDetail(&v, b, nil)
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
	attachEnergyDetail(&v, b, nil)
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

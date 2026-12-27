package storage

import (
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func TestLatestEnergySnapshotCarriesStoredComponents(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	if _, err := db.pool.Exec(ctx, `INSERT INTO energy_snapshots (ts_bucket, date, bank, drain_delta, restore_delta, formula_version, flags, components)
		VALUES ('2026-12-05 08:00+00', '2026-12-05', 41, 20, 18, 3, '{imputed_sleep}',
		        '{"sleep_total_h": 6.4, "active_kcal": 540, "sustained_hr_load_z": 3.5, "sleep_quality": 0.72}')`); err != nil {
		t.Fatal(err)
	}
	snap, err := db.GetLatestEnergySnapshotForDate(ctx, "2026-12-05")
	if err != nil || snap == nil {
		t.Fatalf("snapshot %v, err %v", snap, err)
	}
	if snap.RestoreDelta != 18 || snap.Components["active_kcal"] != 540 || snap.Components["sleep_total_h"] != 6.4 {
		t.Fatalf("components not carried: %+v", snap)
	}
}

// A held day (missing_sleep_input) shows the number published for its
// value_date, not the bank recomputed for the held day itself. The day's own
// flags stay.
func TestApplyHeldEnergyValueServesPublishedValueOfItsDate(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	ins := func(ts, date string, bank, drain, restore int, flags string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO energy_snapshots (ts_bucket, date, bank, drain_delta, restore_delta, formula_version, flags, components)
			VALUES ($1, $2, $3, $4, $5, 5, $6::text[], '{"sleep_total_h": 7.5}')`, ts, date, bank, drain, restore, flags); err != nil {
			t.Fatal(err)
		}
	}
	// 2026-12-05 is the last real day: an early bucket and the end-of-day one.
	ins("2026-12-05 08:00+00", "2026-12-05", 70, 5, 20, "{}")
	ins("2026-12-05 21:00+00", "2026-12-05", 64, 30, 20, "{}")
	// 2026-12-06 is itself held; its own bank was recomputed from a rolling window.
	ins("2026-12-06 21:00+00", "2026-12-06", 52, 0, 0, "{missing_sleep_input}")
	// 2026-12-07 is held too and is the day of the briefing.
	ins("2026-12-07 09:00+00", "2026-12-07", 47, 0, 0, "{missing_sleep_input}")

	held := func() *health.BriefingResponse {
		return &health.BriefingResponse{Date: "2026-12-07", EnergyBank: &health.EnergyBank{
			Current: 47, Capacity: 47, Flags: []string{"missing_sleep_input"}}}
	}
	resp := held()
	if err := db.ApplyHeldEnergyValue(ctx, resp, "en"); err != nil {
		t.Fatal(err)
	}
	b := resp.EnergyBank
	if b.ValueDate != "2026-12-05" || b.RestoreDelta == nil || *b.RestoreDelta != 20 || b.SnapshotComponents["sleep_total_h"] != 7.5 {
		t.Fatalf("held bank is not the one of its value_date: %+v", b)
	}
	// The display macro of the 12-05 end-of-day row, never the 47 or 52 of the held days.
	want, err := db.evaluateEnergyDisplay(ctx, 64, 30, false)
	if err != nil {
		t.Fatal(err)
	}
	if b.Current != *want.Display || b.Capacity != *want.Capacity || b.DrainSoFar != *want.Drain || b.Current == 47 {
		t.Fatalf("bank %d/%d/%d, want %d/%d/%d", b.Current, b.Capacity, b.DrainSoFar, *want.Display, *want.Capacity, *want.Drain)
	}
	if len(b.Flags) != 1 || b.Flags[0] != "missing_sleep_input" {
		t.Fatalf("the held day keeps its own flags: %v", b.Flags)
	}

	// A bank that is not held is untouched.
	plain := &health.BriefingResponse{Date: "2026-12-07", EnergyBank: &health.EnergyBank{Current: 47, Capacity: 47}}
	if err := db.ApplyHeldEnergyValue(ctx, plain, "en"); err != nil || plain.EnergyBank.Current != 47 || plain.EnergyBank.ValueDate != "" {
		t.Fatalf("not held: %+v, %v", plain.EnergyBank, err)
	}
	// No earlier real value: the held number stays and no date is claimed.
	if _, err := db.pool.Exec(ctx, `DELETE FROM energy_snapshots WHERE date = '2026-12-05'`); err != nil {
		t.Fatal(err)
	}
	none := held()
	if err := db.ApplyHeldEnergyValue(ctx, none, "en"); err != nil || none.EnergyBank.Current != 47 || none.EnergyBank.ValueDate != "" {
		t.Fatalf("no value date: %+v, %v", none.EnergyBank, err)
	}
}

func TestHeldEnergyDailyAdvice(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	if _, err := db.pool.Exec(ctx, `INSERT INTO energy_snapshots (ts_bucket,date,bank,drain_delta,restore_delta,formula_version,flags,components)
 VALUES ('2026-03-27 18:00+00','2026-03-27',64,30,20,5,'{}','{}')`); err != nil {
		t.Fatal(err)
	}
	flags := []string{"missing_sleep_input"}
	for _, lang := range []string{"ru", "sr", "en"} {
		b := &health.BriefingResponse{Date: "2026-03-29"}
		ls := health.GetStrings(lang)
		if err := db.resolveBriefingGuidance(ctx, b, flags, lang, ls); err != nil {
			t.Fatal(err)
		}
		if b.EnergyBank == nil || b.EnergyBank.ValueDate != "2026-03-27" || b.TodayGuidance == nil || b.TodayGuidance.Confidence != "low" || !strings.Contains(b.TodayGuidance.Reason, "2026-03-27") || b.TodayGuidance.Action == health.InsufficientData {
			t.Fatalf("missing dated guidance in %s: %+v", lang, b.TodayGuidance)
		}
	}
	for _, tc := range []struct{ day, status, illness, want string }{
		{"2026-03-30", "missing", "", health.InsufficientData},
		{"2026-03-30", "stale", "", health.InsufficientData},
		{"2026-03-30", "fresh", "", "moderate"},
		{"2026-03-30", "fresh", "high", "rest"},
		{"2026-03-30", "missing", "moderate", "active_recovery"},
		{"2026-05-01", "missing", "", health.InsufficientData},
		{"2026-03-25", "missing", "", health.InsufficientData},
	} {
		b := &health.BriefingResponse{Date: tc.day, ReadinessToday: 90, ReadinessScore: 90, ReadinessServing: &health.ReadinessServingState{Status: tc.status, Confidence: "final"}, SleepQuality: &health.SleepQualityBreakdown{Confidence: "low"}}
		if tc.illness != "" {
			b.IllnessSuspicion = &health.IllnessSuspicion{Confidence: tc.illness}
		}
		if err := db.resolveBriefingGuidance(ctx, b, flags, "ru", health.GetStrings("ru")); err != nil {
			t.Fatal(err)
		}
		if b.TodayGuidance == nil || b.TodayGuidance.Action != tc.want || b.TodayGuidance.Label == "" || b.TodayGuidance.Reason == "" {
			t.Fatalf("%+v guidance %+v", tc, b.TodayGuidance)
		}
		d, err := db.dailyDecision(ctx, b)
		if err != nil || d.Mode != tc.want || d.Mode != health.BuildDailyDecision(b).Mode {
			t.Fatalf("%+v decision %+v err %v", tc, d, err)
		}
		if tc.day < "2026-03-27" {
			if b.EnergyBank != nil {
				t.Fatal("invented a bank before the first night")
			}
			continue
		}
		if err := db.ApplyHeldEnergyValue(ctx, b, "ru"); err != nil {
			t.Fatal(err)
		}
		if b.EnergyBank.ValueDate != "2026-03-27" || b.EnergyBank.ActionVerdict != health.InsufficientData {
			t.Fatalf("lost value date or revived advice %+v", b.EnergyBank)
		}
		if tc.want == health.InsufficientData && health.BuildMorningInsightEvidence(b, nil).Action != "" {
			t.Fatal("morning advice revived")
		}
	}
}

func TestEnergyAdviceWithoutBank(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ls := health.GetStrings("ru")
	for _, tc := range []struct{ status, confidence, reason, want string }{
		{"fresh", "final", "", "moderate"},
		{"fresh", "final", health.ReadinessStatusInsufficientComponents, ""},
		{"stale", "final", "", ""},
		{"fresh", "provisional", "", ""},
	} {
		b := &health.BriefingResponse{Date: "2026-05-01", ReadinessToday: 85, ReadinessScore: 85, ReadinessServing: &health.ReadinessServingState{Status: tc.status, Confidence: tc.confidence, Reason: tc.reason}}
		if err := db.resolveBriefingGuidance(t.Context(), b, nil, "ru", ls); err != nil {
			t.Fatal(err)
		}
		if b.EnergyBank != nil {
			t.Fatal("invented a bank")
		}
		if tc.want == "" {
			if b.TodayGuidance != nil {
				t.Fatal("invented advice from incomplete readiness")
			}
			continue
		}
		if b.TodayGuidance == nil || b.TodayGuidance.Action != tc.want || b.TodayGuidance.Reason != ls["energy_reason_readiness_only"] {
			t.Fatalf("readiness-only guidance: %+v", b.TodayGuidance)
		}
	}
}

// A finished day has one energy value: the one of the grid. Rows of an earlier formula or
// of another time zone never stand for it, and the recalculated day drops the latter.
func TestFinishedDayEnergyComesFromTheGrid(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	const day = "2026-12-05"
	ins := func(ts string, bank, formula int, flags string) {
		gridExec(t, db, `INSERT INTO energy_snapshots (ts_bucket, date, bank, drain_delta, restore_delta, formula_version, flags, components)
			VALUES ($1::timestamptz, $2, $3, 30, 20, $4, $5::text[], '{"active_kcal": 500}')`, ts, day, bank, formula, flags)
	}
	ins("2026-12-05 22:55+00", 41, 6, "{backfilled}")
	ins("2026-12-05 23:55+00", 83, 4, "{backfilled}")
	check := func(want int, components bool) {
		t.Helper()
		snap, err := db.GetLatestEnergySnapshotForDate(ctx, day)
		if err != nil || snap == nil || snap.Bank != want || (snap.Components != nil) != components {
			t.Fatalf("of the date: %+v %v, want %d", snap, err, want)
		}
		date, held, err := db.energyHeldSnapshot(ctx, "2026-12-07")
		if err != nil || date != day || held.Bank != want {
			t.Fatalf("held: %s %+v %v, want %d", date, held, err, want)
		}
		latest, err := db.latestEnergyValue(ctx, "2026-12-07")
		if err != nil || latest == nil || latest.Date != day || latest.Value != float64(want) {
			t.Fatalf("latest: %+v %v, want %d", latest, err, want)
		}
	}
	check(41, true)
	gridExec(t, db, `insert into grid_daily_composites (date, energy_eod, energy_version, computed_at) values ($1, 47, 6, now())`, day)
	check(47, false)

	loc, err := time.LoadLocation("Europe/Belgrade")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.writeHistoricalEnergyResult(ctx, day, loc, BankResult{Bank: 47, State: "fresh", FormulaVersion: 6}); err != nil {
		t.Fatal(err)
	}
	var rows, bank int
	if err := db.pool.QueryRow(ctx, `select count(*), max(bank) from energy_snapshots where date=$1`, day).Scan(&rows, &bank); err != nil || rows != 1 || bank != 47 {
		t.Fatalf("%d rows, bank %d, %v", rows, bank, err)
	}
}

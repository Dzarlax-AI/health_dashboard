package storage

import (
	"testing"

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

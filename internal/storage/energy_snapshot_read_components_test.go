package storage

import (
	"testing"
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

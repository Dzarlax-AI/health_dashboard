package storage

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"health-receiver/internal/health"
)

// The local current projection carries the solver's audit trail, so verdict formula 2 judges the
// morning capacity there too. With a negative bank (morning 60, drain 120) the display is clamped,
// MorningLevel is nil and the reconstructed capacity would have turned active_recovery into moderate.
func TestLocalShadowCurrentEnergyCarriesMorningCapacity(t *testing.T) {
	db, done := testDB(t)
	defer done()
	ctx := context.Background()
	ddl, err := os.ReadFile("../sleepshadow/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, string(ddl)); err != nil {
		t.Fatal(err)
	}
	profile, tenant, date := uuid.NewString(), "stage6_local_shadow", "2026-06-30"
	if _, err := db.pool.Exec(ctx, `INSERT INTO sleep_shadow.profile(id) VALUES ($1)`, profile); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.pool.Exec(context.Background(), `DELETE FROM sleep_shadow.energy_current WHERE profile=$1;
			DELETE FROM sleep_shadow.profile WHERE id=$1`, profile)
	})
	write := func(res BankResult) {
		t.Helper()
		tx, err := db.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := writeLocalShadowCurrentEnergy(ctx, tx, tenant, profile, date, time.Now(), res, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	verdict := func(b *health.EnergyBank) string {
		t.Helper()
		var v, r string
		var rebound bool
		if err := db.pool.QueryRow(ctx, guidanceV2SQL, nil, energyMorningCapacity(b), []float64{40, 70, 90}, []string{}, "", "").
			Scan(&v, &r, &rebound); err != nil {
			t.Fatal(err)
		}
		return v
	}

	write(BankResult{State: "fresh", Bank: -60, TodayDrain: 120, TodayRestore: 40, FormulaVersion: 6,
		Flags: []string{}, Components: EnergyComponents{"morning_capacity": 60}})
	cur, err := db.readLocalShadowCurrentEnergy(ctx, tenant, profile, date)
	if err != nil || cur == nil {
		t.Fatalf("read: %+v %v", cur, err)
	}
	if cur.Bank != -60 || cur.DrainDelta != 120 || cur.Components["morning_capacity"] != 60 {
		t.Fatalf("current projection lost the audit trail: %+v", cur)
	}
	// As the briefing builds it: clamped display 0, capacity 100 (0 + capped drain), no morning level.
	b := &health.EnergyBank{Current: 0, Capacity: 100, SnapshotComponents: cur.Components}
	if got := verdict(b); got != "active_recovery" {
		t.Fatalf("verdict on morning capacity 60: %s, want active_recovery", got)
	}

	// A row written before the column existed has no trail: the earlier fallback, no error.
	if _, err := db.pool.Exec(ctx, `UPDATE sleep_shadow.energy_current SET components=NULL WHERE profile=$1`, profile); err != nil {
		t.Fatal(err)
	}
	if cur, err = db.readLocalShadowCurrentEnergy(ctx, tenant, profile, date); err != nil || cur == nil || cur.Components != nil {
		t.Fatalf("legacy row: %+v %v", cur, err)
	}
	if got := energyMorningCapacity(&health.EnergyBank{Capacity: 100}); got != 100 {
		t.Fatalf("fallback basis %d, want the capacity", got)
	}
	if cur, err = db.readLocalShadowCurrentEnergy(ctx, tenant, profile, "2026-07-01"); err != nil || cur != nil {
		t.Fatalf("other date: %+v %v", cur, err)
	}
}

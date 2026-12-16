package storage

import (
	"context"
	"testing"
	"time"

	"health-receiver/internal/health"
)

func TestEnergyMissingRHRBriefing(t *testing.T) {
	defer withLegacyReadinessInputs()()
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	const day = "2026-08-12"
	if _, err := db.pool.Exec(ctx, `INSERT INTO daily_scores(date,hrv_avg,sleep_total,sleep_deep,sleep_rem,sleep_awake)
		SELECT ($1::date-i)::text,42+i%3,7.5,1,1.5,0.2 FROM generate_series(0,29) i`, day); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO hourly_metrics(metric_name,hour,source) VALUES('step_count',$1,'fixture')`, day+" 07:00:00"); err != nil {
		t.Fatal(err)
	}
	// Legacy formula 3 (science audit stage 6) needs no daily resting heart rate: the morning basis is
	// readiness and last night, so the fallback bank is available; a snapshot overrides its numbers and
	// a stale snapshot withholds the bank.
	check := func(want *int, status string) {
		t.Helper()
		b, err := db.GetHealthBriefing("en")
		if err != nil {
			t.Fatal(err)
		}
		if b.EnergyBank != nil {
			inputs := b.EnergyBank.LoadInputs
			if inputs == nil || inputs.Date != day || inputs.HRVZ != nil || inputs.RHRZ != nil {
				t.Fatalf("missing night baselines must stay absent before and after the snapshot override: %+v", inputs)
			}
		}
		withBank := status != "stale"
		if (b.EnergyBank != nil) != withBank || b.ReadinessScore <= 0 || b.EnergyBankStatus != status ||
			(withBank && want != nil && b.EnergyBank.Current != *want) || (withBank && b.EnergyBank.ActionVerdict == "push_hard") {
			t.Fatalf("readiness=%d bank=%+v status=%q, want current=%v status=%q", b.ReadinessScore, b.EnergyBank, b.EnergyBankStatus, want, status)
		}
	}
	check(nil, "")
	at, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatal(err)
	}
	result := BankResult{Bank: 64, State: "fresh", FormulaVersion: 3}
	if err := db.UpsertEnergySnapshotAt(ctx, "UTC", at, result); err != nil {
		t.Fatal(err)
	}
	check(&result.Bank, "")
	result.State = "stale"
	if err := db.UpsertEnergySnapshotAt(ctx, "UTC", at, result); err != nil {
		t.Fatal(err)
	}
	check(nil, "stale")
}

// A final HRV correction can drive the fallback readiness to zero while a
// same-date observed reserve remains available. A retrospective estimate
// alone cannot turn this previously withheld card into an observed reserve.
func TestEnergyObservedReserveWithoutLegacyVerdict(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := t.Context()
	day := "2026-08-12"
	at, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `insert into daily_scores(date,hrv_avg,rhr_avg,sleep_total,sleep_core,sleep_deep,sleep_rem,sleep_awake)
        select ($1::date-n)::text,case when n=0 then 42 else 90+n%4 end,60,8,5,1,2,0.4 from generate_series(0,14) n`, day); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `insert into hourly_metrics(metric_name,hour,source) values('resting_heart_rate',$1,'fixture')`, day+" 00:00"); err != nil {
		t.Fatal(err)
	}
	check := func(want *int, status string) {
		t.Helper()
		b, err := db.GetHealthBriefing("en")
		if err != nil {
			t.Fatal(err)
		}
		if b.Date != day || b.EnergyBank != nil || b.EnergyBankStatus != status || (b.EnergyBankCurrent == nil) != (want == nil) || (want != nil && *want != *b.EnergyBankCurrent) {
			t.Fatalf("date=%s readiness=%d bank=%+v standalone=%v status=%q, want %v %q", b.Date, b.ReadinessScore, b.EnergyBank, b.EnergyBankCurrent, b.EnergyBankStatus, want, status)
		}
	}
	write := func(ts time.Time, b int, state string, flags []string) {
		t.Helper()
		if err := db.UpsertEnergySnapshotAt(ctx, "UTC", ts, BankResult{Bank: b, State: state, Flags: flags, FormulaVersion: 3}); err != nil {
			t.Fatal(err)
		}
	}
	write(at.AddDate(0, 0, -1), 81, "fresh", nil)
	check(nil, "")
	write(at, 55, "fresh", []string{"backfilled"})
	check(nil, "")
	reserve := 76
	write(at, reserve, "fresh", nil)
	check(&reserve, "")
	historical := &health.BriefingResponse{Date: day}
	if err := db.applyHistoricalEnergySnapshot(ctx, historical, day, "en"); err != nil || historical.EnergyBank != nil || historical.EnergyBankCurrent != nil {
		t.Fatalf("historical replay without a verdict exposed an observed bank: %+v, %v", historical.EnergyBankCurrent, err)
	}
	zero := 0
	write(at, -5, "fresh", nil)
	check(&zero, "")
	write(at, 0, "stale", nil)
	check(nil, "stale")
}

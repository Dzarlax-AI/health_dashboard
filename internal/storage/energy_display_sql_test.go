package storage

import (
	"context"
	"math"
	"os"
	"testing"

	"health-receiver/internal/testdb"
)

// energyDisplayOracle is the pre-macro Go arithmetic from briefing.go and
// EnergyBank.Level, kept only as the parity reference for the dbt macro.
type energyDisplayOracle struct {
	Status                   string
	Display, Drain, Capacity int
	Morning                  *int
	Band                     string
	Fill                     *int
}

func energyDisplayGoOracle(bank, drainDelta int, stale bool) energyDisplayOracle {
	if stale {
		return energyDisplayOracle{Status: "stale"}
	}
	display := max(0, min(100, bank))
	drain := max(0, drainDelta)
	capacity := min(100, display+drain)
	var morning *int
	if bank >= 0 && drainDelta >= 0 && bank+drainDelta <= 100 {
		m := capacity
		morning = &m
	}
	var fill *int
	if capacity > 0 {
		f := int(math.Round(float64(display) * 100 / float64(capacity)))
		fill = &f
	}
	band := "critical"
	switch {
	case display >= 70:
		band = "good"
	case display >= 40:
		band = "medium"
	case display >= 20:
		band = "low"
	}
	return energyDisplayOracle{Status: "ok", Display: display, Drain: drain, Capacity: capacity, Morning: morning, Band: band, Fill: fill}
}

func TestEnergyDisplayMacroParity(t *testing.T) {
	if os.Getenv(testdb.EnableEnv) != "1" {
		t.Skipf("%s=1 not set; skipping DB integration test", testdb.EnableEnv)
	}
	ctx := context.Background()
	pool, err := testdb.NewPool(ctx, testdb.DSN(t), "")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	type fixture struct {
		name        string
		bank, drain int
		stale       bool
	}
	fixtures := []fixture{
		{"bank below zero", -5, 10, false},
		{"bank below zero no drain", -3, 0, false},
		{"bank above hundred", 105, 0, false},
		{"bank above hundred with drain", 120, 15, false},
		{"exactly zero", 0, 0, false},
		{"exactly hundred", 100, 0, false},
		{"hundred with drain", 100, 5, false},
		{"zero with drain", 0, 12, false},
		{"drain negative", 50, -7, false},
		{"drain negative large bank", 100, -20, false},
		{"capacity zero", 0, 0, false},
		{"capacity zero negative bank", -4, 0, false},
		{"stale", 60, 5, true},
		{"stale above hundred", 140, -3, true},
		{"band 69", 69, 0, false},
		{"band 70", 70, 0, false},
		{"band 39", 39, 0, false},
		{"band 40", 40, 0, false},
		{"band 19", 19, 0, false},
		{"band 20", 20, 0, false},
		{"fill half up", 1, 7, false},
		{"fill third", 1, 2, false},
		{"fill two thirds", 2, 1, false},
		{"mid range with drain", 70, 30, false},
	}
	for _, f := range fixtures {
		t.Run(f.name, func(t *testing.T) {
			want := energyDisplayGoOracle(f.bank, f.drain, f.stale)
			got, err := (&DB{pool: pool}).evaluateEnergyDisplay(ctx, f.bank, f.drain, f.stale)
			if err != nil {
				t.Fatal(err)
			}
			checkEnergyDisplayParity(t, want, got)
		})
	}

	t.Run("no value today", func(t *testing.T) {
		var d energyDisplay
		err := pool.QueryRow(ctx, energyDisplayQuery, nil, 0, false).Scan(
			&d.Status, &d.Display, &d.Drain, &d.Capacity, &d.MorningLevel, &d.Band, &d.FillPct)
		if err != nil {
			t.Fatal(err)
		}
		if d.Status != "no_value" || d.Display != nil || d.Drain != nil || d.Capacity != nil || d.MorningLevel != nil || d.Band != nil || d.FillPct != nil {
			t.Fatalf("no-value row must carry no numbers, got %+v", d)
		}
	})
}

func checkEnergyDisplayParity(t *testing.T, want energyDisplayOracle, got energyDisplay) {
	t.Helper()
	if got.Status != want.Status {
		t.Fatalf("status: macro %q, Go %q", got.Status, want.Status)
	}
	if want.Status != "ok" {
		if got.Display != nil || got.Capacity != nil || got.MorningLevel != nil || got.Band != nil || got.FillPct != nil {
			t.Fatalf("stale row must carry no numbers, got %+v", got)
		}
		return
	}
	if got.Display == nil || *got.Display != want.Display {
		t.Fatalf("display: macro %v, Go %d", got.Display, want.Display)
	}
	if got.Drain == nil || *got.Drain != want.Drain {
		t.Fatalf("drain: macro %v, Go %d", got.Drain, want.Drain)
	}
	if got.Capacity == nil || *got.Capacity != want.Capacity {
		t.Fatalf("capacity: macro %v, Go %d", got.Capacity, want.Capacity)
	}
	if (got.MorningLevel == nil) != (want.Morning == nil) || (want.Morning != nil && *got.MorningLevel != *want.Morning) {
		t.Fatalf("morning level: macro %v, Go %v", got.MorningLevel, want.Morning)
	}
	if got.Band == nil || *got.Band != want.Band {
		t.Fatalf("band: macro %v, Go %q", got.Band, want.Band)
	}
	if (got.FillPct == nil) != (want.Fill == nil) || (want.Fill != nil && *got.FillPct != *want.Fill) {
		t.Fatalf("fill_pct: macro %v, Go %v", got.FillPct, want.Fill)
	}
}

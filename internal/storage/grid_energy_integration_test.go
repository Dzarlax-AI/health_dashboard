package storage

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"health-receiver/internal/health"
)

// Unified grid phase 2: the hourly energy bank. Each test seeds a run of
// completed days (the last one yesterday, so the hour cap of "today" never
// makes a result depend on the clock time), builds the aggregates and the
// sustained HR load, and rebuilds the grid.

const gridEnergyDays = 42

// gridEnergyNoKcalDay is the day (counted back from yesterday) that has no
// active energy before noon.
const gridEnergyNoKcalBack = 5

type gridEnergySeed struct {
	from, to string
	dates    []string
}

func gridEnergyConfigure(t *testing.T, db *DB, version int) {
	t.Helper()
	if err := db.SaveSettings(map[string]string{
		"timezone":                    "UTC",
		"energy.formula_version":      fmt.Sprint(version),
		"energy.stress_drain_enabled": "true",
	}); err != nil {
		t.Fatal(err)
	}
}

// seedGridEnergy seeds gridEnergyDays days ending yesterday: a staged night
// (onset 23:00 the evening before, wake 06:30..07:30), active energy at every
// awake hour (except before noon on one day), heart rate every five minutes
// through the awake window and low heart rate overnight. Then it builds the
// aggregates and the sustained load.
func seedGridEnergy(t *testing.T, db *DB) gridEnergySeed {
	t.Helper()
	ctx := context.Background()
	yesterday := time.Now().UTC().AddDate(0, 0, -1)
	first := yesterday.AddDate(0, 0, -(gridEnergyDays - 1))
	seed := gridEnergySeed{from: first.Format(isoDate), to: yesterday.Format(isoDate)}
	var points []MetricPoint
	stamp := func(day time.Time, h, m int) string {
		return fmt.Sprintf("%s %02d:%02d:00 +0000", day.Format(isoDate), h, m)
	}
	for i := 0; i < gridEnergyDays; i++ {
		d := first.AddDate(0, 0, i)
		seed.dates = append(seed.dates, d.Format(isoDate))
		prev := d.AddDate(0, 0, -1)
		wakeMin := 30 + 15*(i%5) // 06:30 .. 07:30
		// Night: onset 23:00 (previous evening) to wake.
		night := []struct {
			name  string
			day   time.Time
			h, m  int
			hours float64
		}{
			{"sleep_core", prev, 23, 0, 2.0},
			{"sleep_deep", d, 1, 0, 1.3},
			{"sleep_rem", d, 2, 20, 1.6},
			{"sleep_core", d, 3, 56, 1.5},
		}
		for _, s := range night {
			points = append(points, MetricPoint{MetricName: s.name, Units: "hr", Date: stamp(s.day, s.h, s.m), Source: "Apple Watch", Qty: s.hours})
		}
		// A short last stage so the night ends at the wake minute.
		points = append(points, MetricPoint{MetricName: "sleep_core", Units: "hr", Date: stamp(d, 5, 26),
			Source: "Apple Watch", Qty: float64(60+wakeMin-26) / 60})
		// The night's daily summary at midnight of the wake date (the aggregate's sleep source).
		for _, sm := range []struct {
			name string
			qty  float64
		}{{"sleep_total", 7.0 + float64(i%4)*0.25}, {"sleep_deep", 1.2}, {"sleep_rem", 1.6}, {"sleep_core", 3.9}, {"sleep_awake", 0.3}} {
			points = append(points, MetricPoint{MetricName: sm.name, Units: "hr", Date: stamp(d, 0, 0), Source: "Apple Watch", Qty: sm.qty})
		}
		// Overnight heart rate (low) and awake heart rate every five minutes.
		for h := 0; h < 6; h++ {
			for m := 0; m < 60; m += 20 {
				points = append(points, MetricPoint{MetricName: "heart_rate", Units: "count/min", Source: "Apple Watch",
					Date: stamp(d, h, m), Qty: float64(50 + (i+h+m)%5)})
			}
		}
		for h := 8; h <= 22; h++ {
			for m := 0; m < 60; m += 5 {
				points = append(points, MetricPoint{MetricName: "heart_rate", Units: "count/min", Source: "Apple Watch",
					Date: stamp(d, h, m), Qty: float64(66 + (i*3+h+m)%11 + 3*(h%4))})
			}
		}
		for h := 8; h <= 21; h++ {
			if i == gridEnergyDays-gridEnergyNoKcalBack && h < 12 {
				continue
			}
			points = append(points, MetricPoint{MetricName: "active_energy", Units: "kcal", Source: "Apple Watch",
				Date: stamp(d, h, 10), Qty: float64(35 + (i+h)%7*9)})
		}
	}
	insertHRVRepairPoints(t, db, points)
	if err := db.UpsertRecentCache(seed.dates, false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE daily_scores SET baseline_hr_overnight = 52 WHERE baseline_hr_overnight IS NULL`); err != nil {
		t.Fatal(err)
	}
	if err := db.upsertSustainedHRLoadRangeContext(ctx, seed.from, seed.to, time.UTC); err != nil {
		t.Fatal(err)
	}
	return seed
}

type gridEnergyHour struct {
	bank  *int
	drain *float64
	load  *float64
	flags []string
}

func readGridEnergyHours(t *testing.T, db *DB, from, to string) map[string][]gridEnergyHour {
	t.Helper()
	rows, err := db.pool.Query(context.Background(), `select date, local_hour, energy_bank, energy_drain::text::float8,
		hr_load_z::text::float8, flags from grid_hourly_composites where date between $1 and $2 order by date, local_hour`, from, to)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string][]gridEnergyHour{}
	for rows.Next() {
		var d string
		var h int
		var bank *int
		var drain, load *float64
		var flags []string
		if err := rows.Scan(&d, &h, &bank, &drain, &load, &flags); err != nil {
			t.Fatal(err)
		}
		if h != len(out[d]) {
			t.Fatalf("%s: hour %d out of sequence (have %d hours)", d, h, len(out[d]))
		}
		out[d] = append(out[d], gridEnergyHour{bank, drain, load, flags})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGridEnergyMatchesDayBank(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	gridEnergyConfigure(t, db, 6)
	seed := seedGridEnergy(t, db)
	if err := db.rebuildGridRange(ctx, seed.from, seed.to); err != nil {
		t.Fatal(err)
	}
	cfg := db.GetEnergyConfig()
	if cfg.FormulaVersion != 6 || !cfg.StressDrainEnabled {
		t.Fatalf("energy config %+v", cfg)
	}
	hours := readGridEnergyHours(t, db, seed.from, seed.to)

	var banked, loads, stale, checked int
	for _, date := range seed.dates {
		hs := hours[date]
		if len(hs) != 24 {
			t.Fatalf("%s: %d hours, want 24", date, len(hs))
		}
		res, _, err := db.evaluateEnergyBankSQL(ctx, date, cfg, nil, false)
		if err != nil {
			t.Fatalf("%s: %v", date, err)
		}
		var eod *int
		var sustained *float64
		if err := db.pool.QueryRow(ctx, `select c.energy_eod, (select sustained_hr_load::text::float8 from daily_scores where date=$1)
			from grid_daily_composites c where c.date=$1`, date).Scan(&eod, &sustained); err != nil {
			t.Fatalf("%s: %v", date, err)
		}
		if res.State == "stale" {
			stale++
			if eod != nil {
				t.Errorf("%s: stale day has energy_eod %d, want NULL", date, *eod)
			}
			if hs[23].bank != nil {
				t.Errorf("%s: stale day has hour-23 bank %d, want NULL", date, *hs[23].bank)
			}
			continue
		}
		if eod == nil || *eod != res.Bank {
			t.Errorf("%s: energy_eod %v, day bank %d", date, eod, res.Bank)
		}
		h23 := hs[23]
		if slices.Contains(h23.flags, gridEnergyWindowLeft) {
			continue // the awake window ends after midnight: hour 23 is not the day's end
		}
		checked++
		if h23.bank == nil || *h23.bank != res.Bank {
			t.Errorf("%s: hour-23 bank %v, day bank %d (flags %v)", date, h23.bank, res.Bank, h23.flags)
		} else {
			banked++
		}
		if sustained != nil || h23.load != nil {
			if sustained == nil || h23.load == nil || *sustained != *h23.load {
				t.Errorf("%s: hour-23 hr_load_z %v, daily sustained_hr_load %v (flags %v)", date, h23.load, sustained, h23.flags)
			} else {
				loads++
			}
		}
	}
	if checked < 30 || banked != checked {
		t.Fatalf("checked %d days, %d matched the day bank (stale %d); want >= 30 and all", checked, banked, stale)
	}
	if loads == 0 {
		t.Fatalf("no day had a sustained HR load: the hour-23 load comparison was vacuous")
	}
	if stale > 0 {
		t.Logf("%d stale days", stale)
	}
}

func TestGridEnergyHoursBeforeWake(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	gridEnergyConfigure(t, db, 6)
	seed := seedGridEnergy(t, db)
	if err := db.rebuildGridRange(ctx, seed.from, seed.to); err != nil {
		t.Fatal(err)
	}
	hours := readGridEnergyHours(t, db, seed.from, seed.to)
	checked, rebased := 0, 0
	// Skip the first week: the window of days before it is not complete.
	for i := 7; i < len(seed.dates); i++ {
		date := seed.dates[i]
		hs := hours[date]
		var sleepTotal *float64
		if err := db.pool.QueryRow(ctx, `select sleep_total::text::float8 from daily_scores where date=$1`, date).Scan(&sleepTotal); err != nil {
			t.Fatal(err)
		}
		if sleepTotal == nil || hs[0].bank == nil {
			continue
		}
		pending := 0
		for h := 0; h < 24 && slices.Contains(hs[h].flags, "sleep_pending"); h++ {
			pending++
			if hs[h].bank == nil || *hs[h].bank != *hs[0].bank {
				t.Errorf("%s hour %d: bank %v differs from hour 0 %d", date, h, hs[h].bank, *hs[0].bank)
			}
			if hs[h].drain != nil && *hs[h].drain != 0 {
				t.Errorf("%s hour %d: drain %v before wake", date, h, *hs[h].drain)
			}
		}
		// The night is over around 06:30..07:30: the first six hours at least
		// end before it, and the bank carried is the previous day's end.
		if pending < 6 || pending > 8 {
			t.Errorf("%s: %d sleep_pending hours, want 6..8", date, pending)
			continue
		}
		// Before wake the reader sees yesterday's end-of-day bank, not the
		// day run's own start: no step at midnight.
		var prevEOD *int
		if err := db.pool.QueryRow(ctx, `select energy_eod::int from grid_daily_composites where date=$1`, seed.dates[i-1]).Scan(&prevEOD); err != nil {
			t.Fatal(err)
		}
		if prevEOD != nil && *hs[0].bank != *prevEOD {
			t.Errorf("%s: bank before wake %d, want yesterday's end %d", date, *hs[0].bank, *prevEOD)
		}
		if prevEOD != nil {
			rebased++
		}
		for h := pending; h < 24; h++ {
			if slices.Contains(hs[h].flags, "sleep_pending") {
				t.Errorf("%s hour %d: sleep_pending after wake", date, h)
			}
		}
		checked++
	}
	if checked < 20 || rebased < 20 {
		t.Fatalf("only %d days checked, %d against yesterday's end", checked, rebased)
	}
}

func TestGridEnergyActivityPending(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	gridEnergyConfigure(t, db, 6)
	seed := seedGridEnergy(t, db)
	if err := db.rebuildGridRange(ctx, seed.from, seed.to); err != nil {
		t.Fatal(err)
	}
	hours := readGridEnergyHours(t, db, seed.from, seed.to)
	date := seed.dates[len(seed.dates)-gridEnergyNoKcalBack]
	// No active energy until 12:10: hours 0..11 end before any sample.
	for h := 0; h < 12; h++ {
		if !slices.Contains(hours[date][h].flags, "activity_pending") {
			t.Errorf("%s hour %d: flags %v, want activity_pending", date, h, hours[date][h].flags)
		}
	}
	if slices.Contains(hours[date][12].flags, "activity_pending") {
		t.Errorf("%s hour 12 has kcal so far but is activity_pending: %v", date, hours[date][12].flags)
	}
	// A normal day has kcal from 08:10: hours 0..7 pending, 8 on not.
	other := seed.dates[len(seed.dates)-2]
	if slices.Contains(hours[other][8].flags, "activity_pending") || !slices.Contains(hours[other][7].flags, "activity_pending") {
		t.Errorf("%s: hours 7/8 flags %v / %v", other, hours[other][7].flags, hours[other][8].flags)
	}
	// Pending activity is a missing input, not a zero drain that lowers the bank:
	// the bank of a pending hour never exceeds... the incoming plus its restore.
	for h := 0; h < 12; h++ {
		if hours[date][h].drain != nil && *hours[date][h].drain != 0 {
			t.Errorf("%s hour %d: drain %v while activity is pending", date, h, *hours[date][h].drain)
		}
	}
}

func TestGridEnergyOldFormulaIsUnsupported(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	gridEnergyConfigure(t, db, 5)
	seed := seedGridEnergy(t, db)
	if err := db.rebuildGridRange(ctx, seed.from, seed.to); err != nil {
		t.Fatal(err)
	}
	var banks, flagged, days int
	if err := db.pool.QueryRow(ctx, `select count(*) from grid_hourly_composites where energy_bank is not null or energy_drain is not null
		or energy_restore is not null or energy_version is not null`).Scan(&banks); err != nil {
		t.Fatal(err)
	}
	if banks != 0 {
		t.Fatalf("%d hours carry energy under formula 5", banks)
	}
	if err := db.pool.QueryRow(ctx, `select count(*), count(*) filter (where $1 = any(flags)), count(*) filter (where energy_eod is not null)
		from grid_daily_composites where date between $2 and $3`, gridEnergyUnsupported, seed.from, seed.to).Scan(&days, &flagged, &banks); err != nil {
		t.Fatal(err)
	}
	if days != gridEnergyDays || flagged != days || banks != 0 {
		t.Fatalf("daily rows %d, flagged %d, with energy_eod %d; want %d, all, none", days, flagged, banks, gridEnergyDays)
	}
}

func journalRows(t *testing.T, db *DB) int {
	t.Helper()
	var n int
	if err := db.pool.QueryRow(context.Background(), `select count(*) from hdbt_decision_inputs`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestGridRebuildWritesNoDecisionJournal(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	gridEnergyConfigure(t, db, 6)
	seed := seedGridEnergy(t, db)
	// The sustained writer itself journals its decisions: the guard is vacuous otherwise.
	before := journalRows(t, db)
	if before == 0 {
		t.Fatal("the sustained writer left no journal rows: the no-journal check would be vacuous")
	}
	var load int
	if err := db.pool.QueryRow(ctx, `select count(*) from daily_scores where sustained_hr_load is not null`).Scan(&load); err != nil || load == 0 {
		t.Fatalf("days with a sustained load = %d, %v", load, err)
	}
	if err := db.rebuildGridRange(ctx, seed.from, seed.to); err != nil {
		t.Fatal(err)
	}
	if after := journalRows(t, db); after != before {
		t.Fatalf("journal rows %d before the grid rebuild, %d after", before, after)
	}
	// Nor does the grid touch the stored daily loads.
	var after int
	if err := db.pool.QueryRow(ctx, `select count(*) from daily_scores where sustained_hr_load is not null`).Scan(&after); err != nil || after != load {
		t.Fatalf("daily sustained loads %d before, %d after, %v", load, after, err)
	}
}

func sortedDirtyDates(t *testing.T, db *DB) []string {
	t.Helper()
	st, err := db.LoadCacheMaintenance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for d := range st.Dirty {
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

func TestSaveSleepGoalMarksDirty(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if got := sortedDirtyDates(t, db); len(got) != 0 {
		t.Fatalf("dirty dates before: %v", got)
	}
	// An old effective date: settled days are not rewritten, the unsettled week is.
	if err := db.SaveSleepGoal(ctx, health.SleepGoal{EffectiveDate: "2026-03-01", Hours: 8, Version: "v1"}, now); err != nil {
		t.Fatal(err)
	}
	if got := sortedDirtyDates(t, db); strings.Join(got, ",") != "2026-11-23" {
		t.Fatalf("dirty dates after an old goal = %v, want [2026-11-23]", got)
	}
	// A recent effective date marks that date.
	if err := db.SaveSleepGoal(ctx, health.SleepGoal{EffectiveDate: "2026-11-27", Hours: 7.5, Version: "v1"}, now); err != nil {
		t.Fatal(err)
	}
	if got := sortedDirtyDates(t, db); strings.Join(got, ",") != "2026-11-23,2026-11-27" {
		t.Fatalf("dirty dates after a recent goal = %v, want [2026-11-23 2026-11-27]", got)
	}
}

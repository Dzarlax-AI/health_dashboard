package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// gridLayerTables are the tables of each layer; the composite tables belong to
// three layers. grid_day_conclusions is the record of what was published and is
// never rebuilt.
var gridLayerTables = map[gridLayer][]string{
	gridLayerMeasured:    {"grid_hourly_measured", "grid_daily_measured"},
	gridLayerLoads:       {"grid_daily_baselines", "grid_hourly_composites", "grid_daily_composites"},
	gridLayerEnergy:      {"grid_hourly_composites", "grid_daily_composites"},
	gridLayerStress:      {"grid_daily_baselines", "grid_hourly_composites", "grid_daily_composites"},
	gridLayerSleep:       {"grid_daily_sleep", "sleep_duration_balance_snapshot"},
	gridLayerReadiness:   {"grid_daily_readiness", "grid_daily_illness", "grid_daily_guidance", "grid_daily_inputs", "grid_daily_nights"},
	gridLayerVerdict:     {"grid_daily_verdict"},
	gridLayerConclusions: {"grid_daily_norm", "grid_hourly_conclusions"},
}

// gridRowText is a stored row with its numbers at 6 significant digits: the
// order PostgreSQL adds values in is not fixed, so the last digits of a sum or
// a mean differ between two runs of the same code.
func gridRowText(t *testing.T, raw string) string {
	t.Helper()
	var row map[string]any
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		t.Fatal(err)
	}
	var round func(v any) any
	round = func(v any) any {
		switch x := v.(type) {
		case float64:
			return strconv.FormatFloat(x, 'g', 6, 64)
		case []any:
			for i := range x {
				x[i] = round(x[i])
			}
		case map[string]any:
			for k := range x {
				x[k] = round(x[k])
			}
		}
		return v
	}
	out, err := json.Marshal(round(row))
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// gridRows is every row of the grid and of the tables it writes, without the
// time it was computed; today's rows are left out (they follow the clock).
func gridRows(t *testing.T, db *DB, today string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, tables := range gridLayerTables {
		for _, table := range tables {
			if out[table] != nil {
				continue
			}
			date := "date"
			if table == "sleep_duration_balance_snapshot" {
				date = "wake_date"
			}
			rows, err := db.pool.Query(context.Background(), fmt.Sprintf(`select (to_jsonb(x) - 'computed_at' - 'calculated_at' - 'updated_at' - 'created_at')::text
				from %s x where %s::text < $1`, table, date), today)
			if err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			list, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			out[table] = []string{}
			for _, raw := range list {
				out[table] = append(out[table], gridRowText(t, raw))
			}
			sort.Strings(out[table])
		}
	}
	return out
}

func gridRowsDiffer(want, got map[string][]string) []string {
	var out []string
	for table := range want {
		if len(want[table]) != len(got[table]) {
			out = append(out, fmt.Sprintf("%s: %d rows, want %d", table, len(got[table]), len(want[table])))
			continue
		}
		for i := range want[table] {
			if want[table][i] != got[table][i] {
				out = append(out, fmt.Sprintf("%s:\n got %s\nwant %s", table, got[table][i], want[table][i]))
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// gridLayerFixture is a few months of history up to yesterday, fully built.
func gridLayerFixture(t *testing.T) (db *DB, cleanup func(), from, today string) {
	t.Helper()
	db, cleanup = testDB(t)
	loc, _ := time.LoadLocation(fxTZ)
	today = time.Now().In(loc).Format(isoDate)
	from = subtractDays(today, 100)
	if err := db.SaveSettings(map[string]string{"timezone": fxTZ}); err != nil {
		t.Fatal(err)
	}
	seedPhaseChunkFixture(t, db, from, subtractDays(today, 1))
	runFullMaintenance(t, db)
	analyzeV5(t, db)
	return db, cleanup, from, today
}

// gridLayerDamage changes the values a layer stores, as an older rule of it
// would have stored them.
var gridLayerDamage = map[gridLayer][]string{
	gridLayerMeasured: {`update grid_hourly_measured set steps = steps * 2, active_kcal = active_kcal * 2`,
		`update grid_daily_measured set steps = steps * 2, active_kcal = active_kcal * 2`},
	gridLayerLoads: {`update grid_daily_baselines set usual_steps_median = usual_steps_median * 3, hrv_mean_ln = hrv_mean_ln + 1`,
		`update grid_hourly_composites set load_pct = load_pct * 3, flags = array_remove(flags, 'thin_baseline')`,
		`update grid_daily_composites set load_pct = load_pct * 3, night_hrv = night_hrv + 5, night_rhr = night_rhr + 5`},
	gridLayerEnergy: {`update grid_hourly_composites set energy_bank = 5, energy_drain = 1, flags = array_append(flags, 'energy_stale') where energy_version is not null`,
		`update grid_daily_composites set energy_eod = 5 where energy_version is not null`},
	gridLayerStress: {`update grid_hourly_composites set stress_z = 9, day_stress_so_far = 9, flags = array_append(flags, 'stress_old') where stress_version is not null`,
		`update grid_daily_composites set day_stress = 9, rest_hours = 1 where stress_version is not null`,
		`update grid_daily_baselines set rest_hr_center = 40, stress_p90 = 9`},
	gridLayerSleep: {`update grid_daily_sleep set sri = 11 where sri is not null`},
	gridLayerReadiness: {`update grid_daily_readiness set display_score = 20, raw_score = 20 where raw_score is not null`,
		`update grid_daily_illness set confidence = 'high'`, `update grid_daily_nights set sleep_hours = 3`,
		`update grid_daily_guidance set trends = '{}'`},
	gridLayerVerdict:     {`update grid_daily_verdict set morning_capacity = 1, reason = 'old'`},
	gridLayerConclusions: {`update grid_daily_norm set ref_steps = 1, run = 3`, `update grid_hourly_conclusions set kind = 'room', load_usual = 1`},
}

// TestGridLayerBumpEqualsFullRebuild is the oracle of the dependency graph. For
// every layer it turns the history into the one an older rule of that layer
// would have left: the layer's values are changed and every other layer is
// rebuilt on top of them. Then the layer's rule changes and the ordinary
// maintenance runs. It must rebuild the layer and its declared consumers only,
// and end with the rows of a full rebuild; a consumer missing from the graph
// keeps its old rows and fails here. One layer's run is interrupted and resumed.
func TestGridLayerBumpEqualsFullRebuild(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	oldChunk := maintenanceGridChunkDates
	maintenanceGridChunkDates = 40
	defer func() { maintenanceGridChunkDates, gridLayersObserver, maintenanceUnitObserver = oldChunk, nil, nil }()
	db, cleanup, from, today := gridLayerFixture(t)
	defer cleanup()
	defer db.SetRepairParallelism(1)
	ctx := context.Background()

	rebuild := func(layers gridLayerSet) {
		t.Helper()
		for d := from; d <= today; {
			last := min(subtractDays(d, 1-maintenanceGridChunkDates), today)
			if err := db.rebuildGridRange(withGridLayers(ctx, layers), d, last); err != nil {
				t.Fatal(err)
			}
			d = subtractDays(last, -1)
		}
	}
	rebuild(allGridLayers)
	want := gridRows(t, db, today)
	for table, rows := range want {
		if len(rows) == 0 && table != "sleep_duration_balance_snapshot" {
			t.Fatalf("fixture too weak: %s is empty", table)
		}
	}
	const keys = `key in ('` + cacheMaintenanceSettingKey + `','` + cacheMaintenancePhasesSettingKey + `','` + cacheMaintenanceGridLayersSettingKey + `')`
	gridExec(t, db, `create table if not exists _grid_layer_journal as select * from settings where false`)
	defer gridExec(t, db, `drop table _grid_layer_journal`)
	gridExec(t, db, `truncate _grid_layer_journal`)
	gridExec(t, db, `insert into _grid_layer_journal select * from settings where `+keys)

	for l := gridLayer(0); l < gridLayerCount; l++ {
		t.Run(l.String(), func(t *testing.T) {
			gridExec(t, db, `delete from settings where `+keys)
			gridExec(t, db, `insert into settings select * from _grid_layer_journal`)
			for _, damage := range gridLayerDamage[l] {
				gridExec(t, db, damage)
			}
			rebuild(allGridLayers &^ gridLayersOf(l))
			if len(gridRowsDiffer(want, gridRows(t, db, today))) == 0 {
				t.Fatal("the damage changed nothing: the oracle is vacuous")
			}

			defer withVersionBump(t, bumpGridLayer(l))()
			db.SetRepairParallelism(1 + 2*int(l%2))
			var seen gridLayerSet
			units := 0
			gridLayersObserver = func(layers gridLayerSet, _, _ string) { seen |= layers; units++ }
			defer func() { gridLayersObserver = nil }()
			run := func(ctx context.Context) error {
				return db.RunCacheMaintenance(ctx, fxTZ, func([]string) error { return nil })
			}
			if l == gridLayerEnergy || l == gridLayerSleep { // lanes 1 and 1
				stop, cancel := context.WithCancel(ctx)
				defer cancel()
				gridLayersObserver = func(layers gridLayerSet, _, _ string) {
					seen |= layers
					if units++; units == 2 {
						cancel()
					}
				}
				if err := run(stop); err == nil {
					t.Fatal("the run was not interrupted")
				}
				if st, err := db.LoadCacheMaintenance(ctx); err != nil || st.Phase != CacheMaintenancePhaseGrid || st.NextDate <= from {
					t.Fatalf("interrupted at %s %s: %v", st.Phase, st.NextDate, err)
				}
				gridLayersObserver = func(layers gridLayerSet, _, _ string) { seen |= layers; units++ }
			}
			if err := run(ctx); err != nil {
				t.Fatal(err)
			}
			if seen != gridLayerClosures[l] || units == 0 {
				t.Errorf("rebuilt %s in %d units, want %s", seen, units, gridLayerClosures[l])
			}
			if diff := gridRowsDiffer(want, gridRows(t, db, today)); len(diff) > 0 {
				t.Errorf("differs from the full rebuild:\n%s", strings.Join(diff, "\n"))
			}
			// The run certified the new rules: a further change starts from them.
			var raw string
			if err := db.pool.QueryRow(ctx, `select value from settings where key=$1`, cacheMaintenanceGridLayersSettingKey).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if doc, ok := decodeGridLayersDoc(raw); !ok || doc.CompletedIdentity != CacheMaintenanceIdentity() ||
				!sameStringMap(doc.Layers, currentCacheMaintenanceVersions().gridLayerComponents()) {
				t.Errorf("layer document after the run: %s", raw)
			}
		})
	}

	// A dirty-date repair runs every layer, whatever the last run selected; a
	// partial rebuild leaves the settled obligations to the live readers.
	var seen []gridLayerSet
	gridLayersObserver = func(layers gridLayerSet, _, _ string) { seen = append(seen, layers) }
	if err := db.RepairHistoricalDependencies(ctx, []string{subtractDays(today, 2)}, fxTZ, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, layers := range seen {
		if layers != allGridLayers {
			t.Errorf("the repair ran %s", layers)
		}
	}
	if len(seen) == 0 {
		t.Error("the repair rebuilt no grid date")
	}
	old := subtractDays(today, 50)
	gridExec(t, db, `insert into grid_pending_settled (date, layer, noted_at) values ($1, 'grid', now())`, old)
	pending := func() (n int) {
		_ = db.pool.QueryRow(ctx, `select count(*) from grid_pending_settled where date = $1`, old).Scan(&n)
		return n
	}
	rebuild(gridLayersOf(gridLayerStress))
	if pending() != 1 {
		t.Error("a partial rebuild dropped a settled obligation")
	}
	rebuild(allGridLayers)
	if pending() != 0 {
		t.Error("a full rebuild kept a settled obligation")
	}
}

// gridLayerReadExemptions are table reads without an edge: the reader takes only
// columns of the other layers that share the table.
var gridLayerReadExemptions = map[[2]gridLayer]string{
	{gridLayerStress, gridLayerConclusions}: "conclusions read load_pct and energy_bank of grid_hourly_composites",
}

// TestGridLayerReadsMatchTheGraph runs every layer in a transaction of its own
// and asks PostgreSQL which grid tables it scanned: each must belong to the
// layer or to a declared producer.
func TestGridLayerReadsMatchTheGraph(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-month fixture")
	}
	db, cleanup, from, today := gridLayerFixture(t)
	defer cleanup()
	ctx := context.Background()
	steps := map[gridLayer]func(*DB) error{
		gridLayerMeasured:    func(d *DB) error { return d.rebuildGridMeasured(ctx, from, today) },
		gridLayerLoads:       func(d *DB) error { return d.rebuildGridLoads(ctx, from, today) },
		gridLayerEnergy:      func(d *DB) error { return d.rebuildGridEnergy(ctx, from, today) },
		gridLayerStress:      func(d *DB) error { return d.rebuildGridStress(ctx, from, today) },
		gridLayerSleep:       func(d *DB) error { return d.rebuildGridSleep(ctx, from, today) },
		gridLayerReadiness:   func(d *DB) error { return d.rebuildGridReadiness(ctx, from, today) },
		gridLayerVerdict:     func(d *DB) error { return d.rebuildGridVerdict(ctx, from, today) },
		gridLayerConclusions: func(d *DB) error { return d.rebuildGridConclusions(ctx, from, today) },
	}
	known := map[string][]gridLayer{}
	for l, tables := range gridLayerTables {
		for _, table := range tables {
			known[table] = append(known[table], l)
		}
	}
	// Written by the baseline phase, by step 7 and by the publisher of today.
	outside := map[string]bool{"grid_device_nights": true, "grid_lead_device": true, "grid_pending_settled": true, "grid_day_conclusions": true}
	edge := func(from, to gridLayer) bool {
		for _, c := range gridLayerConsumers[from] {
			if c == to {
				return true
			}
		}
		return false
	}
	for l := gridLayer(0); l < gridLayerCount; l++ {
		t.Run(l.String(), func(t *testing.T) {
			tx, err := db.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			scans := func() map[string]int64 {
				rows, err := tx.Query(ctx, `select relname, coalesce(seq_scan,0)+coalesce(idx_scan,0) from pg_stat_xact_user_tables
					where schemaname = current_schema()`)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				out := map[string]int64{}
				for rows.Next() {
					var name string
					var n int64
					if err := rows.Scan(&name, &n); err != nil {
						t.Fatal(err)
					}
					out[name] = n
				}
				return out
			}
			before := scans()
			unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}, profileGraphSchema: db.profileGraphSchema}
			if err := steps[l](unit); err != nil {
				t.Fatal(err)
			}
			read := 0
			for table, n := range scans() {
				if n == before[table] {
					continue
				}
				read++
				if table == "energy_snapshots" || table == "target_snapshots" || table == "feature_snapshots" {
					t.Errorf("reads %s: the phase that writes it does not select the grid layers", table)
				}
				owners := known[table]
				if strings.HasPrefix(table, "grid_") && owners == nil && !outside[table] {
					t.Errorf("reads %s, which no layer declares", table)
				}
				own := false
				for _, o := range owners {
					own = own || o == l
				}
				for _, o := range owners {
					if !own && !edge(o, l) && gridLayerReadExemptions[[2]gridLayer{o, l}] == "" {
						t.Errorf("reads %s of the %s layer without an edge", table, o)
					}
				}
			}
			if read == 0 {
				t.Error("no table scan recorded: the check is vacuous")
			}
		})
	}
}

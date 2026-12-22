package storage

import (
	"context"
	"fmt"
	"strings"
)

// Layers of the unified time grid, in the order a rebuild writes them.
//
// Each layer has its own rule (gridLayerRules) and its own list of consumers
// (gridLayerConsumers). A change of one rule rebuilds that layer and the
// layers that read its rows, over the whole history, and nothing else; a
// change of gridRuleVersion rebuilds every layer. Dirty-date repairs always run
// every layer.
type gridLayer int

const (
	gridLayerMeasured gridLayer = iota
	gridLayerLoads
	gridLayerEnergy
	gridLayerStress
	gridLayerSleep
	gridLayerReadiness
	gridLayerVerdict
	gridLayerConclusions
	gridLayerCount
)

var gridLayerNames = [gridLayerCount]string{"measured", "loads", "energy", "stress", "sleep", "readiness", "verdict", "conclusions"}

func (l gridLayer) String() string { return gridLayerNames[l] }

// Rule versions of the layers whose rows carry no version constant of their
// own. The other layers use the constants their rows are stamped with.
const (
	gridMeasuredRuleVersion = 1 // grid_hourly_measured, grid_daily_measured
	gridLoadsRuleVersion    = 1 // baselines, activity load, night values and z
	gridEnergyRuleVersion   = 1 // how the hourly bank is cut; its formula is in gridEnergyIdentityText
)

// gridLayerRuleSet is the rule text of every layer.
type gridLayerRuleSet [gridLayerCount]string

func currentGridLayerRules() gridLayerRuleSet {
	return gridLayerRuleSet{
		gridLayerMeasured:    fmt.Sprintf("measured=%d", gridMeasuredRuleVersion),
		gridLayerLoads:       fmt.Sprintf("loads=%d", gridLoadsRuleVersion),
		gridLayerEnergy:      fmt.Sprintf("energy=%d", gridEnergyRuleVersion),
		gridLayerStress:      fmt.Sprintf("stress=%d", gridStressVersion),
		gridLayerSleep:       fmt.Sprintf("sleep=%d sri=%s", gridSleepRuleVersion, sriFormulaVersion),
		gridLayerReadiness:   fmt.Sprintf("readiness=%d illness=%d guidance=%d inputs=%d nights=%d", gridReadinessRuleVersion, IllnessDailyRuleVersion, gridGuidanceRuleVersion, gridInputsRuleVersion, gridNightsRuleVersion),
		gridLayerVerdict:     fmt.Sprintf("verdict=%d", gridVerdictRuleVersion),
		gridLayerConclusions: fmt.Sprintf("conclusion=%d norm=%d", gridConclusionRuleVersion, gridNormRuleVersion),
	}
}

// frozenGridLayerRules are the layer rules at the introduction of the layer
// versions (grid rule 16), and frozenDeviceNightRules those of the device
// nights. NEVER edit them: a rule that equals its frozen text adds nothing to
// the calculation identity, which is what kept every journal valid when the
// layer versions appeared. A changed rule adds its own text.
var frozenGridLayerRules = gridLayerRuleSet{
	gridLayerMeasured:    "measured=1",
	gridLayerLoads:       "loads=1",
	gridLayerEnergy:      "energy=1",
	gridLayerStress:      "stress=1",
	gridLayerSleep:       "sleep=1 sri=3",
	gridLayerReadiness:   "readiness=1 illness=1 guidance=1 inputs=1 nights=3",
	gridLayerVerdict:     "verdict=1",
	gridLayerConclusions: "conclusion=1 norm=1",
}

const frozenDeviceNightRules = "device_nights=4 lead_device=1 night_pick=2"

func currentDeviceNightRules() string {
	return fmt.Sprintf("device_nights=%d lead_device=%d night_pick=%d sleep_days=%d", deviceNightsRuleVersion, leadDeviceRuleVersion, nightDevicePickRuleVersion, sleepDaysRuleVersion)
}

// gridLayersIdentityText is what the changed layer rules add to the calculation
// identity and to the grid component: nothing while they equal the frozen set.
func gridLayersIdentityText(v cacheMaintenanceVersions) string {
	var b strings.Builder
	for l, rule := range v.GridLayers {
		if rule != frozenGridLayerRules[l] {
			fmt.Fprintf(&b, "\ngrid_layer_%s: %s", gridLayer(l), rule)
		}
	}
	return b.String()
}

// deviceNightsChangeText is the same for the device nights, which the baseline
// phase writes: a change runs that phase and everything after it.
func deviceNightsChangeText(v cacheMaintenanceVersions) string {
	if v.DeviceNights == frozenDeviceNightRules {
		return ""
	}
	return "\ndevice_nights: " + v.DeviceNights
}

// gridLayerConsumers is the producer -> direct consumer graph of the layers,
// derived from the tables each step reads. TestGridLayerReadsMatchTheGraph
// records the SQL of every layer and fails on a read without an edge.
//
//	measured -> loads         baselines and hourly load read both measured tables
//	                          (rebuildGridLoads).
//	measured -> energy        the hourly bank reads grid_hourly_measured.active_kcal
//	                          (gridEnergyHoursSQL).
//	measured -> conclusions   the activity norm reads grid_daily_measured
//	                          (rebuildGridNorm).
//	loads -> verdict          the verdict has one row per grid_daily_composites row
//	                          (gridVerdictDatesSQL); the loads layer creates them.
//	loads -> conclusions      grid_hourly_composites.load_pct (gridConclusionSQL).
//	energy -> verdict         energy_bank, energy_drain and the hour flags
//	                          (gridVerdictWriteSQL).
//	energy -> conclusions     grid_hourly_composites.energy_bank (gridConclusionSQL).
//	stress -> verdict         only the existence of the daily row the stress layer
//	                          creates for a date without load (gridVerdictDatesSQL).
//	sleep -> readiness        the stored SRI feeds the briefing results
//	                          (storeGridGuidance).
//	readiness -> verdict      grid_daily_illness (gridVerdictDatesSQL).
//	readiness -> conclusions  readiness, nights and illness rows (gridConclusionSQL,
//	                          rebuildGridNorm).
//
// Nothing in the grid reads a day-stress value, the verdict or the conclusions.
var gridLayerConsumers = map[gridLayer][]gridLayer{
	gridLayerMeasured:  {gridLayerLoads, gridLayerEnergy, gridLayerConclusions},
	gridLayerLoads:     {gridLayerVerdict, gridLayerConclusions},
	gridLayerEnergy:    {gridLayerVerdict, gridLayerConclusions},
	gridLayerStress:    {gridLayerVerdict},
	gridLayerSleep:     {gridLayerReadiness},
	gridLayerReadiness: {gridLayerVerdict, gridLayerConclusions},
}

// gridLayerSet is a set of layers.
type gridLayerSet uint16

const allGridLayers = gridLayerSet(1<<gridLayerCount - 1)

func (s gridLayerSet) has(l gridLayer) bool           { return s&(1<<l) != 0 }
func (s gridLayerSet) with(l gridLayer) gridLayerSet  { return s | 1<<l }
func (s gridLayerSet) covers(other gridLayerSet) bool { return other&^s == 0 }

func (s gridLayerSet) String() string {
	if s == allGridLayers {
		return "all"
	}
	var names []string
	for l := gridLayer(0); l < gridLayerCount; l++ {
		if s.has(l) {
			names = append(names, l.String())
		}
	}
	return strings.Join(names, ",")
}

// gridLayerClosure is the changed layers with everything that reads them,
// directly or through another layer.
func gridLayerClosure(changed gridLayerSet) gridLayerSet {
	out := changed
	// Consumers always come later in the order, so one pass is enough.
	for l := gridLayer(0); l < gridLayerCount; l++ {
		if out.has(l) {
			for _, c := range gridLayerConsumers[l] {
				out = out.with(c)
			}
		}
	}
	return out
}

// gridLayersObserver, when set by a test, sees the layers of every grid rebuild.
var gridLayersObserver func(layers gridLayerSet, from, to string)

type gridLayersKey struct{}

// withGridLayers limits the grid rebuilds under ctx to layers.
func withGridLayers(ctx context.Context, layers gridLayerSet) context.Context {
	return context.WithValue(ctx, gridLayersKey{}, layers)
}

// gridLayersFrom is the layer selection of ctx: every layer unless a
// maintenance run set a smaller one.
func gridLayersFrom(ctx context.Context) gridLayerSet {
	if layers, ok := ctx.Value(gridLayersKey{}).(gridLayerSet); ok {
		return layers
	}
	return allGridLayers
}

// The composite tables hold the columns of three layers in one row, and every
// layer appends its own flags. A partial rebuild therefore takes the rows
// apart: it keeps the columns and flags of the layers it does not rebuild
// aside, clears the rows, and writes the layers back in the order of a full
// rebuild, each either computed or from the kept copy, through the same upsert.
// The result is the row a full rebuild writes.

const (
	gridKeptHourly    = "grid_kept_hourly_tmp"
	gridKeptDaily     = "grid_kept_daily_tmp"
	gridKeptBaselines = "grid_kept_baselines_tmp"
)

// Flags name their layer: the load and night flags are these, the stress flags
// start with "stress_", every other flag is the energy layer's.
const (
	gridLoadFlagSQL   = `(f in ('thin_baseline','missing_channel') or f like 'hrv\_%' or f like 'rhr\_%')`
	gridStressFlagSQL = `f like 'stress\_%'`
)

func gridFlagsWhere(cond string) string {
	return `array(select f from unnest(flags) with ordinality u(f, o) where ` + cond + ` order by o)`
}

// gridSharedLayers are the layers that write the composite tables.
const gridSharedLayers = gridLayerSet(1<<gridLayerLoads | 1<<gridLayerEnergy | 1<<gridLayerStress)

// keepGridShared copies the composite rows and the baseline receipts of
// from..to and clears them.
func (s *DB) keepGridShared(ctx context.Context, between string) error {
	for _, t := range [][2]string{{gridKeptHourly, "grid_hourly_composites"}, {gridKeptDaily, "grid_daily_composites"}, {gridKeptBaselines, "grid_daily_baselines"}} {
		for _, stmt := range []string{
			"drop table if exists " + t[0],
			"create temp table " + t[0] + " on commit drop as select * from " + t[1] + " where " + between,
			"delete from " + t[1] + " where " + between,
		} {
			if _, err := s.pool.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("grid keep %s: %w", t[1], err)
			}
		}
	}
	return nil
}

func (s *DB) restoreGridLayer(ctx context.Context, layer gridLayer, stmts ...string) error {
	for _, stmt := range stmts {
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("grid restore %s: %w", layer, err)
		}
	}
	return nil
}

// restoreGridLoads writes the kept loads layer back: the rows it created and
// its own columns. The first layer of the row, so a plain insert.
func (s *DB) restoreGridLoads(ctx context.Context) error {
	return s.restoreGridLayer(ctx, gridLayerLoads,
		`insert into grid_daily_baselines (date, usual_steps_mean, usual_steps_median, steps_days,
			usual_kcal_mean, usual_kcal_median, kcal_days, usual_pace,
			hrv_mean_ln, hrv_sd_ln, hrv_base_nights, hrv_base_fresh, hrv_cohort,
			rhr_mean, rhr_sd, rhr_base_nights, rhr_base_fresh, rhr_cohort, rule_version, computed_at)
		select date, usual_steps_mean, usual_steps_median, steps_days,
			usual_kcal_mean, usual_kcal_median, kcal_days, usual_pace,
			hrv_mean_ln, hrv_sd_ln, hrv_base_nights, hrv_base_fresh, hrv_cohort,
			rhr_mean, rhr_sd, rhr_base_nights, rhr_base_fresh, rhr_cohort, rule_version, computed_at from `+gridKeptBaselines,
		`insert into grid_hourly_composites (date, local_hour, hour_utc, steps_so_far, kcal_so_far, load_pct,
			load_f4, usual_pace_pct, load_version, flags, computed_at)
		select date, local_hour, hour_utc, steps_so_far, kcal_so_far, load_pct,
			load_f4, usual_pace_pct, load_version, `+gridFlagsWhere(gridLoadFlagSQL)+`, computed_at
		  from `+gridKeptHourly+` where load_version is not null`,
		`insert into grid_daily_composites (date, load_pct, load_f4, load_version, night_hrv, night_rhr,
			night_hrv_z, night_rhr_z, night_hrv_quality, night_hrv_capped, night_version, flags, computed_at)
		select date, load_pct, load_f4, load_version, night_hrv, night_rhr,
			night_hrv_z, night_rhr_z, night_hrv_quality, night_hrv_capped, night_version, `+gridFlagsWhere(gridLoadFlagSQL)+`, computed_at
		  from `+gridKeptDaily+` where load_version is not null or night_version is not null`)
}

// restoreGridEnergy writes the kept energy layer back through the energy upserts.
func (s *DB) restoreGridEnergy(ctx context.Context) error {
	flags := gridFlagsWhere("not (" + gridLoadFlagSQL + " or " + gridStressFlagSQL + ")")
	return s.restoreGridLayer(ctx, gridLayerEnergy,
		gridHourlyEnergyInsertSQL+` select date, local_hour, hour_utc, energy_bank, energy_drain, energy_restore,
			energy_version, hr_load_z, `+flags+`, computed_at from `+gridKeptHourly+` where energy_version is not null`+gridHourlyEnergyConflictSQL,
		gridDailyEnergyInsertSQL+` select date, energy_eod, energy_version, `+flags+`, computed_at
			from `+gridKeptDaily+` where energy_version is not null`+gridDailyEnergyConflictSQL,
		// An unsupported formula leaves only its flag on the day.
		`update grid_daily_composites g set flags = array_append(coalesce(g.flags,'{}'), '`+gridEnergyUnsupported+`')
			from `+gridKeptDaily+` k where k.date = g.date and k.energy_version is null and '`+gridEnergyUnsupported+`' = any(k.flags)`)
}

// restoreGridStress writes the kept day-stress layer back through its upserts.
func (s *DB) restoreGridStress(ctx context.Context) error {
	flags := gridFlagsWhere(gridStressFlagSQL)
	return s.restoreGridLayer(ctx, gridLayerStress,
		gridHourlyStressInsertSQL+` select date, local_hour, hour_utc, rest_hour, stress_z, day_stress_so_far,
			stress_version, `+flags+`, computed_at from `+gridKeptHourly+` where stress_version is not null`+gridHourlyStressConflictSQL,
		gridDailyStressInsertSQL+` select date, day_stress, stress_version, rest_hours, `+flags+`, computed_at
			from `+gridKeptDaily+` where stress_version is not null`+gridDailyStressConflictSQL,
		`update grid_daily_baselines g set rest_hr_center = k.rest_hr_center, rest_hr_spread = k.rest_hr_spread,
			rest_base_days = k.rest_base_days, rest_base_hours = k.rest_base_hours, rest_base_kind = k.rest_base_kind,
			stress_p90 = k.stress_p90, stress_p90_days = k.stress_p90_days
			from `+gridKeptBaselines+` k where k.date = g.date`)
}

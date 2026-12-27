package storage

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// gridNightLookbackDays is how far before the first rebuilt date the night
// series is read: the night baseline of date D reads D-29..D-7 and the
// observation macro looks three days further back (NightSeriesContext).
const gridNightLookbackDays = 32

// gridSettledDays is the age after which a date no longer rewrites itself when
// late data arrives: the owner's settlement rule (see gridDirtyWindow).
const gridSettledDays = 7

// gridNightSpilloverDays is how many days before a wake date its night
// observation may read samples from (NightSeriesContext looks 3 days back).
const gridNightSpilloverDays = 3

// gridEnergySpilloverDays is how many days after a date its inputs still
// reach the hourly energy: the day run reads daily_scores D-20..D and the alpha
// factor reads kcal D-56..D-1 (EnergyAlphaFactorSQL).
const gridEnergySpilloverDays = 56

const gridNightTempTable = "grid_night_obs_tmp"
const gridNightZTempTable = "grid_night_z_tmp"

// rebuildGridRange rebuilds every layer of the unified time grid for the
// wake/label dates from..to (inclusive, 'YYYY-MM-DD') in one transaction: the
// measured hours and days, the activity and night baselines, the hourly and
// daily composites. Inside a maintenance unit it runs in the unit's
// transaction; elsewhere it opens and commits its own.
//
// Baselines read the STORED measured tables, which cover the 28 days before
// from as long as history was built in date order; the night z is computed
// from NightSeriesContext(from-32 .. to).
func (s *DB) rebuildGridRange(ctx context.Context, from, to string) error {
	if err := validateGridDate(from); err != nil {
		return err
	}
	if err := validateGridDate(to); err != nil {
		return err
	}
	if to < from {
		return fmt.Errorf("grid span %s..%s is reversed", from, to)
	}
	if _, nested := s.pool.(*cacheTransaction); nested {
		return s.rebuildGridRangeInTx(ctx, from, to)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	db := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}, profileGraphSchema: s.profileGraphSchema}
	if err := db.rebuildGridRangeInTx(ctx, from, to); err != nil {
		_ = rollbackWithCleanupTimeout(ctx, tx)
		return err
	}
	return tx.Commit(ctx)
}

func validateGridDate(d string) error {
	if _, err := time.Parse(isoDate, d); err != nil || len(d) != len(isoDate) {
		return fmt.Errorf("invalid grid date %q", d)
	}
	return nil
}

func sqlTextLiteral(v string) string { return "'" + strings.ReplaceAll(v, "'", "''") + "'" }

func (s *DB) rebuildGridRangeInTx(ctx context.Context, from, to string) error {
	layers := gridLayersFrom(ctx)
	if gridLayersObserver != nil {
		gridLayersObserver(layers, from, to)
	}
	between := "date between " + sqlTextLiteral(from) + " and " + sqlTextLiteral(to)

	// 1. Measured layer.
	if layers.has(gridLayerMeasured) {
		if err := s.rebuildGridMeasured(ctx, from, to); err != nil {
			return err
		}
	}

	// 2-5. Baselines, hourly and daily composites, then energy and day stress on
	// the same rows. A partial rebuild restores the layers it does not compute
	// (grid_layers.go), in the same order.
	partial := layers&gridSharedLayers != gridSharedLayers
	if layers&gridSharedLayers != 0 {
		if partial {
			if err := s.keepGridShared(ctx, between); err != nil {
				return err
			}
		}
		if layers.has(gridLayerLoads) {
			if err := s.rebuildGridLoads(ctx, from, to); err != nil {
				return err
			}
		} else if err := s.restoreGridLoads(ctx); err != nil {
			return err
		}
		// 6. Energy per wall hour (phase 2), after the composites it fills.
		if layers.has(gridLayerEnergy) {
			if err := s.rebuildGridEnergy(ctx, from, to); err != nil {
				return err
			}
		} else if err := s.restoreGridEnergy(ctx); err != nil {
			return err
		}
		// 6b. Day stress per wall hour and per day (phase 3). It reads no
		// composite table and upserts only its own columns.
		if layers.has(gridLayerStress) {
			if err := s.rebuildGridStress(ctx, from, to); err != nil {
				return err
			}
		} else if err := s.restoreGridStress(ctx); err != nil {
			return err
		}
	}

	// 6e. Sleep of each date (rule 6): regularity anchored at the date and the
	// balance snapshots of the unsettled dates. It reads no other grid layer and
	// runs before 6c, whose briefing results (rule 7) show the stored SRI.
	if layers.has(gridLayerSleep) {
		if err := s.rebuildGridSleep(ctx, from, to); err != nil {
			return err
		}
	}

	// 6c. Morning readiness and the illness signal of each date (rule 4), with
	// the briefing's own reader and macros. It replaces the rows of from..to.
	if layers.has(gridLayerReadiness) {
		if err := s.rebuildGridReadiness(ctx, from, to); err != nil {
			return err
		}
	}

	// 6d. The energy verdict of each date (rule 5): it reads the hours of
	// step 6, the stress flags of the sustained phase and the illness of 6c.
	if layers.has(gridLayerVerdict) {
		if err := s.rebuildGridVerdict(ctx, from, to); err != nil {
			return err
		}
	}

	// 6k. The conclusion of each hour, today's published one and the activity
	// norm (rule 11). They read only the rows written above.
	if layers.has(gridLayerConclusions) {
		if err := s.rebuildGridConclusions(ctx, from, to); err != nil {
			return err
		}
	}

	// 7. A settled date that is rebuilt (a version change, a full rebuild) has
	// had its correction applied: drop its obligation in the same transaction,
	// so a rollback keeps it. A partial rebuild applied it to some layers only:
	// the obligation stays, and readers keep computing that date live.
	if layers != allGridLayers {
		return nil
	}
	if _, err := s.pool.Exec(ctx, "delete from grid_pending_settled where layer = 'grid' and "+between); err != nil {
		return fmt.Errorf("grid clear settled obligations: %w", err)
	}
	return nil
}

// rebuildGridMeasured writes the measured hours and days of from..to.
func (s *DB) rebuildGridMeasured(ctx context.Context, from, to string) error {
	tz := sqlTextLiteral(s.reportTZLocation().String())
	rng := func(col string) string {
		return "substring(" + col + ",1,10) between " + sqlTextLiteral(from) + " and " + sqlTextLiteral(to)
	}
	between := "date between " + sqlTextLiteral(from) + " and " + sqlTextLiteral(to)
	exec := func(sql string) error {
		_, err := s.pool.Exec(ctx, sql)
		return err
	}

	steps := "(" + physicalStepHoursSQL(rng("p.date"), "hourly_metrics", rng("hour")) + ") sh"
	hours := "(select metric_name,hour,source,avg_val,sample_count from hourly_metrics where " + rng("hour") + ") hm"
	hr := "(select date,qty,quality from metric_points where metric_name='heart_rate' and " + rng("date") + ") hp"
	ingest := "(select distinct substring(date,1,10) as date, origin from metric_points where metric_name in ('step_count','active_energy') and " + rng("date") + ") ig"
	hourly := dbtmetrics.GridHourlyMeasuredSQL(steps, hours, hr, ingest, tz)
	for _, table := range []string{"grid_hourly_measured", "grid_daily_measured"} {
		if err := exec("delete from " + table + " where " + between); err != nil {
			return fmt.Errorf("grid clear %s: %w", table, err)
		}
	}
	if err := exec(`insert into grid_hourly_measured (date, local_hour, hour_utc, steps, steps_source, active_kcal, kcal_source,
		exercise_min, hr_sum, hr_n, hr_slots, source_mode, ingestion, rule_version, computed_at)
		select date, local_hour, hour_utc, steps, steps_source, active_kcal, kcal_source,
		exercise_min, hr_sum, hr_n, hr_slots, source_mode, ingestion, rule_version, now() from (` + hourly + `) gm`); err != nil {
		return fmt.Errorf("grid hourly measured: %w", err)
	}
	daily := dbtmetrics.GridDailyMeasuredSQL("(select * from grid_hourly_measured where " + between + ") gh")
	if err := exec(`insert into grid_daily_measured (date, steps, active_kcal, exercise_min, hours_with_data, worn_hours,
		wear_minutes, low_wear, source_mode, ingestion, rule_version, computed_at)
		select date, steps, active_kcal, exercise_min, hours_with_data, worn_hours,
		wear_minutes, low_wear, source_mode, ingestion, rule_version, now() from (` + daily + `) gd`); err != nil {
		return fmt.Errorf("grid daily measured: %w", err)
	}
	return nil
}

// rebuildGridLoads writes the loads layer of from..to: the activity and night
// baselines, the hourly load and the daily load with the night values. It
// creates the composite rows the energy and stress layers fill.
func (s *DB) rebuildGridLoads(ctx context.Context, from, to string) error {
	between := "date between " + sqlTextLiteral(from) + " and " + sqlTextLiteral(to)
	dates := "(select to_char(g::date,'YYYY-MM-DD') as date from generate_series(" + sqlTextLiteral(from) +
		"::date," + sqlTextLiteral(to) + "::date,'1 day') g)"
	exec := func(sql string) error {
		_, err := s.pool.Exec(ctx, sql)
		return err
	}

	// 4 (first: baselines and composites read it). Night z.
	if err := s.gridNightZ(ctx, from, to); err != nil {
		return err
	}

	// 2. Baselines from the stored measured layer.
	if err := exec("delete from grid_daily_baselines where " + between); err != nil {
		return fmt.Errorf("grid clear baselines: %w", err)
	}
	baselines := dbtmetrics.GridDailyBaselinesSQL("grid_daily_measured", "grid_hourly_measured", dates)
	if err := exec(`insert into grid_daily_baselines (date, usual_steps_mean, usual_steps_median, steps_days,
		usual_kcal_mean, usual_kcal_median, kcal_days, usual_pace,
		hrv_mean_ln, hrv_sd_ln, hrv_base_nights, hrv_base_fresh, hrv_cohort,
		rhr_mean, rhr_sd, rhr_base_nights, rhr_base_fresh, rhr_cohort, rule_version, computed_at)
		select b.date, b.usual_steps_mean, b.usual_steps_median, b.steps_days,
		b.usual_kcal_mean, b.usual_kcal_median, b.kcal_days, b.usual_pace,
		n.hrv_mean_ln, n.hrv_sd_ln, coalesce(n.hrv_n,0)::smallint, coalesce(n.hrv_fresh,0)::smallint, n.hrv_cohort,
		n.rhr_mean, n.rhr_sd, coalesce(n.rhr_n,0)::smallint, coalesce(n.rhr_fresh,0)::smallint, n.rhr_cohort, 1, now()
		from (` + baselines + `) b left join ` + gridNightZTempTable + ` n using (date)`); err != nil {
		return fmt.Errorf("grid baselines: %w", err)
	}

	// 3. Hourly composites.
	if err := exec("delete from grid_hourly_composites where " + between); err != nil {
		return fmt.Errorf("grid clear hourly composites: %w", err)
	}
	load := dbtmetrics.GridHourlyLoadSQL(
		"(select * from grid_hourly_measured where "+between+")",
		"(select * from grid_daily_baselines where "+between+")")
	if err := exec(`insert into grid_hourly_composites (date, local_hour, hour_utc, steps_so_far, kcal_so_far, load_pct,
		load_f4, usual_pace_pct, load_version, flags, computed_at)
		select date, local_hour, hour_utc, steps_so_far, kcal_so_far, load_pct,
		load_f4, usual_pace_pct, load_version, flags, now() from (` + load + `) gl`); err != nil {
		return fmt.Errorf("grid hourly composites: %w", err)
	}

	// 5. Daily composites.
	if err := exec("delete from grid_daily_composites where " + between); err != nil {
		return fmt.Errorf("grid clear daily composites: %w", err)
	}
	composites := dbtmetrics.GridDailyCompositesSQL(dates,
		"(select * from grid_hourly_composites where "+between+") gc", gridNightZTempTable)
	if err := exec(`insert into grid_daily_composites (date, load_pct, load_f4, load_version, night_hrv, night_rhr,
		night_hrv_z, night_rhr_z, night_hrv_quality, night_hrv_capped, night_version, flags, computed_at)
		select date, load_pct, load_f4, load_version, night_hrv, night_rhr,
		night_hrv_z, night_rhr_z, night_hrv_quality, night_hrv_capped, night_version, flags, now() from (` + composites + `) gk`); err != nil {
		return fmt.Errorf("grid daily composites: %w", err)
	}
	return nil
}

// gridNightZ loads the night observations of from-32..to, runs the night z macro
// over them and keeps the result of from..to in a temp table that lives to the
// end of the transaction.
func (s *DB) gridNightZ(ctx context.Context, from, to string) error {
	series, err := s.NightSeriesContext(ctx, subtractDays(from, gridNightLookbackDays), to)
	if err != nil {
		return fmt.Errorf("grid night series: %w", err)
	}
	for _, stmt := range []string{
		"drop table if exists " + gridNightTempTable,
		"drop table if exists " + gridNightZTempTable,
		"create temp table " + gridNightTempTable + " (date text, channel text, value double precision, cohort text, quality text, picked boolean) on commit drop",
	} {
		if _, err := s.pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("grid night temp table: %w", err)
		}
	}
	// Settlement and receipts: a baseline night before from that the grid already
	// holds is read from the stored grid (grid_daily_composites value, cohort from
	// grid_daily_baselines), never from the live series. Late data for a settled
	// night therefore cannot leak into later baselines, and every stored z can be
	// re-derived from stored rows. Dates the grid has never built (the first
	// chunk of a full build) fall back to the live series.
	// The nights of the devices that were not picked feed the baselines of their own cohorts.
	stored := map[string]bool{}
	storedCohort := map[[2]string]string{}
	storedRows, err := s.pool.Query(ctx, `select b.date, c.night_hrv, b.hrv_cohort, c.night_rhr, b.rhr_cohort
		from grid_daily_baselines b left join grid_daily_composites c using (date)
		where b.date >= $1 and b.date < $2`, series.From, from)
	if err != nil {
		return fmt.Errorf("grid stored nights: %w", err)
	}
	var rows [][]any
	for storedRows.Next() {
		var d string
		var hrv, rhr *float64
		var hrvCohort, rhrCohort *string
		if err := storedRows.Scan(&d, &hrv, &hrvCohort, &rhr, &rhrCohort); err != nil {
			storedRows.Close()
			return fmt.Errorf("grid stored nights: %w", err)
		}
		stored[d] = true
		if hrv != nil && hrvCohort != nil {
			rows = append(rows, []any{d, health.NightChannelHRV, *hrv, *hrvCohort, nil, true})
			storedCohort[[2]string{d, health.NightChannelHRV}] = *hrvCohort
		}
		if rhr != nil && rhrCohort != nil {
			rows = append(rows, []any{d, health.NightChannelHR, *rhr, *rhrCohort, nil, true})
			storedCohort[[2]string{d, health.NightChannelHR}] = *rhrCohort
		}
	}
	storedRows.Close()
	if err := storedRows.Err(); err != nil {
		return fmt.Errorf("grid stored nights: %w", err)
	}
	for d := series.From; d <= to; {
		for _, channel := range []string{health.NightChannelHR, health.NightChannelHRV} {
			picked := series.Observation(d, channel)
			for _, o := range series.nights[d].observations(d, channel) {
				isPicked := picked != nil && o.Cohort() == picked.Cohort()
				if d < from && stored[d] {
					// The stored value stands for its cohort; the night of a device picked since then still counts for that device.
					before, had := storedCohort[[2]string{d, channel}]
					if isPicked && !had || had && o.Cohort() == before {
						continue
					}
					isPicked = false
				}
				var quality *string
				if isPicked && o.Quality != "" {
					q := o.Quality
					quality = &q
				}
				rows = append(rows, []any{d, channel, o.Value, o.Cohort(), quality, isPicked})
			}
		}
		next, err := addDay(d)
		if err != nil {
			return err
		}
		d = next
	}
	if len(rows) > 0 {
		if _, err := s.pool.CopyFrom(ctx, pgx.Identifier{gridNightTempTable},
			[]string{"date", "channel", "value", "cohort", "quality", "picked"}, pgx.CopyFromRows(rows)); err != nil {
			return fmt.Errorf("grid night observations: %w", err)
		}
	}
	night := dbtmetrics.GridNightZSQL(gridNightTempTable)
	if _, err := s.pool.Exec(ctx, "create temp table "+gridNightZTempTable+" on commit drop as select * from ("+night+") nz where date between "+
		sqlTextLiteral(from)+" and "+sqlTextLiteral(to)); err != nil {
		return fmt.Errorf("grid night z: %w", err)
	}
	return nil
}

// gridRuleVersion is the grid version in the maintenance identity: bumping it
// rebuilds every layer of the whole grid history once. A change of one layer
// bumps that layer's own rule instead (grid_layers.go).
const gridRuleVersion = 16

// settleGridDirty applies the settlement rule to the corrected dates of a
// dirty-date repair. today is the tenant-local date the repair runs to. A date
// older than today-7 is not rebuilt: it is upserted into grid_pending_settled
// (layer 'grid') and skipped, so late data never rewrites an old day silently.
// It returns the oldest date within the last 7 days (the repair rebuilds from
// there through today, because later baselines and loads depend on it), or ""
// when no corrected date is that recent.
func (s *DB) settleGridDirty(ctx context.Context, dates []string, today string) (string, error) {
	if err := validateGridDate(today); err != nil {
		return "", err
	}
	cutoff := subtractDays(today, gridSettledDays)
	start := ""
	for _, raw := range dates {
		if len(raw) < len(isoDate) {
			continue
		}
		d := raw[:len(isoDate)]
		if validateGridDate(d) != nil || IsBeforeEarliestPlausibleHealthDate(d) || d > today {
			continue
		}
		if err := s.markOwnNightBalanceDirty(ctx, d); err != nil {
			return "", err
		}
		// A dirty today also rebuilds yesterday: yesterday's awake window can
		// run past midnight (its day stress takes those hours) and its day
		// value is final only once that window has ended, which happens today.
		if d == today {
			d = subtractDays(today, 1)
		}
		if d < cutoff {
			if _, err := s.pool.Exec(ctx, `INSERT INTO grid_pending_settled (date, layer, noted_at) VALUES ($1, 'grid', now())
				ON CONFLICT (date, layer) DO UPDATE SET noted_at = EXCLUDED.noted_at`, d); err != nil {
				return "", fmt.Errorf("note settled grid date %s: %w", d, err)
			}
			// A settled date still feeds unsettled ones: a night reads samples
			// up to three days earlier, the hourly energy reads daily values
			// up to 56 days earlier (gridEnergySpilloverDays) and the day stress
			// reads rest hours up to 90 days earlier (gridStressSpilloverDays:
			// baseline and 60-day percentile) and the verdict bands read the
			// mornings of the 180 days before (gridVerdictSpilloverDays). Rebuild
			// from the cutoff; the settled date stays.
			if d >= subtractDays(cutoff, max(gridNightSpilloverDays, gridEnergySpilloverDays, gridStressSpilloverDays, gridVerdictSpilloverDays, gridSleepSpilloverDays)) && (start == "" || cutoff < start) {
				start = cutoff
			}
			continue
		}
		if start == "" || d < start {
			start = d
		}
	}
	return start, nil
}

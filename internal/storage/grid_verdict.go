package storage

import (
	"context"
	"fmt"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// gridVerdictRuleVersion identifies how grid_daily_verdict rows are built:
// grid_energy_verdict_v1 over the grid hours, with the day's stress flags
// (daily_scores.stress_flags without the retired parasympathetic_rebound) and
// the stored illness of the day (grid_daily_illness) as safety inputs.
const gridVerdictRuleVersion = 1

// gridVerdictSpilloverDays is how far back the verdict of a date reads: its
// bands take the morning capacities of the 180 days before it.
const gridVerdictSpilloverDays = 181

// gridVerdictIdentityText is the verdict part of the grid phase identity.
// Rules 1 to 4 had none and keep their exact text.
func gridVerdictIdentityText(v cacheMaintenanceVersions) string {
	if v.Grid < 5 {
		return ""
	}
	return fmt.Sprintf("\nverdict=%d", gridVerdictRuleVersion)
}

// gridVerdictWriteSQL replaces nothing itself: it inserts the verdict of every
// grid date of $1..$2 that has a usable morning. $3 is today (provisional).
var gridVerdictWriteSQL = `insert into grid_daily_verdict (date, verdict, reason, morning_capacity,
	band_mode, band_rest, band_recovery, band_push, band_used_days, stress_flags,
	illness_confidence, illness_pattern, rule_version, provisional, computed_at)
select v.date, v.verdict, v.reason, v.morning_capacity, v.mode, v.rest, v.recovery, v.push, v.used_days,
	d.flags, d.confidence, d.pattern, ` + fmt.Sprint(gridVerdictRuleVersion) + `, v.date >= $3, now()
from (` + dbtmetrics.GridEnergyVerdictSQL(
	`(select date, local_hour, energy_bank, energy_drain, flags from grid_hourly_composites
	   where date between (($1::date) - `+fmt.Sprint(gridVerdictSpilloverDays)+`)::text and $2::text)`,
	gridVerdictDatesSQL) + `) v
join ` + gridVerdictDatesSQL + ` d on d.date = v.date`

// gridVerdictDatesSQL is one row per grid date of $1..$2 with the inputs of its
// safety caps.
const gridVerdictDatesSQL = `(select g.date,
	array_remove(coalesce(ds.stress_flags, '{}'::text[]), 'parasympathetic_rebound') as flags,
	i.confidence, i.pattern
	from grid_daily_composites g
	left join daily_scores ds on ds.date = g.date
	left join grid_daily_illness i on i.date = g.date
	where g.date between $1 and $2)`

// rebuildGridVerdict replaces the verdict rows of from..to (up to today) inside
// the grid transaction. It runs after the hours (step 6) and the illness of the
// same dates (step 6c) are written.
func (s *DB) rebuildGridVerdict(ctx context.Context, from, to string) error {
	if _, err := s.pool.Exec(ctx, `delete from grid_daily_verdict where date between $1 and $2`, from, to); err != nil {
		return fmt.Errorf("grid clear verdict: %w", err)
	}
	today := s.TodayContext(ctx)
	last := min(to, today)
	if from > last {
		return nil
	}
	if _, err := s.pool.Exec(ctx, gridVerdictWriteSQL, from, last, today); err != nil {
		return fmt.Errorf("grid verdict %s..%s: %w", from, last, err)
	}
	return nil
}

package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// gridSleepRuleVersion identifies how grid_daily_sleep rows are built: sleep
// regularity (sleep_regularity_result, formula 3) anchored at the row's date.
const gridSleepRuleVersion = 1

// gridSRIWindowDays is the SRI window: the completed local days before the
// anchor date. gridSleepSpilloverDays is how far back a row reads (the window
// and the day before it, whose masks pair with the first day).
const (
	gridSRIWindowDays      = 14
	gridSleepSpilloverDays = gridSRIWindowDays + 1
)

// gridSleepIdentityText is the sleep part of the grid phase identity. Rules 1
// to 5 had none and keep their exact text.
func gridSleepIdentityText(v cacheMaintenanceVersions) string {
	if v.Grid < 6 {
		return ""
	}
	return fmt.Sprintf("\nsleep=%d sri=%s", gridSleepRuleVersion, sriFormulaVersion)
}

// gridSleepWriteSQL inserts one row per date of $1..$2 ($3 today, provisional;
// $4 the preferred sleep source). The SRI of date D reads the sleep points of
// the local days D-15..D-1 exactly as ComputeSRI does for its anchor: the
// recorded wall-clock minute of each non-midnight sleep point. Like Go's
// time.Parse, the form accepts fractional seconds and only clock values Go
// accepts (no hour 24, no leap second 60); a date that does not parse
// is skipped, never cast (the points are materialized before the cast and
// pg_input_is_valid guards the clock values). qty is REAL:
// its text form is what the Go reader parses, so the minutes round alike.
// These are raw intervals on purpose, for the regularity mask only: no sleep
// duration is taken from them (that is grid_sleep_days).
var gridSleepWriteSQL = `with captures as (
	select ''::text as profile, d::date::text as capture, $4::text as preferred_source,
		` + sriFormulaVersion + ` as formula_version, ` + fmt.Sprint(gridSRIWindowDays) + `::int as days, d::date as anchor
	from generate_series($1::date, $2::date, interval '1 day') d
), points as materialized (
	select (substring(date, 1, 16) || ':00')::timestamp as observed_at, source, metric_name, (qty::text)::float8 as qty
	from metric_points
	where metric_name in ('sleep_total','sleep_deep','sleep_core','sleep_unspecified','sleep_rem')
	  and quality = 'ok' and qty > 0 and source is not null and substring(date, 12, 8) <> '00:00:00'
	  and date ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2} ([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]([.,][0-9]{1,9})? [+-][0-9]{4}$'
	  and pg_input_is_valid(substring(date, 1, 19), 'timestamp')
	  and substring(date, 1, 10) between (($1::date) - ` + fmt.Sprint(gridSleepSpilloverDays) + `)::text and (($2::date) - 1)::text
), segments as (
	select c.*, p.observed_at, p.source, p.metric_name, p.qty
	from captures c join points p
	  on p.observed_at::date between c.anchor - (c.days + 1) and c.anchor - 1
), computed as (` + dbtmetrics.SleepRegularitySQL + `)
insert into grid_daily_sleep (date, sri, sri_nights, sri_status, sri_preferred_source, rule_version, provisional, computed_at)
select c.capture, r.sri, r.nights, r.status, $4, ` + fmt.Sprint(gridSleepRuleVersion) + `, c.capture >= $3, now()
from captures c join computed r using (profile, capture)`

// rebuildGridSleep replaces the sleep rows of from..to (up to today) inside the
// grid transaction and refreshes the sleep balance snapshots of the unsettled
// dates, so that readers only select.
func (s *DB) rebuildGridSleep(ctx context.Context, from, to string) error {
	if _, err := s.pool.Exec(ctx, `delete from grid_daily_sleep where date between $1 and $2`, from, to); err != nil {
		return fmt.Errorf("grid clear sleep: %w", err)
	}
	today := s.TodayContext(ctx)
	last := min(to, today)
	if from > last {
		return nil
	}
	preferred, err := readPreferredSleepSource(ctx, s.pool)
	if err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, gridSleepWriteSQL, from, last, today, preferred); err != nil {
		return fmt.Errorf("grid sleep %s..%s: %w", from, last, err)
	}
	// Balance: a snapshot of date D reads the periods of D-13..D. The
	// unsettled dates are recomputed here. A settled date is recomputed only
	// where a snapshot is already saved inside the rebuilt range: readers
	// serve saved snapshots as they are, so a full rebuild (a grid rule
	// change) also repairs every snapshot saved under older inputs. The
	// balance journal drain repairs settled snapshots after a late period.
	first := max(from, subtractDays(today, gridSettledDays))
	var dates []string
	if from < first {
		rows, err := s.pool.Query(ctx, `select wake_date from sleep_duration_balance_snapshot where wake_date >= $1 and wake_date < $2 and wake_date <= $3 order by wake_date`, from, first, last)
		if err != nil {
			return fmt.Errorf("grid sleep saved balances: %w", err)
		}
		for rows.Next() {
			var date string
			if err := rows.Scan(&date); err != nil {
				rows.Close()
				return err
			}
			dates = append(dates, date)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	if first <= last {
		start, err := time.Parse(time.DateOnly, first)
		if err != nil {
			return err
		}
		for d := start; d.Format(time.DateOnly) <= last; d = d.AddDate(0, 0, 1) {
			dates = append(dates, d.Format(time.DateOnly))
		}
	}
	now := time.Now()
	// The grid writes no decision receipts; the snapshot keeps its input hash.
	ctx = withoutDecisionJournal(ctx)
	for _, date := range dates {
		if _, err := s.reconcileSleepDurationBalanceInUnit(ctx, date, now, true); err != nil {
			return fmt.Errorf("grid sleep balance %s: %w", date, err)
		}
	}
	return nil
}

// StoredSleepRegularity is the stored SRI of a wake date. ok=false when the
// date has no row or too few nights.
func (s *DB) StoredSleepRegularity(ctx context.Context, date string) (float64, int, bool, error) {
	var sri *float64
	var nights int
	err := s.pool.QueryRow(ctx, `select sri, sri_nights from grid_daily_sleep where date = $1`, date).Scan(&sri, &nights)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, 0, false, nil
		}
		return 0, 0, false, err
	}
	if sri == nil {
		return 0, nights, false, nil
	}
	return *sri, nights, true, nil
}

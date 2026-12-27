package storage

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// rebuildSleepDays replaces grid_sleep_days of from..last from
// the finished device nights and leads: the night, the naps and the stages of the one
// device each night is read from.
func (s *DB) rebuildSleepDays(ctx context.Context, from, last string) error {
	loc, err := s.reportTZLocationStrict(ctx)
	if err != nil {
		return fmt.Errorf("sleep days: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM grid_sleep_days WHERE date BETWEEN $1 AND $2`, from, last); err != nil {
		return fmt.Errorf("clear sleep days: %w", err)
	}
	for start := from; start <= last; start = addDaysText(start, deviceNightSpanDates) {
		end := min(addDaysText(start, deviceNightSpanDates-1), last)
		lit := sqlTextLiteral
		picks := "(select date, source, value from (" + dbtmetrics.NightDevicePickSQL(
			"(select * from grid_device_nights where channel = 'sleep' and date between "+lit(subtractDays(start, readinessNightWindowDays-1))+" and "+lit(end)+")",
			"(select date, source from grid_lead_device where role = 'night' and date between "+lit(start)+" and "+lit(end)+")", lit(start), lit(end)) +
			") k where picked)"
		nights := "(select * from grid_device_nights where channel = 'sleep' and date between " + lit(subtractDays(start, 3)) + " and " + lit(addDaysText(end, 2)) + ")"
		sent := sentSleepSQL(lit(start), lit(end))
		if _, err := s.pool.Exec(ctx, `INSERT INTO grid_sleep_days (date, source, method, sleep_at, wake_at, night_hours, nap_hours, total_hours, deep_hours, rem_hours, core_hours, unspecified_hours, awake_hours, provisional, rule_version, computed_at)
			SELECT date, source, method, sleep_at, wake_at, night_hours, nap_hours, total_hours, deep_hours, rem_hours, core_hours, unspecified_hours, awake_hours, provisional, `+fmt.Sprint(sleepDaysRuleVersion)+`, now()
			  FROM (`+dbtmetrics.SleepDaySQL(picks, nights, "metric_points", sent, lit(start), lit(end), lit(loc.String()))+`) d`); err != nil {
			return fmt.Errorf("sleep days %s..%s: %w", start, end, err)
		}
		if _, err := s.pool.Exec(ctx, `UPDATE grid_sleep_days g SET usual_hours = n.usual_hours, over_at = n.over_at, over_reason = n.over_reason
			FROM (`+dbtmetrics.NightStateSQL("grid_sleep_days", "grid_sleep_days", "metric_points", lit(start), lit(end), lit(loc.String()))+`) n
			WHERE g.date = n.date`); err != nil {
			return fmt.Errorf("night state %s..%s: %w", start, end, err)
		}
	}
	return nil
}

// sentSleepSQL is what each device sent for the dates first..last (SQL text): the main
// night (night_sleep_total), the day total with its naps, and the day totals of the stages.
func sentSleepSQL(first, last string) string {
	stage := func(name string) string {
		return "sum(qty) filter (where metric_name = 'sleep_" + name + "')::float8 as " + name
	}
	return `(select date, source, max(night) as hours, max(total) as total, max(deep) as deep, max(rem) as rem, max(core) as core, max(unspecified) as unspecified, max(awake) as awake from (
		select c.wake_date as date, c.source, m.qty::float8 as night, null::float8 as total, null::float8 as deep, null::float8 as rem, null::float8 as core, null::float8 as unspecified, null::float8 as awake
		  from night_sleep_coverage_commitments c
		  join metric_points m on m.metric_name = 'night_sleep_total' and m.date = c.metric_date and m.source = c.source and m.quality = 'ok' and m.qty > 0
		 where c.wake_date between ` + first + ` and ` + last + `
		union all
		select substring(date,1,10), source, null, ` + stage("total") + `, ` + stage("deep") + `, ` + stage("rem") + `, ` + stage("core") + `, ` + stage("unspecified") + `, ` + stage("awake") + `
		  from metric_points
		 where metric_name in ('sleep_total','sleep_deep','sleep_rem','sleep_core','sleep_unspecified','sleep_awake') and qty > 0 and quality = 'ok'
		   and substring(date,1,10) between ` + first + ` and ` + last + ` and ` + dbtmetrics.KeepSleepPointSQL() + `
		 group by 1, 2) q group by date, source)`
}

// dailySleepSQL is daily_scores with the sleep of each date taken from grid_sleep_days
// where it has a row: never one device's total beside another's stages. Readers of
// sleep hours use it in place of daily_scores; columns are the other ones they need.
// The baseline phase writes grid_sleep_days, so only a phase that runs after it may read
// this (cacheMaintenancePhaseConsumers).
func dailySleepSQL(columns string) string {
	pick := func(day, daily string) string {
		return "case when g.date is null then d." + daily + " else g." + day + "::real end as " + daily
	}
	out := "(select d.date"
	for _, c := range sleepDayColumns {
		if c.daily {
			out += ", " + pick(c.column, c.metric)
		}
	}
	if columns != "" {
		out += ", " + columns
	}
	return out + " from daily_scores d left join grid_sleep_days g on g.date = d.date)"
}

// sleepDayColumns maps the sleep metrics to the columns of grid_sleep_days.
var sleepDayColumns = []struct {
	metric, column string
	daily          bool // also a column of daily_scores
}{
	{"sleep_total", "total_hours", true}, {"sleep_deep", "deep_hours", true}, {"sleep_rem", "rem_hours", true},
	{"sleep_core", "core_hours", true}, {"sleep_unspecified", "unspecified_hours", true}, {"sleep_awake", "awake_hours", true},
	{"night_sleep_total", "night_hours", false}, {"nap_total", "nap_hours", false},
}

func sleepDayColumn(metric string) string {
	for _, c := range sleepDayColumns {
		if c.metric == metric {
			return c.column
		}
	}
	return ""
}

// sleepDay is one row of grid_sleep_days.
type sleepDay struct {
	Source                              string
	Method                              string  // stages or sent (sleep_day_v1)
	Night, Nap, Total                   float64 // Night is 0 when the device sent only a day total
	Deep, REM, Core, Unspecified, Awake *float64
	SleepAt, WakeAt                     *time.Time // unknown without stages
	Usual                               *float64
	OverAt                              time.Time // when the night is over (night_state_v1)
}

func (s *DB) sleepDays(ctx context.Context, from, to string) (map[string]sleepDay, error) {
	rows, err := s.pool.Query(ctx, `SELECT date, source, coalesce(method,'stages'), coalesce(night_hours,0), coalesce(nap_hours,0), total_hours, deep_hours, rem_hours, core_hours, unspecified_hours, awake_hours,
		sleep_at, wake_at, usual_hours,
		-- A row of the rule before has no time yet: maintenance is about to rebuild it.
		coalesce(over_at, (date::date + interval '12 hours') at time zone 'UTC')
		FROM grid_sleep_days WHERE date BETWEEN $1 AND $2`, from, to)
	if err != nil {
		return nil, fmt.Errorf("sleep days: %w", err)
	}
	defer rows.Close()
	out := map[string]sleepDay{}
	for rows.Next() {
		var date string
		var d sleepDay
		if err := rows.Scan(&date, &d.Source, &d.Method, &d.Night, &d.Nap, &d.Total, &d.Deep, &d.REM, &d.Core, &d.Unspecified, &d.Awake,
			&d.SleepAt, &d.WakeAt, &d.Usual, &d.OverAt); err != nil {
			return nil, fmt.Errorf("sleep days: %w", err)
		}
		out[date] = d
	}
	return out, rows.Err()
}

// usualOfSleepDays is the usual sleep of each date that has one.
func usualOfSleepDays(days map[string]sleepDay) map[string]float64 {
	out := map[string]float64{}
	for date, d := range days {
		if d.Usual != nil {
			out[date] = *d.Usual
		}
	}
	return out
}

// withSleepDays puts the sleep of the leading device over a day series of one sleep
// metric. A date whose night has no such stage leaves the series, so a stage of
// another device never stays beside the total. An empty from is the whole history.
func (s *DB) withSleepDays(ctx context.Context, metric, from, to string, points []DataPoint) ([]DataPoint, error) {
	column := sleepDayColumn(metric)
	if column == "" || len(to) < len(isoDate) {
		return points, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT date, `+column+` FROM grid_sleep_days WHERE date BETWEEN $1 AND $2`, from[:min(len(from), len(isoDate))], to[:len(isoDate)])
	if err != nil {
		return nil, fmt.Errorf("sleep days: %w", err)
	}
	defer rows.Close()
	days := map[string]*float64{}
	for rows.Next() {
		var date string
		var v *float64
		if err := rows.Scan(&date, &v); err != nil {
			return nil, fmt.Errorf("sleep days: %w", err)
		}
		days[date] = v
	}
	if err := rows.Err(); err != nil || len(days) == 0 {
		return points, err
	}
	out := make([]DataPoint, 0, len(points)+len(days))
	for _, p := range points {
		if len(p.Date) >= len(isoDate) {
			if _, ok := days[p.Date[:len(isoDate)]]; ok {
				continue
			}
		}
		out = append(out, p)
	}
	for date, v := range days {
		if v != nil && *v > 0 {
			out = append(out, DataPoint{Date: date, Qty: *v, Min: *v, Max: *v})
		}
	}
	slices.SortFunc(out, func(a, b DataPoint) int { return strings.Compare(a.Date, b.Date) })
	return out, nil
}

// nightsOfSleepDays is the newest-first night series: the night of every date with a
// sleep day, and the sent night total only where there is no row yet. A row that does
// not tell the night (a day total only) leaves the date out.
func nightsOfSleepDays(sent []health.DatedSample, days map[string]sleepDay) []health.DatedSample {
	if len(days) == 0 {
		return sent
	}
	out := make([]health.DatedSample, 0, len(sent)+len(days))
	for _, n := range sent {
		if _, ok := days[n.Date]; !ok {
			out = append(out, n)
		}
	}
	for date, d := range days {
		if d.Night > 0 {
			out = append(out, health.DatedSample{Date: date, Val: d.Night})
		}
	}
	slices.SortFunc(out, func(a, b health.DatedSample) int { return strings.Compare(b.Date, a.Date) })
	return out[:min(len(out), storedInputsWindowDays)]
}

// latestSleepDay replaces the latest value of a sleep metric by the one of
// grid_sleep_days, as the day series does (withSleepDays): a date with a row is that row
// and nothing else. date and value are what the caller found over the points up to
// through; a zero date is none.
func (s *DB) latestSleepDay(ctx context.Context, metric, through, date string, value float64) (string, float64, error) {
	column := sleepDayColumn(metric)
	if column == "" {
		return date, value, nil
	}
	var told bool
	var latest *string
	var stored *float64
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM grid_sleep_days WHERE date = $2), d.date, d.value
		FROM (SELECT 1) one LEFT JOIN LATERAL (SELECT date, `+column+` AS value FROM grid_sleep_days
			WHERE date <= $1 AND `+column+` > 0 ORDER BY date DESC LIMIT 1) d ON true`, through, date).Scan(&told, &latest, &stored)
	if err != nil {
		return "", 0, fmt.Errorf("latest sleep day: %w", err)
	}
	switch {
	case latest != nil && (told || *latest > date):
		return *latest, *stored, nil
	case told:
		return "", 0, nil
	}
	return date, value, nil
}

// applySleepDayCards gives the sleep cards the values of grid_sleep_days.
func (s *DB) applySleepDayCards(ctx context.Context, cards []dashboardCardInput) error {
	for i := range cards {
		c := &cards[i]
		if sleepDayColumn(c.Metric) == "" {
			continue
		}
		on := func(day string, value float64) (*float64, error) {
			date, v, err := s.latestSleepDay(ctx, c.Metric, day, day, value)
			if err != nil || date != day {
				return nil, err
			}
			return &v, nil
		}
		if c.Measured != nil {
			v, err := on(c.Today, *c.Measured)
			if err != nil {
				return err
			}
			c.Measured = v
		} else if date, v, err := s.latestSleepDay(ctx, c.Metric, c.Today, "", 0); err != nil {
			return err
		} else if date == c.Today {
			c.Measured = &v
		}
		if c.Previous != nil {
			v, err := on(*c.Previous, c.PreviousValue)
			if err != nil {
				return err
			}
			c.PreviousValue = 0
			if v != nil {
				c.PreviousValue = *v
			}
		}
		carried, value := "", 0.0
		if c.CarryDate != nil && c.CarryValue != nil {
			carried, value = *c.CarryDate, *c.CarryValue
		}
		carried, value, err := s.latestSleepDay(ctx, c.Metric, subtractDays(c.Today, 1), carried, value)
		if err != nil {
			return err
		}
		c.CarryDate, c.CarryValue = nil, nil
		if carried != "" {
			c.CarryDate, c.CarryValue = &carried, &value
		}
	}
	return nil
}

// setLatestNight puts the night of date into the sleep section. It is the night itself
// where that is known: the report and its updates compare this number with the night,
// and a nap would keep them apart.
func setLatestNight(sleep *health.SleepAnalysis, data *health.RawMetrics, date string) {
	if sleep == nil || data.ReadinessEvidence == nil {
		return
	}
	latest := data.ReadinessEvidence.SleepDuration
	if !latest.Present || latest.Value == nil || latest.SourceDate != date {
		return
	}
	value := *latest.Value
	for _, night := range data.NightSleepByDate {
		if night.Date == date && night.Val > 0 {
			value = night.Val
		}
	}
	sleep.LatestTotal, sleep.LatestDate = &value, date
}

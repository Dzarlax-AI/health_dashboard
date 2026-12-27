package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// Rule versions of the conclusion layer: the hourly conclusion and its
// publication (day_conclusion_v1, day_conclusion_revision_v1, day_memory_v1) and
// the activity norm (norm_shift_v1).
const (
	gridConclusionRuleVersion = 3
	gridNormRuleVersion       = 1
)

// gridConclusionKeepDays bounds the hourly conclusions: readers need today and
// the memory of similar days, not the whole history.
const gridConclusionKeepDays = 400

// gridConclusionWindowDays is how far back one conclusion reads.
const gridConclusionWindowDays = 28

// gridConclusionIdentityText is the conclusion part of the grid phase identity.
// Rules 1 to 10 had none and keep their exact text.
func gridConclusionIdentityText(v cacheMaintenanceVersions) string {
	if v.Grid < 11 {
		return ""
	}
	return fmt.Sprintf("\nconclusion=%d\nnorm=%d", gridConclusionRuleVersion, gridNormRuleVersion)
}

// rebuildGridConclusions writes the hourly conclusions and the activity norm of
// from..to (up to today) inside the grid transaction, after every layer they
// read, and publishes today's conclusion when the range reaches today.
func (s *DB) rebuildGridConclusions(ctx context.Context, from, to string) error {
	now := time.Now().In(s.reportTZLocationContext(ctx))
	today := now.Format(isoDate)
	last := min(to, today)
	if err := s.rebuildGridNorm(ctx, from, to, last); err != nil {
		return err
	}
	oldest := subtractDays(today, gridConclusionKeepDays)
	if _, err := s.pool.Exec(ctx, `delete from grid_hourly_conclusions where date between $1 and $2 or date < $3`, from, to, oldest); err != nil {
		return fmt.Errorf("grid clear conclusions: %w", err)
	}
	first := max(from, oldest)
	if first > last {
		return nil
	}
	awake := false
	if last == today {
		wait, err := s.awakeAt(ctx, today, now)
		if err != nil {
			return fmt.Errorf("grid conclusions: waking: %w", err)
		}
		awake = wait == nil
	}
	if _, err := s.pool.Exec(ctx, `insert into grid_hourly_conclusions (date, local_hour, kind, part, reasons, night_partial, has_data,
		score, score_usual, sleep, sleep_usual, sleep_3, illness, data_hour, load, load_usual, bank, bank_usual, rule_version, computed_at)
		select date, local_hour, kind, part, reasons, night_partial, has_data,
		score, score_usual, sleep, sleep_usual, sleep_3, illness, data_hour, load, load_usual, bank, bank_usual, `+
		fmt.Sprint(gridConclusionRuleVersion)+`, now() from (`+s.gridConclusionSQL(first, last, now, awake)+`) c`); err != nil {
		return fmt.Errorf("grid conclusions %s..%s: %w", first, last, err)
	}
	if last != today {
		return nil
	}
	return s.publishDayConclusion(ctx, now)
}

// gridConclusionSQL is day_conclusion_v1 over the stored rows of first..last.
//
// The sleep it judges is the night of grid_sleep_days (night_hours), never the day
// total with naps. A date without a row, or with a day total only, makes no sleep
// claim.
//
// A night is partial only while it may still go on: today, before the person is
// known to be up (awake, see awakeAt), and shorter than their usual night. The
// phone confirms a night after noon, and that mark alone must not hold back a
// night that is over. What arrives later replaces the values.
func (s *DB) gridConclusionSQL(first, last string, now time.Time, awake bool) string {
	zone := sqlTextLiteral(now.Location().String())
	today := sqlTextLiteral(now.Format(isoDate))
	window := "between " + sqlTextLiteral(subtractDays(first, gridConclusionWindowDays)) + " and " + sqlTextLiteral(last)
	dates := fmt.Sprintf(`(select g.date, case when g.date = %s then %d else 23 end as now_hour,
		case when g.date = %s then %f else 1 end::float8 as now_part
		from (select to_char(x,'YYYY-MM-DD') as date from generate_series(%s::date, %s::date, interval '1 day') x) g)`,
		today, now.Hour(), today, float64(now.Minute())/60, sqlTextLiteral(first), sqlTextLiteral(last))
	days := `(select r.date, r.display_score as score, n.night_hours as sleep, i.confidence as illness,
		exists (select 1 from subjective_checkins k where k.date = r.date and k.answer = 'sick' and k.status in ('answered','late_answered'))
			or exists (select 1 from person_facts f where f.code='cold'
				and f.starts_on <= r.date::date and (f.expires_on is null or f.expires_on >= r.date::date)
				and (f.status = 'active' or f.status in ('replaced','expired') and r.date::date < (f.ended_at at time zone ` + zone + `)::date)) as sick,
		exists (select 1 from subjective_checkins k where k.date = r.date and k.answer = 'meh' and k.status in ('answered','late_answered')) as meh,
		coalesce(c.capture_completeness = 'partial', false) and r.date = ` + today + fmt.Sprintf(` and not %t`, awake) + `
			and not coalesce(n.night_hours >= (select percentile_cont(0.5) within group (order by u.night_hours) from grid_sleep_days u
				where u.night_hours >= 3 and u.date between ` + sqlTextLiteral(subtractDays(now.Format(isoDate), gridConclusionWindowDays)) + ` and ` + sqlTextLiteral(subtractDays(now.Format(isoDate), 1)) + `
				having count(*) >= 10), false) as night_partial
		from grid_daily_readiness r
		left join grid_sleep_days n on n.date = r.date
		left join grid_daily_illness i on i.date = r.date
		left join completed_night_sleep c on c.wake_date = r.date
		where r.date ` + window + `)`
	hours := `(select date, local_hour, load_pct as load, energy_bank as bank from grid_hourly_composites where date ` + window + `)`
	workouts := `(select to_char(end_time at time zone ` + zone + `,'YYYY-MM-DD') as date, extract(hour from end_time at time zone ` + zone + `)::int as end_hour
		from workouts where end_time > start_time and duration_sec > 0
		and end_time >= (` + sqlTextLiteral(first) + `::date::timestamp at time zone ` + zone + `)
		and end_time < ((` + sqlTextLiteral(last) + `::date + 1)::timestamp at time zone ` + zone + `))`
	return dbtmetrics.DayConclusionSQL(dates, days, hours, workouts)
}

// rebuildGridNorm replaces the activity norm state of from..last. It continues
// from the stored state of the day before, so history must be built in order.
func (s *DB) rebuildGridNorm(ctx context.Context, from, to, last string) error {
	if _, err := s.pool.Exec(ctx, `delete from grid_daily_norm where date between $1 and $2`, from, to); err != nil {
		return fmt.Errorf("grid clear norm: %w", err)
	}
	if from > last {
		return nil
	}
	window := "date between " + sqlTextLiteral(subtractDays(from, gridConclusionWindowDays)) + " and " + sqlTextLiteral(last)
	sql := dbtmetrics.NormShiftSQL(
		"(select date, steps, active_kcal, source_mode from grid_daily_measured where "+window+")",
		"(select date, confidence from grid_daily_illness where "+window+")",
		"(select to_char(x,'YYYY-MM-DD') as date from generate_series("+sqlTextLiteral(from)+"::date,"+sqlTextLiteral(last)+"::date,interval '1 day') x)",
		"(select * from grid_daily_norm where date = "+sqlTextLiteral(subtractDays(from, 1))+")")
	if _, err := s.pool.Exec(ctx, `insert into grid_daily_norm (date, ref_steps, ref_kcal, ref_device, run, last_shift, last_direction,
		index_pct, direction, old_steps, old_kcal, rule_version, computed_at)
		select date, ref_steps, ref_kcal, ref_device, coalesce(run,0), last_shift, last_direction,
		index_pct, direction, old_steps, old_kcal, `+fmt.Sprint(gridNormRuleVersion)+`, now() from (`+sql+`) n`); err != nil {
		return fmt.Errorf("grid norm %s..%s: %w", from, last, err)
	}
	return nil
}

// DayConclusion is the conclusion a person is given now, with the reason it
// differs from the one before it on the same day.
type DayConclusion struct {
	Date         string
	Revision     int
	LocalHour    int
	Kind         string
	Part         string
	Reasons      []string
	Restrictions []string
	Provisional  bool
	Change       string
	Cause        string
	PreviousKind string
	Memory       []byte
	PublishedAt  time.Time
}

// publishDayConclusion appends today's conclusion to grid_day_conclusions when it
// changed, or when data about past hours changed a stated reason. When neither
// did, only the inputs of the last row move on, so the next comparison starts
// from what is known now. The rows of a day are never rewritten by a rebuild:
// they are the record of what the person was told.
func (s *DB) publishDayConclusion(ctx context.Context, now time.Time) error {
	today := now.Format(isoDate)
	revision := dbtmetrics.DayConclusionRevisionSQL(
		`(select * from grid_hourly_conclusions where date = $1)`,
		`(select local_hour, load_pct as load, energy_bank as bank from grid_hourly_composites where date = $1)`,
		`(select * from grid_day_conclusions where date = $1 order by revision desc limit 1)`,
		`$2::int`)
	zone := sqlTextLiteral(now.Location().String())
	memory := dbtmetrics.DayMemorySQL(
		`(select date, kind, reasons, score, score_usual from grid_hourly_conclusions where has_data)`,
		`(select date, answer from subjective_checkins where status in ('answered','late_answered'))`,
		`(select to_char(start_time at time zone `+zone+`,'YYYY-MM-DD') as date, name from workouts
			where end_time > start_time and duration_sec > 0 and start_time >= ($1::text::date - 92)::timestamptz)`,
		`sleep_goal`, `$1::text`, `r.kind`, `r.reasons`)
	var change *string
	err := s.pool.QueryRow(ctx, `with r as materialized (`+revision+`), moved as (
		update grid_day_conclusions p set score = r.score, sleep = r.sleep, illness = r.illness, night_partial = r.night_partial,
			past_hour = r.past_hour, past_load = r.past_load, past_bank = r.past_bank
		from r where r.change is null and p.date = $1
			and p.revision = (select max(revision) from grid_day_conclusions where date = $1)
	), added as (
		insert into grid_day_conclusions (date, revision, local_hour, kind, part, reasons, night_partial, score, sleep, illness,
			past_hour, past_load, past_bank, change, cause, previous_kind, memory, rule_version, published_at)
		select $1, (select coalesce(max(revision),0) + 1 from grid_day_conclusions where date = $1), $2::int, r.kind, r.part, r.reasons,
			r.night_partial, r.score, r.sleep, r.illness, r.past_hour, r.past_load, r.past_bank, r.change,
			case when r.change in ('refined','confirmed') then r.cause end, r.previous_kind, m.memory, $3, now()
		from r cross join lateral (`+memory+`) m where r.change is not null
		on conflict (date, revision) do nothing
	) select change from r`, today, now.Hour(), gridConclusionRuleVersion).Scan(&change)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("publish conclusion %s: %w", today, err)
	}
	return nil
}

// PublishedDayConclusion is the newest published conclusion up to date, or nil
// before the first one. Its Date says which day it belongs to.
func (s *DB) PublishedDayConclusion(ctx context.Context, date string) (*DayConclusion, error) {
	var c DayConclusion
	err := s.pool.QueryRow(ctx, `select date, revision, local_hour, kind, part, reasons, night_partial, change,
		coalesce(cause,''), coalesce(previous_kind,''), memory, published_at,
		array(select code from person_facts where kind='restriction' and grid_day_conclusions.date=$1 and `+activePersonFact+` order by code)
		from grid_day_conclusions where date <= $1 order by date desc, revision desc limit 1`, date).
		Scan(&c.Date, &c.Revision, &c.LocalHour, &c.Kind, &c.Part, &c.Reasons, &c.Provisional, &c.Change,
			&c.Cause, &c.PreviousKind, &c.Memory, &c.PublishedAt, &c.Restrictions)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

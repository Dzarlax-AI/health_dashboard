package storage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/conclusion"
	"health-receiver/internal/dayfacts"
)

// dayFactsWindowDays is how far back "the lowest in N days" can look.
const dayFactsWindowDays = 60

// dayFactsFirstHour is the first hour with a conclusion of the day.
const dayFactsFirstHour = 4

// dayFactsReachHours is how old the newest value of the running day may be.
const dayFactsReachHours = 3

// dayFactsMinNight is the shortest night that makes a claim, as in day_conclusion_v1.
const dayFactsMinNight = 3

// ErrNoDayFacts means that the hour has no conclusion yet or that the person was
// not known to be awake, so nothing is decided that a text could follow. It comes
// as a factsWait with the reason.
var ErrNoDayFacts = errors.New("no facts for this hour")

// DayFacts is everything a text about the day may use, as it stood at the moment
// at: the ranked facts (day_facts_v1), the conclusion of that hour, the
// restrictions and answers known by then and the workouts finished by then. A
// past moment never sees later hours, later answers or later workouts. Values
// that arrived late for earlier hours are included; when they arrived is not kept.
func (s *DB) DayFacts(ctx context.Context, at time.Time) (dayfacts.Material, error) {
	at = at.In(s.reportTZLocationContext(ctx))
	date, hour := at.Format(isoDate), at.Hour()
	m := dayfacts.Material{Date: date, Hour: hour, Minute: at.Minute()}
	if hour < dayFactsFirstHour {
		return m, waitForHour(at, "the day has not begun")
	}
	// The running hour is known only now. For a past moment its row already holds
	// what came later in that hour, so the last finished one is read.
	row := hour
	past := s.dailyInsightNow().Sub(at) >= time.Hour
	if past {
		if row = hour - 1; row < dayFactsFirstHour {
			return m, waitForHour(at, "the day has not begun")
		}
	}
	err := s.pool.QueryRow(ctx, `select kind, part, reasons, night_partial from grid_hourly_conclusions
		where date = $1 and local_hour = $2 and has_data`, date, row).
		Scan(&m.Decision.Kind, &m.Decision.Part, &m.Decision.Reasons, &m.NightPartial)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, waitForHour(at, "no conclusion for this hour")
	}
	if err != nil {
		return m, fmt.Errorf("day facts: conclusion: %w", err)
	}
	// The rows of the night are kept by date and hold its final values, so before
	// waking they would tell of sleep that is not over. For a past moment the
	// finished hours carry the mark of sleep; without a recent one it is not known
	// whether the person woke.
	var asleep bool
	if !past {
		wait, err := s.awakeAt(ctx, date, at)
		if err != nil {
			return m, fmt.Errorf("day facts: waking: %w", err)
		}
		if wait != nil {
			return m, wait
		}
	}
	err = s.pool.QueryRow(ctx, `select 'sleep_pending' = any(flags) from grid_hourly_composites
		where date = $1 and local_hour between $2 and $3 order by local_hour desc limit 1`,
		date, hour-dayFactsReachHours, hour-1).Scan(&asleep)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, waitForHour(at, "no data for the last hours")
	}
	if err == nil && past && asleep {
		return m, waitForHour(at, "the night is not over")
	}
	if err != nil {
		return m, fmt.Errorf("day facts: waking: %w", err)
	}
	if m.Daytime, err = s.nightIsTold(ctx, date, at); err != nil {
		return m, fmt.Errorf("day facts: waking: %w", err)
	}
	if m.Facts, err = s.rankedFacts(ctx, date, hour, m.NightPartial); err != nil {
		return m, fmt.Errorf("day facts: ranking: %w", err)
	}
	m.Facts = slices.DeleteFunc(m.Facts, func(f dayfacts.Fact) bool {
		// The conclusion counts naps in, so after one it can call a short night long.
		return f.Metric == "sleep" && (f.Worse && slices.Contains(m.Decision.Reasons, "night_long") ||
			!f.Worse && slices.Contains(m.Decision.Reasons, "night_short"))
	})
	rows, err := s.pool.Query(ctx, `select code from person_facts where kind = 'restriction' and created_at <= $2
		and starts_on <= $1::text::date and (expires_on is null or expires_on >= $1::text::date)
		and (status = 'active' or ended_at > $2) order by code`, date, at)
	if err == nil {
		m.Decision.Restrictions, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		return m, fmt.Errorf("day facts: restrictions: %w", err)
	}
	rows, err = s.pool.Query(ctx, `select $1::text::date - date::date, answer, coalesce(answered_at > $2, false)
		from subjective_checkins where date between $3 and $1 and status in ('answered','late_answered')
		and answer <> '' order by date desc`, date, at, subtractDays(date, 3))
	if err != nil {
		return m, fmt.Errorf("day facts: answers: %w", err)
	}
	answers, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (a dayfacts.Answer, err error) {
		return a, r.Scan(&a.DaysAgo, &a.Answer, &a.Later)
	})
	if err != nil {
		return m, fmt.Errorf("day facts: answers: %w", err)
	}
	for _, a := range answers {
		if !a.Later {
			m.Answers = append(m.Answers, a)
		} else if a.DaysAgo == 0 && (a.Answer == "sick" || a.Answer == "meh") {
			// The stored conclusion already knows this answer.
			m.Hindsight = true
		}
	}
	if m.Workouts, err = s.workoutsBefore(ctx, date, at); err != nil {
		return m, fmt.Errorf("day facts: workouts: %w", err)
	}
	// Steps are kept by the hour, so an hour touched by the workout counts whole. The
	// steps fact reaches up to the newest hour measured in full (rankedFacts).
	err = s.pool.QueryRow(ctx, `select coalesce(sum(g.steps),0)::float8 from grid_hourly_measured g where g.date = $1
		and g.local_hour <= (select local_hour from grid_hourly_measured where date = $1 and local_hour <= $3 and steps is not null
			order by local_hour desc offset 1 limit 1) and exists (
		select 1 from workouts w where w.name not in ('Walking','Hiking') and w.end_time > w.start_time and w.duration_sec > 0
			and w.end_time <= $2 and w.start_time < g.hour_utc + interval '1 hour' and w.end_time > g.hour_utc)`, date, at, hour).Scan(&m.SportSteps)
	if err != nil {
		return m, fmt.Errorf("day facts: steps of workouts: %w", err)
	}
	if m.Stress, err = s.stressBefore(ctx, date, hour); err != nil {
		return m, fmt.Errorf("day facts: stress: %w", err)
	}
	if m.Story, err = s.dayStory(ctx, date, at); err != nil {
		return m, fmt.Errorf("day facts: story: %w", err)
	}
	return m, nil
}

// A card speaks of the last night until noon, a late riser's for the first hours
// after waking, and never in the evening.
const (
	nightToldHour    = 12
	nightToldEvening = 18
	nightToldAfter   = 3 * time.Hour
)

func (s *DB) nightIsTold(ctx context.Context, date string, at time.Time) (bool, error) {
	if at.Hour() < nightToldHour || at.Hour() >= nightToldEvening {
		return at.Hour() >= nightToldEvening, nil
	}
	var woke *time.Time
	err := s.pool.QueryRow(ctx, `select wake_at from grid_sleep_days where date = $1`, date).Scan(&woke)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	return woke == nil || !at.Before(woke.Add(nightToldAfter)), nil
}

// stressBefore reads the daytime stress of the finished hours, nil unless the newest
// of them carries the mark that Today shows (grid_day_stress_v1).
func (s *DB) stressBefore(ctx context.Context, date string, hour int) (*dayfacts.Stress, error) {
	rows, err := s.pool.Query(ctx, `with newest as (
			select 'stress_elevated' = any(flags) and day_stress_so_far is not null as marked
			from grid_hourly_composites where date = $1 and local_hour < $2 order by local_hour desc limit 1)
		select local_hour::int, stress_z::float8 from grid_hourly_composites
		where date = $1 and local_hour < $2 and rest_hour and stress_z is not null and (select marked from newest)
		order by local_hour`, date, hour)
	if err != nil {
		return nil, err
	}
	type restHour struct {
		Hour int
		Z    float64
	}
	hours, err := pgx.CollectRows(rows, pgx.RowToStructByPos[restHour])
	if err != nil {
		return nil, err
	}
	var st *dayfacts.Stress
	top := 1.0 // the limits of the rule: above 1 is stress, above 2 is strong
	for _, h := range hours {
		if h.Z > top {
			st, top = &dayfacts.Stress{Hour: h.Hour, Strong: h.Z > 2}, h.Z
		}
	}
	if st == nil {
		return nil, nil
	}
	// One hour near the limit does not end the calm, so the text does not flap:
	// it takes another high hour of the same kind or two raised ones in a row.
	limit, calm, raised := 1.0, 0, 0
	if st.Strong {
		limit = 2
	}
	for _, h := range hours {
		if h.Z > 1 {
			calm, raised = 0, raised+1
			st.Settled = st.Settled && h.Z <= limit && raised < 2
		} else {
			calm, raised = calm+1, 0
			st.Settled = st.Settled || calm >= 2
		}
	}
	last := hours[len(hours)-1]
	st.Still = last.Z > 1 && hour-last.Hour <= dayFactsReachHours
	return st, nil
}

// dayStory reads the days before: the nights of the device the last one is read
// from, the conclusion of yesterday evening and the earlier workouts.
func (s *DB) dayStory(ctx context.Context, date string, at time.Time) (dayfacts.Story, error) {
	story := dayfacts.Story{Nights: map[int]float64{}}
	from, day := sqlTextLiteral(subtractDays(date, dayFactsWindowDays)), sqlTextLiteral(date)
	rows, err := s.pool.Query(ctx, `with nights as materialized (`+s.nightsSQL(date)+`)
		select $1::text::date - n.date::date, n.value::float8 from nights n
		join nights t on t.date = $1 and t.picked and t.channel = 'sleep' and t.source = n.source and t.epoch = n.epoch
		where n.channel = 'sleep' and n.method = 'stages' and t.method = 'stages' and n.value >= $2
			and n.date between `+from+` and `+day, date, dayFactsMinNight)
	if err != nil {
		return story, err
	}
	var ago int
	var hours float64
	if _, err = pgx.ForEachRow(rows, []any{&ago, &hours}, func() error { story.Nights[ago] = hours; return nil }); err != nil {
		return story, err
	}
	err = s.pool.QueryRow(ctx, `select kind from grid_hourly_conclusions where date = $1 and local_hour <= 22 and has_data
		and part = 'evening' order by local_hour desc limit 1`, subtractDays(date, 1)).Scan(&story.Yesterday)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return story, err
	}
	rows, err = s.pool.Query(ctx, `select name, $1::text::date - (start_time at time zone $2)::date as ago from workouts
		where end_time > start_time and duration_sec > 0 and (start_time at time zone $2)::date
			between $1::text::date - $3::int and $1::text::date - 1 order by start_time desc`,
		date, at.Location().String(), dayFactsWindowDays)
	if err != nil {
		return story, err
	}
	story.Workouts, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (w dayfacts.PastWorkout, err error) {
		return w, r.Scan(&w.Name, &w.DaysAgo)
	})
	// Workouts of an unknown kind may be different sports under one name.
	story.Workouts = slices.DeleteFunc(story.Workouts, func(w dayfacts.PastWorkout) bool { return !knownWorkout(w.Name) })
	return story, err
}

// nightsSQL renders every device's own nights (night_device_pick_v1).
func (s *DB) nightsSQL(date string) string {
	from, day := sqlTextLiteral(subtractDays(date, dayFactsWindowDays)), sqlTextLiteral(date)
	return dbtmetrics.NightDevicePickSQL(
		"(select * from grid_device_nights where channel in ('sleep','hr','hrv') and date between "+
			sqlTextLiteral(subtractDays(date, dayFactsWindowDays+readinessNightWindowDays))+" and "+day+")",
		"(select date, source from grid_lead_device where role = 'night' and date between "+from+" and "+day+")", from, day)
}

func (s *DB) rankedFacts(ctx context.Context, date string, hour int, partial bool) ([]dayfacts.Fact, error) {
	from, day := sqlTextLiteral(subtractDays(date, dayFactsWindowDays)), sqlTextLiteral(date)
	window := "date between " + from + " and " + day
	asked := fmt.Sprintf("(select %s as date, %d as hour, %t as night_partial)", day, hour, partial)
	// A night is compared only with the nights of the device it is read from. Sleep
	// needs stages: a total the device sent holds naps too.
	nights := s.nightsSQL(date)
	// The totals of the day are read on every date up to one hour: the newest this
	// day has measured in full for that metric, which a later measurement of the
	// same metric shows. So a late or partial sync is not compared with fuller
	// hours. A quiet hour has no total of its own; the sum before it still holds.
	// Until the person wakes the bank shows last evening (sleep_pending), which is
	// not today's energy.
	series := fmt.Sprintf(`(with nights as materialized (%[1]s), fresh as (
			select metric, local_hour as h from (
				select x.metric, g.local_hour, row_number() over (partition by x.metric order by g.local_hour desc) as n
				from grid_hourly_measured g cross join lateral (values ('steps', g.steps is not null),
					('load', g.steps is not null and g.active_kcal is not null), ('energy', g.hr_n > 0)) x(metric, has)
				where g.date = %[2]s and g.local_hour <= %[5]d + 1 and x.has) k
			where n = 2 and local_hour >= %[4]d)
		select case n.channel when 'sleep' then 'sleep' else 'night_' || n.channel end as metric, n.date, n.value::float8 as value
			from nights n join nights t on t.date = %[2]s and t.picked and t.channel = n.channel and t.source = n.source
				and t.epoch = n.epoch and t.method = n.method
			where n.channel <> 'sleep' or n.method = 'stages' and n.value >= %[6]d
		union all select 'recovery', date, display_score::float8 from grid_daily_readiness where %[3]s
		union all select * from (
			select distinct on (x.metric, c.date) x.metric, c.date, x.value
			from grid_hourly_composites c cross join lateral (values
				('steps', c.steps_so_far::float8), ('load', c.load_pct::float8),
				('energy', case when 'sleep_pending' <> all(c.flags) then c.energy_bank::float8 end)) x(metric, value)
			join fresh f on f.metric = x.metric and c.local_hour <= f.h
			where c.%[3]s and x.value is not null order by x.metric, c.date, c.local_hour desc) t)`,
		nights, day, window, hour-dayFactsReachHours, hour-1, dayFactsMinNight)
	rows, err := s.pool.Query(ctx, `select metric, value, usual, norm_days, worse, days_highest, days_lowest,
		week, week_before, coalesce(held,''), importance, notable, week_importance from (`+dbtmetrics.DayFactsSQL(asked, series)+`) f
		order by importance desc, week_importance desc, metric`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (f dayfacts.Fact, err error) {
		return f, r.Scan(&f.Metric, &f.Value, &f.Usual, &f.NormDays, &f.Worse, &f.DaysHighest, &f.DaysLowest,
			&f.Week, &f.WeekBefore, &f.Held, &f.Importance, &f.Notable, &f.WeekImportance)
	})
}

// workoutsBefore lists the workouts of the date finished by at, each with the usual
// one of its sport (workout_usual_v1). Sessions, filters and the usual are the same
// ones the Activity workouts are read with.
func (s *DB) workoutsBefore(ctx context.Context, date string, at time.Time) ([]dayfacts.Workout, error) {
	valid := dbtmetrics.WorkoutValidSQL(s.productArchiveRelation(ctx, "workouts", "tenant_native_workout_v1"), "$2::timestamptz")
	rows, err := s.pool.Query(ctx, `with valid as not materialized (`+valid+`), targets as (
			select * from valid where to_char(start_time at time zone $3,'YYYY-MM-DD') = $1
		), usual as (`+dbtmetrics.WorkoutUsualSQL("valid", "targets")+`)
		select w.name, w.duration_sec::float8/60, w.pulse::float8, w.km::float8, u.minutes, u.pulse
		from targets w join usual u on u.external_id = w.external_id
		order by w.start_time`, date, at, at.Location().String())
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (w dayfacts.Workout, err error) {
		return w, r.Scan(&w.Name, &w.Minutes, &w.HR, &w.KM, &w.UsualMinutes, &w.UsualHR)
	})
	for i := range list {
		if !knownWorkout(list[i].Name) {
			list[i].UsualMinutes, list[i].UsualHR = nil, nil
		}
	}
	return slices.Clip(list), err
}

// dayInput is what the author of the card sees of the material; ok is false for a
// conclusion that keeps its ready phrase and for a day without news.
func dayInput(m dayfacts.Material, lang string) (dayfacts.Input, bool) {
	brief, ok := conclusion.BriefFor(conclusion.Facts{Date: m.Date, Kind: m.Decision.Kind, Part: m.Decision.Part,
		Reasons: m.Decision.Reasons, Restrictions: m.Decision.Restrictions}, lang, "")
	if !ok {
		return dayfacts.Input{}, false
	}
	return dayfacts.Build(m, brief, lang, workoutNames(lang))
}

// DayAuthorInput is what the author of the day's card sees at the moment at,
// with the material it was built from. ok is false when there is nothing to
// write: no conclusion yet, a conclusion that keeps its ready phrase (pause,
// unwell, learning) or nothing that stands out.
func (s *DB) DayAuthorInput(ctx context.Context, at time.Time, lang string) (dayfacts.Input, dayfacts.Material, bool, error) {
	m, err := s.DayFacts(ctx, at)
	if errors.Is(err, ErrNoDayFacts) {
		return dayfacts.Input{}, m, false, nil
	}
	if err != nil {
		return dayfacts.Input{}, m, false, err
	}
	in, ok := dayInput(m, lang)
	return in, m, ok, nil
}

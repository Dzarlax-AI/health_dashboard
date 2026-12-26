package storage

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/dayfacts"
)

const factsDay = "2026-06-30"

// factsCase is one asked hour: past[metric][n] is the value n days before (a
// missing day is absent), today[metric] the value of the day.
type factsCase struct {
	hour    int
	partial bool
	today   map[string]float64
	past    map[string]map[int]float64
}

var factsUsual = map[string]float64{"sleep": 7.5, "recovery": 70, "night_hr": 55, "night_hrv": 45, "steps": 8000, "load": 60, "energy": 60}

// factsNoise alternates around the usual value.
var factsNoise = map[string]float64{"sleep": .3, "recovery": 4, "night_hr": 1, "night_hrv": 2, "steps": 500, "load": 5, "energy": 4}

func ordinaryFacts(days int) factsCase {
	c := factsCase{hour: 20, today: map[string]float64{}, past: map[string]map[int]float64{}}
	for m, usual := range factsUsual {
		c.today[m] = usual
		c.past[m] = map[int]float64{}
		for n := 1; n <= days; n++ {
			c.past[m][n] = usual + factsNoise[m]*float64(n%3-1)
		}
	}
	return c
}

func (c factsCase) rank(t *testing.T, db *DB) map[string]dayfacts.Fact {
	t.Helper()
	day, _ := time.Parse(isoDate, factsDay)
	var rows []string
	for m, v := range c.today {
		rows = append(rows, fmt.Sprintf("('%s','%s',%g::float8)", m, factsDay, v))
	}
	for m, past := range c.past {
		for n, v := range past {
			rows = append(rows, fmt.Sprintf("('%s','%s',%g::float8)", m, day.AddDate(0, 0, -n).Format(isoDate), v))
		}
	}
	sql := dbtmetrics.DayFactsSQL(fmt.Sprintf("(select '%s' as date, %d as hour, %t as night_partial)", factsDay, c.hour, c.partial),
		"(select * from (values "+strings.Join(rows, ",")+") v(metric, date, value))")
	res, err := db.pool.Query(context.Background(), `select metric, value, usual, worse, days_highest, days_lowest,
		coalesce(held,''), importance, notable from (`+sql+`) f`)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	out := map[string]dayfacts.Fact{}
	for res.Next() {
		var f dayfacts.Fact
		if err := res.Scan(&f.Metric, &f.Value, &f.Usual, &f.Worse, &f.DaysHighest, &f.DaysLowest, &f.Held, &f.Importance, &f.Notable); err != nil {
			t.Fatal(err)
		}
		out[f.Metric] = f
	}
	if err := res.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func notableFacts(facts map[string]dayfacts.Fact) []string {
	var out []string
	for m, f := range facts {
		if f.Notable {
			out = append(out, m)
		}
	}
	slices.Sort(out)
	return out
}

func TestDayFactsRanking(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	run := func(change func(*factsCase)) map[string]dayfacts.Fact {
		t.Helper()
		c := ordinaryFacts(60)
		change(&c)
		return c.rank(t, db)
	}
	if f := run(func(*factsCase) {}); len(f) != 7 || len(notableFacts(f)) != 0 {
		t.Errorf("ordinary day: %d rows, notable %v", len(f), notableFacts(f))
	}
	if f := run(func(c *factsCase) { c.today["sleep"] = 4.5 })["sleep"]; !f.Notable || !f.Worse || f.DaysLowest == nil || *f.DaysLowest != 60 {
		t.Errorf("short night: %+v", f)
	}
	if f := run(func(c *factsCase) { c.today["night_hr"] = 49 })["night_hr"]; !f.Notable || f.Worse || f.DaysLowest == nil || *f.DaysLowest != 60 {
		t.Errorf("lowest pulse: %+v", f)
	}
	if f := run(func(c *factsCase) { c.today["night_hrv"] = 34 }); f["night_hrv"].Held != "single_sign" || f["night_hrv"].Notable {
		t.Errorf("one odd night: %+v", f["night_hrv"])
	}
	two := run(func(c *factsCase) { c.today["night_hrv"], c.today["night_hr"] = 34, 62 })
	if two["night_hrv"].Held != "" || !two["night_hrv"].Notable || !two["night_hr"].Notable {
		t.Errorf("two signs: %+v %+v", two["night_hrv"], two["night_hr"])
	}
	if f := run(func(c *factsCase) { c.partial, c.today["sleep"] = true, 3 })["sleep"]; f.Held != "night_partial" || f.Importance != 0 || f.Notable {
		t.Errorf("partial night: %+v", f)
	}
	few := func(hour int) dayfacts.Fact {
		return run(func(c *factsCase) { c.hour, c.today["steps"] = hour, 1500 })["steps"]
	}
	if f := few(14); f.Held != "day_goes_on" || f.Importance != 0 {
		t.Errorf("steps at 14: %+v", f)
	}
	if f := few(20); f.Held != "" || !f.Notable {
		t.Errorf("steps at 20: %+v", f)
	}
	half := run(func(c *factsCase) { c.today["steps"], c.today["load"] = 4000, 30 })
	alone := run(func(c *factsCase) { c.today["steps"] = 4000 })["steps"].Importance
	other := run(func(c *factsCase) { c.today["load"] = 30 })["load"].Importance
	first, second := max(half["steps"].Importance, half["load"].Importance), min(half["steps"].Importance, half["load"].Importance)
	if first != max(alone, other) || second != min(alone, other)/2 {
		t.Errorf("steps and load: %v %v, alone %v %v", first, second, alone, other)
	}
	short := ordinaryFacts(13)
	short.today["sleep"] = 3
	if f := short.rank(t, db); len(f) != 0 {
		t.Errorf("13 days of history: %v", f)
	}
	sparse := run(func(c *factsCase) {
		c.today["night_hr"] = 49
		for n := 29; n <= 60; n++ {
			if n%4 != 0 {
				delete(c.past["night_hr"], n)
			}
		}
	})["night_hr"]
	if sparse.DaysLowest != nil && *sparse.DaysLowest >= 60 {
		t.Errorf("sparse history claims %d days", *sparse.DaysLowest)
	}
}

// Missing days must not make an ordinary day look worse. Ordinary here: every
// past value is within the smallest noticeable difference of the usual one and
// today is half of it on the worse side. With a much wider history the median of
// the remaining days can move enough to change the finding, in either direction.
func TestDayFactsThinning(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	noticeable := map[string]float64{"sleep": .5, "recovery": 8, "night_hr": 3, "night_hrv": 6, "steps": 1500, "load": 20, "energy": 10}
	for seed := range uint64(40) {
		r := rand.New(rand.NewPCG(seed, 1))
		c := ordinaryFacts(60)
		for m, past := range c.past {
			for n := 1; n <= 60; n++ {
				past[n] = factsUsual[m] + noticeable[m]*(r.Float64()-.5)
			}
			c.today[m] = factsUsual[m] - noticeable[m]/2
			if m == "night_hr" {
				c.today[m] = factsUsual[m] + noticeable[m]/2
			}
		}
		if got := notableFacts(c.rank(t, db)); len(got) != 0 {
			t.Fatalf("seed %d: the full history is not ordinary: %v", seed, got)
		}
		for _, past := range c.past {
			for n := 1; n <= 60; n++ {
				if r.IntN(3) == 0 {
					delete(past, n)
				}
			}
		}
		for m, f := range c.rank(t, db) {
			if f.Notable && f.Worse {
				t.Errorf("seed %d: thinning made %s news: %+v", seed, m, f)
			}
		}
	}
}

// Everything DayFacts returns is what was known at the asked moment.
func TestDayFactsAsOf(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	day, _ := time.ParseInLocation(isoDate, factsDay, db.reportTZLocationContext(ctx))
	at := func(hour int) time.Time { return day.Add(time.Duration(hour) * time.Hour) }
	for n := range 29 {
		date := day.AddDate(0, 0, -n).Format(isoDate)
		night := map[bool]float64{true: 4.5, false: 7.5}[n == 0]
		// The day also holds a two-hour nap, and the ring counts every night longer.
		gridExec(t, db, `insert into grid_daily_nights (date, hr_baseline, hrv_baseline, resp_points, spo2_points, wrist_points, sleep_hours, rule_version, provisional, computed_at)
			values ($1,'{}','{}','{}','{}','{}',$2,1,false,now())`, date, night+2)
		gridExec(t, db, `insert into grid_device_nights (date, channel, source, epoch, value, provisional, rule_version, computed_at) values
			($1,'sleep','Watch','e',$2,false,1,now()), ($1,'sleep','Ring','e',$2::float8+1,false,1,now()),
			($1,'hr','Watch','e',55,false,1,now()), ($1,'hr','Ring','e',62,false,1,now())`, date, night)
		// The ring led every night but the last one.
		gridExec(t, db, `insert into grid_lead_device (date, role, source, reason, auto_source, candidate_days, rule_version, computed_at)
			values ($1,'night',$2,'auto',$2,0,1,now())`, date, map[bool]string{true: "Watch", false: "Ring"}[n == 0])
		for h := range 24 {
			steps := 400 * h
			if n == 0 {
				steps = 100 * h
			}
			energy, flags := 80, []string{}
			if n == 0 && h < 10 {
				energy, flags = 5, []string{"sleep_pending"}
			}
			gridExec(t, db, `insert into grid_hourly_composites (date, local_hour, hour_utc, steps_so_far, energy_bank, flags, computed_at)
				values ($1,$2,$3,$4,$5,$6,now())`, date, h, day.AddDate(0, 0, -n).Add(time.Duration(h)*time.Hour), steps, energy, flags)
			gridExec(t, db, `insert into grid_hourly_measured (date, local_hour, hour_utc, steps, hr_n, source_mode, ingestion, rule_version, computed_at)
				values ($1,$2,$3,100,1,'live','live',1,now())`, date, h, day.AddDate(0, 0, -n).Add(time.Duration(h)*time.Hour))
		}
	}
	for h := 4; h < 24; h++ {
		kind := "room"
		if h == 22 {
			kind = "pause"
		}
		gridExec(t, db, `insert into grid_hourly_conclusions (date, local_hour, kind, part, reasons, night_partial, has_data, rule_version, computed_at)
			values ($1,$2,$3,'day','{}',false,true,1,now())`, factsDay, h, kind)
	}
	gridExec(t, db, `insert into subjective_checkins (date, source, status, answer, prompted_at, answered_at, expires_at)
		values ($1,'inbox','answered','sick',$2,$3,$4), ($5,'inbox','answered','great',$6,$6,$4)`,
		factsDay, at(8), at(15), at(23), subtractDays(factsDay, 1), at(-16))
	gridExec(t, db, `insert into workouts (external_id, name, start_time, end_time, duration_sec, avg_hr_bpm) values
		('a','Tennis',$1,$2,5400,140)`, at(14), at(16))
	gridExec(t, db, `insert into person_facts (kind, code, status, source, created_at, starts_on, ended_at) values
		('restriction','leg','forgotten','web',$1,$3,$2), ('restriction','back','active','web',$2,$3,null)`, at(7), at(15), factsDay)

	read := func(hour int) dayfacts.Material {
		t.Helper()
		m, err := db.DayFacts(ctx, at(hour))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	value := func(m dayfacts.Material, metric string) float64 {
		for _, f := range m.Facts {
			if f.Metric == metric {
				return f.Value
			}
		}
		return -1
	}
	steps := func(m dayfacts.Material) float64 { return value(m, "steps") }
	early, late := read(12), read(18)
	if steps(early) != 1100 || steps(late) != 1700 {
		t.Errorf("steps: %v then %v", steps(early), steps(late))
	}
	if value(early, "energy") != 80 || value(early, "sleep") != 4.5 {
		t.Errorf("after waking: energy %v, sleep %v", value(early, "energy"), value(early, "sleep"))
	}
	for _, hour := range []int{7, 10} { // at 10:00 the last finished hour is still sleep
		if _, err := db.DayFacts(ctx, at(hour)); !errors.Is(err, ErrNoDayFacts) {
			t.Errorf("hour %d: the night is not over: %v", hour, err)
		}
	}
	if !early.Hindsight || len(early.Answers) != 1 || early.Answers[0].Answer != "great" {
		t.Errorf("answers at noon: %+v hindsight=%v", early.Answers, early.Hindsight)
	}
	if late.Hindsight || len(late.Answers) != 2 || late.Answers[0].Answer != "sick" {
		t.Errorf("answers at six: %+v hindsight=%v", late.Answers, late.Hindsight)
	}
	gridExec(t, db, `update subjective_checkins set answer='meh' where date=$1`, factsDay)
	if !read(12).Hindsight {
		t.Error("a later so-so answer is hindsight too")
	}
	if len(early.Workouts) != 0 || len(late.Workouts) != 1 {
		t.Errorf("workouts: %v then %v", early.Workouts, late.Workouts)
	}
	if !slices.Equal(early.Decision.Restrictions, []string{"leg"}) || !slices.Equal(late.Decision.Restrictions, []string{"back"}) {
		t.Errorf("restrictions: %v then %v", early.Decision.Restrictions, late.Decision.Restrictions)
	}

	in, m, ok, err := db.DayAuthorInput(ctx, at(20), "ru")
	if err != nil || !ok || in.Main == nil || in.Main.ID != "sleep" || m.Date != factsDay || !in.Decision.Restricted || in.Workouts[0].Name != "Теннис" {
		t.Errorf("author input: %v %v %+v", ok, err, in)
	}
	for _, hour := range []int{3, 9, 23} { // no conclusion yet; still asleep; a kind with its ready phrase
		if _, _, ok, err := db.DayAuthorInput(ctx, at(hour), "ru"); ok || err != nil {
			t.Errorf("hour %d: %v %v", hour, ok, err)
		}
	}

	// One device: the watch's own nights are the norm, though the ring led them.
	for _, f := range late.Facts {
		if usual := map[string]float64{"sleep": 7.5, "night_hr": 55, "steps": 400 * 17}[f.Metric]; usual != 0 && f.Usual != usual {
			t.Errorf("usual %s: %v, want %v", f.Metric, f.Usual, usual)
		}
	}
	// Half of the past days are quiet at five: no total of that hour, the sum before holds.
	gridExec(t, db, `update grid_hourly_composites set steps_so_far=null where date<$1 and local_hour=17 and right(date,1) in ('1','3','5','7','9')`, factsDay)
	for _, f := range read(18).Facts {
		if f.Metric == "steps" && f.NormDays != 28 {
			t.Errorf("quiet hours left the norm: %d days", f.NormDays)
		}
	}
	// The match took the hours 14 and 15; it is counted no further than the steps.
	if v := read(18).SportSteps; v != 200 {
		t.Errorf("steps of the match: %v", v)
	}
	// A late sync: steps stop at 15:02 while the pulse goes on. That hour may be
	// unfinished, so the day is compared with the others at two.
	gridExec(t, db, `update grid_hourly_measured set steps=null where date=$1 and local_hour > 15`, factsDay)
	for _, f := range read(17).Facts {
		if f.Metric == "steps" && (f.Value != 1400 || f.Usual != 400*14) {
			t.Errorf("late sync: steps %v against %v", f.Value, f.Usual)
		}
	}
	if v := read(17).SportSteps; v != 100 {
		t.Errorf("late steps of the match: %v", v)
	}
	if v := value(read(17), "energy"); v != 80 {
		t.Errorf("late steps took the energy: %v", v)
	}
	gridExec(t, db, `delete from grid_hourly_measured where date=$1 and local_hour > 14`, factsDay)
	if f := read(18); steps(f) != -1 || value(f, "energy") != -1 || value(f, "sleep") != 4.5 {
		t.Errorf("three silent hours: %+v", f.Facts)
	}
	// The conclusion counts the nap in: the two must not contradict each other.
	gridExec(t, db, `update grid_hourly_conclusions set reasons='{night_long}' where date=$1`, factsDay)
	if v := value(read(18), "sleep"); v != -1 {
		t.Errorf("a short night beside a long one: %v", v)
	}
	gridExec(t, db, `update grid_hourly_conclusions set reasons='{}' where date=$1`, factsDay)
	// A total sent without a night is a nap.
	gridExec(t, db, `update grid_device_nights set value=null, reason='no_night', sent_hours=case when date=$1 then 3.5 else 7.6 end
		where channel='sleep' and source='Watch'`, factsDay)
	gridExec(t, db, `delete from grid_device_nights where date=$1 and channel='sleep' and source='Ring'`, factsDay)
	if v := value(read(18), "sleep"); v != -1 {
		t.Errorf("a sent total became the night: %v", v)
	}
	gridExec(t, db, `update grid_device_nights set value=7.5, reason=null where channel='sleep' and source='Watch'`)
	// A night under three hours is not a claim about sleep.
	gridExec(t, db, `update grid_device_nights set value=2.5 where date=$1 and channel='sleep' and source='Watch'`, factsDay)
	if v := value(read(18), "sleep"); v == 2.5 {
		t.Error("a stub of a night became a fact")
	}
	// Now: the running hour has no mark of sleep, the last finished one does.
	previousNow := db.dailyInsightNowFn
	defer func() { db.dailyInsightNowFn = previousNow }()
	db.dailyInsightNowFn = func() time.Time { return at(9).Add(20 * time.Minute) }
	gridExec(t, db, `update grid_hourly_composites set flags='{}' where date=$1 and local_hour=9`, factsDay)
	if _, err := db.DayFacts(ctx, at(9).Add(20*time.Minute)); !errors.Is(err, ErrNoDayFacts) {
		t.Errorf("live call before waking: %v", err)
	}
	gridExec(t, db, `delete from grid_hourly_composites where date=$1 and local_hour between 6 and 8`, factsDay)
	if _, err := db.DayFacts(ctx, at(9).Add(20*time.Minute)); !errors.Is(err, ErrNoDayFacts) {
		t.Errorf("no recent hour: %v", err)
	}
}

// The stored hours take waking as 07:00 until the next night is known, so a live
// reader looks at the sleep itself and at steps after it.
func TestAwakeAt(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	at := func(hour, minute int) time.Time { return time.Date(2026, 6, 30, hour, minute, 0, 0, time.UTC) }
	check := func(name string, now time.Time, want bool) {
		t.Helper()
		if wait, err := db.awakeAt(ctx, factsDay, now); err != nil || (wait == nil) != want {
			t.Errorf("%s: %v, want awake %v (%v)", name, wait, want, err)
		}
	}
	steps := func(hour int) {
		gridExec(t, db, `insert into grid_hourly_measured (date, local_hour, hour_utc, steps, hr_n, source_mode, ingestion, rule_version, computed_at)
			values ($1,$2,$3,40,1,'live','live',1,now())`, factsDay, hour, at(hour, 0))
	}
	steps(3) // up at night
	check("no night yet", at(9, 0), false)
	check("no night by noon", at(12, 0), true)
	// Asleep from 23:30 to 08:40.
	gridExec(t, db, `with r as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
		insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
		select 'sleep_core', d, 'Watch', 'hr', q, 'live', 'ok', r.id from r, (values ('2026-06-29 23:30:00 +0000', 4.5), ('2026-06-30 04:00:00 +0000', 4.66667)) v(d,q)`)
	check("asleep past seven", at(8, 0), false)
	check("just up", at(9, 0), false)
	check("no steps since", at(9, 30), false)
	steps(9)
	check("up and about", at(9, 30), true)
}

// The middle of a late night is past 06:00, outside the window of a main sleep around
// midnight. It is a night all the same, and nobody waits for noon after it.
func TestAwakeAtAfterALateNight(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	at := func(hour, minute int) time.Time { return time.Date(2026, 6, 30, hour, minute, 0, 0, time.UTC) }
	for _, c := range []struct {
		name   string
		sleeps [][2]time.Time
		steps  []int
		now    time.Time
		want   bool
	}{
		{"a late night is over", [][2]time.Time{{at(3, 0), at(9, 30)}}, []int{0, 1, 2, 10}, at(10, 5), true},
		{"steps before it do not count", [][2]time.Time{{at(3, 0), at(9, 30)}}, []int{0, 1, 2}, at(10, 5), false},
		{"it has just ended", [][2]time.Time{{at(3, 0), at(9, 30)}}, []int{9}, at(9, 50), false},
		{"it ends after noon", [][2]time.Time{{at(5, 0), at(12, 10)}}, nil, at(12, 20), false},
		{"a nap in the evening is not the night", [][2]time.Time{{at(-4, 0), at(-3, 0)}, {at(3, 30), at(8, 55)}}, []int{0, 1, 2}, at(9, 0), false},
		{"a doze after an early night", [][2]time.Time{{at(-3, 0), at(2, 30)}, {at(8, 0), at(8, 30)}}, []int{3, 7}, at(8, 40), true},
		{"no steps since the doze", [][2]time.Time{{at(-3, 0), at(2, 30)}, {at(8, 0), at(8, 30)}}, []int{3, 7}, at(9, 40), true},
		{"an early night", [][2]time.Time{{at(-5, 0), at(4, 0)}}, []int{5}, at(5, 30), true},
		{"a night over before midnight", [][2]time.Time{{at(-6, 0), at(-1, 0)}}, []int{4}, at(4, 30), true},
	} {
		gridExec(t, db, `truncate metric_points, grid_hourly_measured`)
		for _, s := range c.sleeps {
			gridExec(t, db, `with r as (insert into health_records(automation_name,content_type,payload) values('synthetic','application/json','{}') returning id)
				insert into metric_points(metric_name,date,source,units,qty,origin,quality,health_record_id)
				select 'sleep_core', $1, 'Watch', 'hr', $2::real, 'live', 'ok', r.id from r`, s[0].Format("2006-01-02 15:04:05 -0700"), s[1].Sub(s[0]).Hours())
		}
		for _, h := range c.steps {
			gridExec(t, db, `insert into grid_hourly_measured (date, local_hour, hour_utc, steps, hr_n, source_mode, ingestion, rule_version, computed_at)
				values ($1,$2,$3,40,1,'live','live',1,now())`, factsDay, h, at(h, 0))
		}
		if wait, err := db.awakeAt(ctx, factsDay, c.now); err != nil || (wait == nil) != c.want {
			t.Errorf("%s: %v, want awake %v (%v)", c.name, wait, c.want, err)
		}
	}
}

func TestStressBefore(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	type row struct {
		hour   int
		z      float64
		marked bool
	}
	strong := []row{{9, -1, false}, {11, 3, false}, {12, 3.7, true}, {13, 2.1, true}, {14, 0.2, true}, {15, 0.1, true}}
	flapping := []row{{9, 3, false}, {10, 3, true}, {11, .8, true}, {12, .9, true}, {13, 1.1, true}, {14, .7, true}}
	for _, c := range []struct {
		name string
		rows []row
		walk int // an hour on the move after them, with the mark of the day
		hour int
		want *dayfacts.Stress
	}{
		{"one high hour is not stress yet", strong, 0, 12, nil},
		{"it goes on", strong, 0, 14, &dayfacts.Stress{Hour: 12, Strong: true, Still: true}},
		{"one usual hour", strong, 0, 15, &dayfacts.Stress{Hour: 12, Strong: true}},
		{"settled", strong, 0, 16, &dayfacts.Stress{Hour: 12, Strong: true, Settled: true}},
		{"stays settled near the limit", flapping, 0, 14, &dayfacts.Stress{Hour: 9, Strong: true, Settled: true, Still: true}},
		{"rises again", append(slices.Clone(flapping), row{15, 1.8, true}, row{16, 1.9, true}), 0, 17, &dayfacts.Stress{Hour: 9, Strong: true, Still: true}},
		{"nothing known since", []row{{9, 3, false}, {10, 3, true}}, 0, 20, &dayfacts.Stress{Hour: 9, Strong: true}},
		{"the mark comes with an hour on the move", []row{{10, 1.4, false}, {12, 1.2, false}, {14, 0, false}, {16, 0, false}}, 21, 22,
			&dayfacts.Stress{Hour: 10, Settled: true}},
		{"no mark", []row{{10, 3, false}, {11, 3, false}}, 0, 12, nil},
		{"no data", nil, 0, 20, nil},
	} {
		gridExec(t, db, `delete from grid_hourly_composites where date=$1`, factsDay)
		insert := func(hour int, z *float64, marked bool) {
			flags := "{}"
			if marked {
				flags = "{stress_elevated}"
			}
			gridExec(t, db, `insert into grid_hourly_composites (date, local_hour, hour_utc, rest_hour, stress_z, day_stress_so_far, flags, computed_at)
				values ($1,$2,$1::text::timestamptz + make_interval(hours => $2),$3,$4,25,$5::text[],now())`, factsDay, hour, z != nil, z, flags)
		}
		for _, r := range c.rows {
			insert(r.hour, &r.z, r.marked)
		}
		if c.walk > 0 {
			insert(c.walk, nil, true)
		}
		got, err := db.stressBefore(context.Background(), factsDay, c.hour)
		if err != nil || (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: %+v %v, want %+v", c.name, got, err, c.want)
		}
	}
}

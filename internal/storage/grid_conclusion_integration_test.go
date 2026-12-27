package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

const conclusionDay = "2026-06-30"

// conclusionCase is the day under test; the 28 days before it are ordinary:
// score 70, sleep 7.5 h, load 4% per hour up to 92% and energy 80 falling by 2.
type conclusionCase struct {
	score, sleep, illness string
	sick, meh, yesterday  string // check-in answers; the illness signal of the day before
	workouts              string // end hour of a workout
	history               int    // days before, 28 by default
	partial               string
	nights                string // values rows (date, sleep) replacing the history
	load, bank            string // expressions over h
	usual                 string // usual sleep of tonight's device
	untilHour             int
}

func (c conclusionCase) kinds(t *testing.T, db *DB) ([24]string, [24][]string) {
	t.Helper()
	or := func(v, d string) string {
		if v == "" {
			return d
		}
		return v
	}
	if c.history == 0 {
		c.history = 28
	}
	days := fmt.Sprintf(`(select to_char(d,'YYYY-MM-DD') as date, 70::float8 as score, case when d >= '%[1]s'::date - 2 then %[2]s::float8 else 7.5 end as sleep, 7.5::float8 as sleep_usual,
		false as night_partial, case when d = '%[1]s'::date - 1 then %[7]s::text end as illness, false as sick, false as meh from generate_series('%[1]s'::date - %[9]d, '%[1]s'::date - 1, interval '1 day') d
		union all select '%[1]s', %[3]s::float8, %[4]s::float8, case when %[9]d >= 10 then %[11]s::float8 end, %[5]s, %[6]s::text, %[8]s, %[10]s)`,
		conclusionDay, or(c.nights, "7.5"), or(c.score, "70"), or(c.sleep, "7.5"), or(c.partial, "false"), or(c.illness, "null"), or(c.yesterday, "null"), or(c.sick, "false"), c.history, or(c.meh, "false"), or(c.usual, "7.5"))
	hours := fmt.Sprintf(`(select to_char(d,'YYYY-MM-DD') as date, h as local_hour, 4.0*h as load, 80.0-2*h as bank
		from generate_series('%[1]s'::date - %[5]d, '%[1]s'::date - 1, interval '1 day') d, generate_series(0,23) h
		union all select '%[1]s', h, (%[2]s)::float8, (%[3]s)::float8 from generate_series(0,%[4]d) h)`,
		conclusionDay, or(c.load, "4.0*h"), or(c.bank, "80.0-2*h"), c.untilHour, c.history)
	rows, err := db.pool.Query(context.Background(), `select local_hour, kind, reasons from (`+dbtmetrics.DayConclusionSQL(
		`(select '`+conclusionDay+`' as date, 23 as now_hour, 1.0::float8 as now_part)`, days, hours,
		`(select '`+conclusionDay+`' as date, h as end_hour from (select `+or(c.workouts, "null")+`::int as h) w where h is not null)`)+`) c`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var kinds [24]string
	var reasons [24][]string
	for rows.Next() {
		var h int
		var k string
		var r []string
		if err := rows.Scan(&h, &k, &r); err != nil {
			t.Fatal(err)
		}
		kinds[h], reasons[h] = k, r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return kinds, reasons
}

func TestDayConclusionRules(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	for _, tc := range []struct {
		name string
		c    conclusionCase
		want map[int]string
	}{
		{"ordinary day", conclusionCase{untilHour: 23}, map[int]string{8: "usual", 14: "usual", 20: "calm"}},
		{"illness wins", conclusionCase{untilHour: 23, illness: "'high'", load: "200"}, map[int]string{4: "pause", 23: "pause"}},
		{"enough stays to the end of the day", conclusionCase{untilHour: 23, load: "case when h = 10 then 140 else 20 end"},
			map[int]string{9: "usual", 10: "enough", 17: "enough", 18: "recover", 23: "recover"}},
		{"full load with little energy", conclusionCase{untilHour: 23, load: "case when h >= 12 then 100 else 0 end", bank: "case when h >= 14 then 35 else 80 end"},
			map[int]string{14: "enough", 19: "recover"}},
		{"a full day after a short night", conclusionCase{untilHour: 23, sleep: "5.5", load: "case when h >= 19 then 140 else 4.0*h end"},
			map[int]string{8: "easy", 18: "bed", 19: "recover_sleep", 23: "recover_sleep"}},
		{"a full day with sleep debt", conclusionCase{untilHour: 23, sleep: "6.9", nights: "6.8", load: "case when h >= 12 then 140 else 20 end"},
			map[int]string{8: "catch_up", 12: "enough", 18: "recover_sleep"}},
		{"short night", conclusionCase{untilHour: 23, sleep: "5.5"}, map[int]string{8: "easy", 14: "easy", 20: "bed"}},
		{"a usual night of another device is not short", conclusionCase{untilHour: 23, sleep: "6.0", usual: "6.0"}, map[int]string{8: "usual", 20: "calm"}},
		{"a partial night is not short", conclusionCase{untilHour: 23, sleep: "5.5", partial: "true"}, map[int]string{8: "usual", 20: "calm"}},
		{"two hours of sleep are not a night", conclusionCase{untilHour: 23, sleep: "2.0"}, map[int]string{8: "usual", 20: "calm"}},
		{"sleep debt", conclusionCase{untilHour: 23, sleep: "6.9", nights: "6.8"}, map[int]string{8: "catch_up", 20: "bed"}},
		{"low recovery", conclusionCase{untilHour: 23, score: "62"}, map[int]string{8: "easy", 14: "easy", 20: "easy"}},
		{"low energy from noon", conclusionCase{untilHour: 23, bank: "80.0-2*h-15"}, map[int]string{11: "usual", 12: "low", 20: "low"}},
		{"low energy does not blink", conclusionCase{untilHour: 23, bank: "80.0-2*h - case when h = 12 then 15 when h < 15 then 11 else 9 end"},
			map[int]string{12: "low", 14: "low", 15: "usual"}},
		{"room for more", conclusionCase{untilHour: 23, score: "78", load: "2.0*h"}, map[int]string{8: "room", 17: "room", 18: "quiet", 23: "calm"}},
		{"no training when the person feels so-so", conclusionCase{untilHour: 23, score: "80", load: "2.0*h", meh: "true"}, map[int]string{8: "usual", 17: "usual"}},
		{"no training with energy below usual", conclusionCase{untilHour: 23, score: "80", load: "2.0*h", bank: "75.0-2*h"}, map[int]string{8: "usual", 14: "usual"}},
		{"a calm evening does not turn quiet again", conclusionCase{untilHour: 23, load: "case when h = 19 then 4.0*h else 2.0*h end", bank: "90.0-2*h"}, map[int]string{18: "quiet", 19: "calm", 20: "calm"}},
		{"a little less energy is ordinary", conclusionCase{untilHour: 23, score: "80", load: "2.0*h", bank: "78.0-2*h"}, map[int]string{8: "room", 14: "room"}},
		{"energy fills up in the morning", conclusionCase{untilHour: 23, score: "80", load: "2.0*h", bank: "case when h between 6 and 8 then 40 else 80.0-2*h end"}, map[int]string{5: "room", 7: "usual", 9: "room", 14: "room"}},
		{"room does not return after noon", conclusionCase{untilHour: 23, score: "80", load: "2.0*h", bank: "case when h between 11 and 13 then 75.0-2*h else 80.0-2*h end"}, map[int]string{10: "room", 11: "usual", 15: "usual"}},
		{"missing energy does not close room", conclusionCase{untilHour: 23, score: "80", load: "2.0*h", bank: "null"}, map[int]string{8: "room"}},
		{"a little better is an ordinary day", conclusionCase{untilHour: 23, score: "77", load: "2.0*h"}, map[int]string{8: "usual", 17: "usual"}},
		{"a moderate signal asks for rest", conclusionCase{untilHour: 23, illness: "'moderate'", score: "80"}, map[int]string{8: "unwell", 20: "unwell"}},
		{"a sick answer asks for rest", conclusionCase{untilHour: 23, sick: "true", score: "80"}, map[int]string{8: "unwell", 20: "unwell"}},
		{"no training right after a pause", conclusionCase{untilHour: 23, yesterday: "'high'", score: "80", load: "2.0*h"}, map[int]string{8: "usual", 14: "usual"}},
		{"a low score of a partial night is not low recovery", conclusionCase{untilHour: 23, score: "55", sleep: "3.5", partial: "true"}, map[int]string{8: "usual", 20: "calm"}},
		{"energy of the last finished hour", conclusionCase{untilHour: 14, bank: "case when h < 14 then 80.0-2*h-20 end"}, map[int]string{11: "usual", 13: "low", 14: "low"}},
		{"room ends with a workout", conclusionCase{untilHour: 23, score: "80", load: "2.0*h", workouts: "10"}, map[int]string{9: "room", 10: "usual", 17: "usual"}},
		{"room does not come back after load", conclusionCase{untilHour: 23, score: "80", load: "case when h < 12 then 2.0*h else 72 end"}, map[int]string{9: "room", 12: "usual", 17: "usual"}},
		{"sleep debt comes before room", conclusionCase{untilHour: 23, score: "80", sleep: "6.9", nights: "6.8"}, map[int]string{8: "catch_up", 20: "bed"}},
		{"one very short night leaves a debt", conclusionCase{untilHour: 23, nights: "case when d = '2026-06-29' then 4 else 7.5 end"}, map[int]string{8: "catch_up", 20: "bed"}},
		{"debt before tonight's night arrives", conclusionCase{untilHour: 23, sleep: "null", score: "null", nights: "case when d = '2026-06-29' then 5 else 7.5 end"}, map[int]string{8: "catch_up"}},
		{"a quiet evening ends with movement", conclusionCase{untilHour: 23, load: "case when h < 20 then 2.0*h else 4.0*h end", bank: "90.0-2*h"}, map[int]string{18: "quiet", 20: "calm", 22: "calm"}},
		{"no walk late in the evening", conclusionCase{untilHour: 23, load: "2.0*h", bank: "90.0-2*h"}, map[int]string{20: "quiet", 21: "calm"}},
		{"nothing to compare with", conclusionCase{untilHour: 23, history: 5}, map[int]string{8: "learning", 20: "learning"}},
		{"a short night in the first week", conclusionCase{untilHour: 23, history: 5, sleep: "4.5"}, map[int]string{8: "easy", 20: "bed"}},
		{"no activity data makes no claim", conclusionCase{untilHour: 5, score: "78"}, map[int]string{8: "room", 9: "usual", 20: "calm"}},
	} {
		if tc.name == "room for more" {
			tc.c.bank = "90.0-2*h"
		}
		got, reasons := tc.c.kinds(t, db)
		for h, want := range tc.want {
			if got[h] != want {
				t.Errorf("%s at %d: %s (%v), want %s", tc.name, h, got[h], reasons[h], want)
			}
		}
		if got[3] != "" || got[4] == "" {
			t.Errorf("%s: hours must start at 4: %v", tc.name, got)
		}
	}
	_, reasons := conclusionCase{untilHour: 23, sleep: "5.5", score: "62", bank: "30"}.kinds(t, db)
	if got := strings.Join(reasons[14], ","); got != "energy_low,recovery_low,night_short" {
		t.Errorf("reasons = %s", got)
	}
}

// seedNormDays writes days of steps and kcal at the given factor of 8000/400.
func seedNormDays(t *testing.T, db *DB, from string, n int, factor float64, mode string) string {
	t.Helper()
	d, _ := time.Parse(isoDate, from)
	for i := 0; i < n; i++ {
		date := d.AddDate(0, 0, i).Format(isoDate)
		gridExec(t, db, `insert into grid_daily_measured (date, steps, active_kcal, source_mode, rule_version, computed_at, low_wear, ingestion, hours_with_data, worn_hours, wear_minutes)
			values ($1, $2, $3, $4, 1, now(), false, 'live', 16, 16, 900)`, date, 8000*factor, 400*factor, mode)
	}
	return d.AddDate(0, 0, n).Format(isoDate)
}

func normShifts(t *testing.T, db *DB) string {
	t.Helper()
	var got string
	if err := db.pool.QueryRow(context.Background(), `select coalesce(string_agg(date || ':' || direction, ' ' order by date),'')
		from grid_daily_norm where direction <> 0`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestNormShift(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	// 60 ordinary days, 40 days a third higher, 110 days back at the old level,
	// then another device with far fewer steps.
	next := seedNormDays(t, db, "2026-01-01", 60, 1, "watch_only")
	next = seedNormDays(t, db, next, 40, 1.3, "watch_only")
	next = seedNormDays(t, db, next, 110, 1, "watch_only")
	end := subtractDays(seedNormDays(t, db, next, 60, 0.5, "phone_only"), 1)
	if err := db.rebuildGridNorm(ctx, "2026-01-01", end, end); err != nil {
		t.Fatal(err)
	}
	whole := normShifts(t, db)
	parts := strings.Fields(whole)
	if len(parts) != 2 || !strings.HasSuffix(parts[0], ":1") || !strings.HasSuffix(parts[1], ":-1") {
		t.Fatalf("shifts = %q, want one up and one down, none for the new device", whole)
	}
	up, down := parts[0][:10], parts[1][:10]
	if up <= "2026-03-15" || up >= "2026-04-10" || up > subtractDays(down, 56) {
		t.Fatalf("shifts = %q: a reverse shift needs 56 days", whole)
	}

	// The same in pieces: a later range continues the stored state.
	for _, r := range [][2]string{{"2026-03-01", "2026-03-20"}, {"2026-03-21", end}} {
		if err := db.rebuildGridNorm(ctx, r[0], r[1], r[1]); err != nil {
			t.Fatal(err)
		}
	}
	if got := normShifts(t, db); got != whole {
		t.Fatalf("in pieces %q, whole %q", got, whole)
	}

	// No drop is called while a strong illness signal is near.
	gridExec(t, db, `insert into grid_daily_illness (date, confidence, pattern, suspicion, rule_version, computed_at)
		select to_char(d,'YYYY-MM-DD'), 'high', '', '{}', 1, now() from generate_series($1::date - 3, $1::date, interval '1 day') d`, down)
	if err := db.rebuildGridNorm(ctx, "2026-01-01", end, end); err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(normShifts(t, db)); len(got) != 2 || got[1][:10] <= subtractDays(down, -20) {
		t.Fatalf("shifts with illness = %v, want the drop after the illness", got)
	}

	// Enough days of each channel, but too few with both: no norm to compare.
	gridExec(t, db, `update grid_daily_measured set steps = case when extract(dow from date::date) in (0,1) then null else steps end,
		active_kcal = case when extract(dow from date::date) in (2,3) then null else active_kcal end`)
	if err := db.rebuildGridNorm(ctx, "2026-01-01", end, end); err != nil {
		t.Fatal(err)
	}
	if got := normShifts(t, db); got != "" {
		t.Fatalf("shifts without paired days = %q", got)
	}
}

// conclusionHour stores the conclusion row of one hour of a day.
func conclusionHour(t *testing.T, db *DB, date string, hour int, kind string, reasons []string, score, sleep any, partial bool) {
	t.Helper()
	gridExec(t, db, `insert into grid_hourly_conclusions (date, local_hour, kind, part, reasons, night_partial, has_data, score, score_usual, sleep, rule_version, computed_at)
		values ($1,$2,$3,'day',$4,$5,true,$6,70,$7,1,now())
		on conflict (date, local_hour) do update set kind=excluded.kind, reasons=excluded.reasons, night_partial=excluded.night_partial, score=excluded.score, sleep=excluded.sleep`,
		date, hour, kind, reasons, partial, score, sleep)
}

func TestPublishDayConclusion(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	at := func(h int) time.Time { return time.Date(2026, 6, 30, h, 20, 0, 0, time.UTC) }
	publish := func(h int, wantRevision int, wantChange, wantCause, wantKind string) *DayConclusion {
		t.Helper()
		if err := db.publishDayConclusion(ctx, at(h)); err != nil {
			t.Fatal(err)
		}
		c, err := db.PublishedDayConclusion(ctx, conclusionDay)
		if err != nil {
			t.Fatal(err)
		}
		if wantRevision == 0 {
			if c != nil {
				t.Fatalf("at %d: published %+v, want nothing", h, c)
			}
			return nil
		}
		if c == nil || c.Revision != wantRevision || c.Change != wantChange || c.Cause != wantCause || c.Kind != wantKind {
			t.Fatalf("at %d: %+v, want #%d %s/%s %s", h, c, wantRevision, wantChange, wantCause, wantKind)
		}
		return c
	}
	none := []string{}
	publish(8, 0, "", "", "")

	// Movement only: a conclusion is given at once, before the night arrives.
	for h := 8; h <= 23; h++ {
		conclusionHour(t, db, conclusionDay, h, "usual", none, nil, nil, false)
		if h <= 12 {
			gridHour(t, db, conclusionDay, h, 80-h, nil, nil, float64(4*h), nil, nil)
		}
	}
	publish(9, 1, "first", "", "usual")
	publish(9, 1, "first", "", "usual")

	// The night arrives and changes the conclusion about hours already covered.
	for h := 8; h <= 23; h++ {
		conclusionHour(t, db, conclusionDay, h, "easy", []string{"night_short"}, 62.0, 5.5, true)
	}
	if c := publish(10, 2, "refined", "night_arrived", "easy"); c.PreviousKind != "usual" || !c.Provisional {
		t.Fatalf("refined: %+v", c)
	}

	// More of the night, the same conclusion for another reason.
	for h := 8; h <= 23; h++ {
		conclusionHour(t, db, conclusionDay, h, "easy", []string{"recovery_low"}, 62.0, 6.6, false)
	}
	publish(10, 3, "confirmed", "night_completed", "easy")

	// The day goes on: not a correction.
	for h := 12; h <= 23; h++ {
		conclusionHour(t, db, conclusionDay, h, "enough", []string{"load_high", "recovery_low"}, 62.0, 6.6, false)
	}
	publish(11, 3, "confirmed", "night_completed", "easy")
	publish(12, 4, "moved", "", "enough")

	// Late steps of a finished hour that change nothing said are not announced.
	gridExec(t, db, `update grid_hourly_composites set load_pct = load_pct + 30 where date = $1`, conclusionDay)
	publish(12, 4, "moved", "", "enough")
	var past float64
	if err := db.pool.QueryRow(ctx, `select past_load from grid_day_conclusions where date=$1 and revision=4`, conclusionDay).Scan(&past); err != nil || past != 74 {
		t.Fatalf("past_load = %v, %v: the next comparison must start from the new value", past, err)
	}

	// A withdrawn score is a correction too.
	for h := 8; h <= 23; h++ {
		conclusionHour(t, db, conclusionDay, h, "usual", none, nil, 6.6, false)
	}
	publish(12, 5, "refined", "night_changed", "usual")
	if c, err := db.PublishedDayConclusion(ctx, "2026-07-01"); err != nil || c == nil || c.Date != conclusionDay {
		t.Fatalf("next day must show the latest conclusion with its date: %+v %v", c, err)
	}
}

func TestDayMemory(t *testing.T) {
	db, cleanup := testDB(t)
	defer cleanup()
	ctx := context.Background()
	if err := db.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	day := func(back int) string { return subtractDays(conclusionDay, back) }
	// Every third day was an "easy" day below the norm, with recovery back the next day.
	for back := 30; back >= 1; back-- {
		if back%3 == 1 {
			conclusionHour(t, db, day(back), 12, "easy", []string{"recovery_low"}, 60.0, 7.0, false)
		} else {
			conclusionHour(t, db, day(back), 12, "usual", []string{}, 70.0, 7.0, false)
		}
	}
	conclusionHour(t, db, conclusionDay, 8, "easy", []string{"recovery_low"}, 60.0, 7.0, false)
	for i, back := range []int{3, 10, 17, 24} {
		gridExec(t, db, `insert into workouts (external_id, name, start_time, end_time, duration_sec) values ($1,'Running',$2::timestamptz,$2::timestamptz + interval '1 hour',3600)`,
			fmt.Sprint("run", i), day(back)+" 10:00:00+00")
	}
	gridExec(t, db, `insert into workouts (external_id, name, start_time, end_time, duration_sec) values ('yoga','Yoga',$1::timestamptz,$1::timestamptz + interval '1 hour',3600)`, day(2)+" 10:00:00+00")
	gridExec(t, db, `insert into subjective_checkins (date, source, status, answer, prompted_at, expires_at) values ($1,'telegram','answered','meh',now(),now())`, day(1))
	gridExec(t, db, `insert into sleep_goal (effective_date, goal_hours, version, created_at, updated_at) values ($1, 8, 'test', now(), now())`, day(20))
	if err := db.publishDayConclusion(ctx, time.Date(2026, 6, 30, 8, 20, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	c, err := db.PublishedDayConclusion(ctx, conclusionDay)
	if err != nil || c == nil {
		t.Fatal(c, err)
	}
	var m struct {
		Same      struct{ DaysAgo, Streak int }
		After     *struct{ When string }
		Sports    []string
		Repeat    map[string]int
		Goal      float64 `json:"sleep_goal_hours"`
		Wellbeing struct{ Date, Answer string }
	}
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(c.Memory), "days_ago", "DaysAgo")), &m); err != nil {
		t.Fatal(err)
	}
	if m.Same.DaysAgo != 1 || m.Same.Streak != 1 || m.After == nil || m.After.When != "next_day" || len(m.Repeat) != 1 || m.Repeat["recovery_low"] != 6 || len(m.Sports) != 1 || m.Sports[0] != "Running" ||
		m.Goal != 8 || m.Wellbeing.Answer != "meh" {
		t.Fatalf("memory = %s", c.Memory)
	}
}
